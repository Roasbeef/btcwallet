package wallet

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/btcsuite/btcd/chaincfg/v2"
	"github.com/btcsuite/btcd/rpcclient"
	"github.com/btcsuite/btcwallet/chain"
	"github.com/btcsuite/btcwallet/walletdb"
	"github.com/stretchr/testify/require"
)

// BenchmarkPerfStartToSynced is the v0.18.1 counterpart of the legacy leaf
// of the v0.19 BenchmarkStartToSynced: it loads the shared height-104 kvdb
// baseline and times Open, Start and SynchronizeRPC until the wallet is
// synced to the bitcoind tip. The bitcoind node is started outside the
// benchmark on a private copy of the shared target chain and named by
// PERFCMP_BITCOIND_HOST; PERFCMP_SYNC_CASE names the startup case.
func BenchmarkPerfStartToSynced(b *testing.B) {
	host := os.Getenv("PERFCMP_BITCOIND_HOST")
	id := os.Getenv("PERFCMP_SYNC_CASE")
	require.NotEmpty(b, host)
	require.NotEmpty(b, id)

	fixture := filepath.Join(
		os.Getenv("BTCWALLET_BENCH_SYNC_FIXTURE_DIR"), "kvdb", id+".db",
	)

	b.Run(id+"/Legacy", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		b.StopTimer()

		for range b.N {
			perfRunOldStartToSynced(b, fixture, host)
		}
	})
}

// perfRunOldStartToSynced runs one sample, mirroring runLegacyStartToSynced
// in v0.19: storage is opened outside the timer, durable wallet loading and
// synchronization inside it.
func perfRunOldStartToSynced(b *testing.B, fixture, host string) {
	b.Helper()

	ctx, cancel := context.WithTimeout(b.Context(), 30*time.Minute)
	defer cancel()

	data, err := os.ReadFile(fixture)
	require.NoError(b, err)
	path := filepath.Join(b.TempDir(), "wallet.db")
	require.NoError(b, os.WriteFile(path, data, 0o600))

	dbConn, err := walletdb.Open("bdb", path, false, time.Minute, false)
	require.NoError(b, err)
	defer func() { require.NoError(b, dbConn.Close()) }()

	rpcHost := net.JoinHostPort(host, "18443")
	rpc, err := rpcclient.New(&rpcclient.ConnConfig{
		Host: rpcHost, User: "weks", Pass: "weks",
		HTTPPostMode: true, DisableTLS: true,
	}, nil)
	require.NoError(b, err)
	defer rpc.Shutdown()

	tipHash, err := rpc.GetBestBlockHash()
	require.NoError(b, err)
	header, err := rpc.GetBlockHeaderVerbose(tipHash)
	require.NoError(b, err)
	b.Logf("startup target: %d:%s", header.Height, tipHash)

	conn, err := chain.NewBitcoindConn(&chain.BitcoindConfig{
		ChainParams: &chaincfg.RegressionNetParams,
		Host:        rpcHost,
		User:        "weks", Pass: "weks",
		ZMQConfig: &chain.ZMQConfig{
			ZMQBlockHost:           "tcp://" + net.JoinHostPort(host, "28332"),
			ZMQTxHost:              "tcp://" + net.JoinHostPort(host, "28333"),
			ZMQReadDeadline:        5 * time.Second,
			MempoolPollingInterval: 100 * time.Millisecond,
		},
	})
	require.NoError(b, err)
	require.NoError(b, conn.Start())
	defer conn.Stop()

	client := conn.NewBitcoindClient()
	require.NoError(b, client.Start(ctx))
	defer func() {
		client.Stop()
		client.WaitForShutdown()
	}()
	require.True(b, client.IsCurrent(), "restored chain must be current")

	b.StartTimer()

	w, err := OpenWithRetry(
		dbConn, []byte(InsecurePubPassphrase), nil,
		&chaincfg.RegressionNetParams, 0, 10*time.Millisecond,
	)
	require.NoError(b, err)

	defer func() {
		w.Stop()
		w.WaitForShutdown()
	}()

	w.Start()
	w.SynchronizeRPC(client)

	for {
		stamp := w.Manager.SyncedTo()
		if w.ChainSynced() && stamp.Height == header.Height &&
			stamp.Hash == *tipHash {

			break
		}

		require.NoError(b, ctx.Err())
		time.Sleep(time.Millisecond)
	}

	b.StopTimer()

	// Census outside the timer, comparable with the v0.19 leaves.
	utxos, err := w.ListUnspent(0, 999999, "")
	require.NoError(b, err)

	txs, err := w.GetTransactions(
		NewBlockIdentifierFromHeight(1),
		NewBlockIdentifierFromHeight(header.Height), "", nil,
	)
	require.NoError(b, err)

	hit := make(map[int32]struct{})
	for _, block := range txs.MinedTransactions {
		hit[block.Height] = struct{}{}
	}
	b.Logf("startup outputs: %d, hit blocks: %d", len(utxos), len(hit))

	info, err := os.Stat(path)
	require.NoError(b, err)
	b.Logf("perf db size bytes: %d", info.Size())
}
