package wallet

import (
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/btcsuite/btcwallet/waddrmgr"
	"github.com/btcsuite/btcwallet/wtxmgr"
	"github.com/stretchr/testify/require"
)

// The operation set mirrors the calls lnd 0.21 made into btcwallet v0.18.1
// for the WalletController methods measured against v0.19. The v0.19
// counterpart is wallet/bench/perfcmp_api_test.go on the perf-compare
// branch; it uses the same request values and target selection rules, and
// both open the same kvdb read fixture.
const (
	perfFeeSatPerKVB = 10_000
	perfSendValue    = 50_000
	perfPrivPass     = "private"
)

var (
	perfSendScript = append([]byte{0x00, 0x14}, make([]byte, 20)...)
	perfAPICases   = []string{"small-node", "medium-node", "large-node"}
)

// perfFixtureDir copies the named kvdb read fixture into a private directory
// as the loader's wallet.db.
func perfFixtureDir(tb testing.TB, id string) string {
	tb.Helper()

	fixtureDir := os.Getenv("BTCWALLET_BENCH_FIXTURE_DIR")
	require.NotEmpty(tb, fixtureDir)

	data, err := os.ReadFile(filepath.Join(fixtureDir, "kvdb", id+".db"))
	require.NoError(tb, err)

	dir := tb.TempDir()
	require.NoError(tb, os.WriteFile(
		filepath.Join(dir, WalletDBName), data, 0o600,
	))

	return dir
}

// perfOpenOld opens and unlocks a private fixture copy the way lnd 0.21 did:
// through the loader, then Unlock.
func perfOpenOld(tb testing.TB, id string) *Wallet {
	tb.Helper()

	dir := perfFixtureDir(tb, id)
	loader := NewLoader(
		&chaincfg.RegressionNetParams, dir, false, defaultDBTimeout, 0,
	)
	w, err := loader.OpenExistingWallet(
		[]byte(InsecurePubPassphrase), false,
	)
	require.NoError(tb, err)
	tb.Cleanup(func() { require.NoError(tb, loader.UnloadWallet()) })

	require.NoError(tb, w.Unlock([]byte(perfPrivPass), nil))

	// lnd always runs with a chain backend. Attach a backend at the
	// wallet's own tip without starting the sync loop, so authoring and
	// address requests see the same height as the v0.19 tip mock.
	tip := w.Manager.SyncedTo()
	w.chainClientLock.Lock()
	w.chainClient = &perfChain{tip: tip}
	w.chainClientLock.Unlock()

	return w
}

// perfChain is the package mock backend reporting the wallet tip.
type perfChain struct {
	mockChainClient

	tip waddrmgr.BlockStamp
}

// BlockStamp returns the wallet's saved tip.
func (c *perfChain) BlockStamp() (*waddrmgr.BlockStamp, error) {
	tip := c.tip
	return &tip, nil
}

// GetBestBlock returns the wallet's saved tip.
func (c *perfChain) GetBestBlock() (*chainhash.Hash, int32, error) {
	hash := c.tip.Hash
	return &hash, c.tip.Height, nil
}

// perfTargetsOld applies the shared target rule: the lowest confirmed txid
// and the lowest confirmed outpoint by string order.
func perfTargetsOld(tb testing.TB, w *Wallet) (chainhash.Hash,
	wire.OutPoint) {

	tb.Helper()

	res, err := w.GetTransactions(
		NewBlockIdentifierFromHeight(0), NewBlockIdentifierFromHeight(-1),
		"", nil,
	)
	require.NoError(tb, err)

	var hashes []string
	for _, block := range res.MinedTransactions {
		for _, tx := range block.Transactions {
			hashes = append(hashes, tx.Hash.String())
		}
	}
	sort.Strings(hashes)
	require.NotEmpty(tb, hashes)

	hash, err := chainhash.NewHashFromStr(hashes[0])
	require.NoError(tb, err)

	utxos, err := w.ListUnspent(1, math.MaxInt32, "")
	require.NoError(tb, err)
	sort.Slice(utxos, func(i, j int) bool {
		if utxos[i].TxID != utxos[j].TxID {
			return utxos[i].TxID < utxos[j].TxID
		}

		return utxos[i].Vout < utxos[j].Vout
	})
	require.NotEmpty(tb, utxos)

	opHash, err := chainhash.NewHashFromStr(utxos[0].TxID)
	require.NoError(tb, err)

	return *hash, wire.OutPoint{Hash: *opHash, Index: utxos[0].Vout}
}

// perfRead times read after one untimed call, like bwtest.BenchmarkRead.
func perfRead(b *testing.B, read func() error) {
	b.Helper()

	require.NoError(b, read())
	b.ReportAllocs()

	for b.Loop() {
		if err := read(); err != nil {
			b.Fatalf("read: %v", err)
		}
	}
}

// perfOldOps returns the v0.18.1 operations in the v0.19 order.
func perfOldOps() []struct {
	name    string
	prepare func(b *testing.B, w *Wallet) func() error
} {

	fee := btcutil.Amount(perfFeeSatPerKVB)

	return []struct {
		name    string
		prepare func(b *testing.B, w *Wallet) func() error
	}{{
		// lnd 0.21 ListUnspentWitness(0, MaxInt32, "").
		name: "ListUnspent",
		prepare: func(b *testing.B, w *Wallet) func() error {
			return func() error {
				_, err := w.ListUnspent(0, math.MaxInt32, "")
				return err
			}
		},
	}, {
		// lnd 0.21 CreateSimpleTx(dryRun): nil scope, default account.
		name: "CreateTxDryRun",
		prepare: func(b *testing.B, w *Wallet) func() error {
			outs := []*wire.TxOut{{
				Value: perfSendValue, PkScript: perfSendScript,
			}}
			return func() error {
				_, err := w.CreateSimpleTx(
					nil, 0, outs, 1, fee, CoinSelectionLargest,
					true,
				)
				return err
			}
		},
	}, {
		// lnd 0.21 FundPsbt for the default account: nil scope, BIP84
		// change, no lease.
		name: "FundPsbt",
		prepare: func(b *testing.B, w *Wallet) func() error {
			return func() error {
				out := wire.TxOut{
					Value: perfSendValue, PkScript: perfSendScript,
				}
				packet, err := psbt.New(
					nil, []*wire.TxOut{&out}, 2, 0, nil,
				)
				if err != nil {
					return err
				}

				_, err = w.FundPsbt(
					packet, nil, 1, 0, fee, CoinSelectionLargest,
					WithCustomChangeScope(
						&waddrmgr.KeyScopeBIP0084,
					),
				)
				return err
			}
		},
	}, {
		// lnd 0.21 NewAddress(TaprootPubkey, false, default).
		name: "NewAddress",
		prepare: func(b *testing.B, w *Wallet) func() error {
			return func() error {
				_, err := w.NewAddress(0, waddrmgr.KeyScopeBIP0086)
				return err
			}
		},
	}, {
		name: "GetTx",
		prepare: func(b *testing.B, w *Wallet) func() error {
			hash, _ := perfTargetsOld(b, w)
			return func() error {
				_, err := w.GetTransaction(hash)
				return err
			}
		},
	}, {
		// lnd 0.21 ListTransactionDetails(0, -1, "").
		name: "ListTxns",
		prepare: func(b *testing.B, w *Wallet) func() error {
			return func() error {
				_, err := w.GetTransactions(
					NewBlockIdentifierFromHeight(0),
					NewBlockIdentifierFromHeight(-1), "", nil,
				)
				return err
			}
		},
	}, {
		name: "LeaseRelease",
		prepare: func(b *testing.B, w *Wallet) func() error {
			_, op := perfTargetsOld(b, w)
			id := wtxmgr.LockID{1}
			return func() error {
				_, err := w.LeaseOutput(id, op, time.Hour)
				if err != nil {
					return err
				}

				return w.ReleaseOutput(id, op)
			}
		},
	}}
}

// BenchmarkPerfAPI measures the v0.18.1 operations on the shared kvdb read
// fixtures, with names matching the v0.19 benchmark.
func BenchmarkPerfAPI(b *testing.B) {
	for _, id := range perfAPICases {
		for _, op := range perfOldOps() {
			b.Run(id+"/"+op.name, func(b *testing.B) {
				w := perfOpenOld(b, id)
				perfRead(b, op.prepare(b, w))
			})
		}

		// Open covers database open, Wallet load and unload, excluding
		// unlock.
		b.Run(id+"/Open", func(b *testing.B) {
			dir := perfFixtureDir(b, id)

			perfRead(b, func() error {
				loader := NewLoader(
					&chaincfg.RegressionNetParams, dir, false,
					defaultDBTimeout, 0,
				)
				_, err := loader.OpenExistingWallet(
					[]byte(InsecurePubPassphrase), false,
				)
				if err != nil {
					return err
				}

				return loader.UnloadWallet()
			})
		})
	}
}

// BenchmarkPerfUnlock measures Unlock then Lock on a freshly created wallet
// with the production scrypt parameters.
func BenchmarkPerfUnlock(b *testing.B) {
	loader := NewLoader(
		&chaincfg.RegressionNetParams, b.TempDir(), false,
		defaultDBTimeout, 0,
	)
	seed := make([]byte, 32)
	seed[0] = 1
	w, err := loader.CreateNewWallet(
		[]byte(InsecurePubPassphrase), []byte(perfPrivPass), seed,
		time.Unix(1_700_000_000, 0),
	)
	require.NoError(b, err)
	b.Cleanup(func() { require.NoError(b, loader.UnloadWallet()) })

	perfRead(b, func() error {
		err := w.Unlock([]byte(perfPrivPass), nil)
		if err != nil {
			return err
		}

		w.Lock()

		return nil
	})
}
