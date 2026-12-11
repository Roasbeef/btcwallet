package wallet

import (
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcwallet/waddrmgr"
	"github.com/btcsuite/btcwallet/wallet/internal/db"
	"github.com/stretchr/testify/require"
)

// TestDerivedChildReportsRootFingerprint checks that a child address of a
// seed-derived default account reports the wallet's root fingerprint on every
// store. The kvdb store keeps no fingerprint for the default accounts, so
// before the wallet canonicalized it a kvdb child reported zero while its
// account and the SQL stores reported the real root. The value lands in PSBT
// derivation origins, so it must agree with the account across backends.
func TestDerivedChildReportsRootFingerprint(t *testing.T) {
	t.Parallel()

	backends := map[string]func(testing.TB) *Manager{
		"kvdb":   testKVDBManager,
		"sqlite": testSQLiteManager,
	}

	for name, newManager := range backends {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w, err := newManager(t).Create(sqliteCreateParams(t))
			require.NoError(t, err)

			want := w.masterFingerprint
			require.NotZero(t, want)

			selector := NewAccountSelectorByNumber(
				waddrmgr.KeyScopeBIP0084, 0,
			)
			acct, err := w.GetAccount(t.Context(), selector)
			require.NoError(t, err)
			require.NotNil(t, acct.MasterKeyFingerprint)
			require.EqualValues(t, want, *acct.MasterKeyFingerprint)

			child, err := w.NewAddress(t.Context(), selector, false)
			require.NoError(t, err)

			info, err := w.GetAddressInfo(t.Context(),
				GetAddressInfoQuery{
					Addr:        child.Addr,
					SkipBalance: true,
				},
			)
			require.NoError(t, err)
			require.NotNil(t, info.Derivation)
			require.NotNil(t, info.Derivation.MasterKeyFingerprint)
			require.EqualValues(t, want,
				*info.Derivation.MasterKeyFingerprint,
				"child fingerprint differs from the account's")
		})
	}
}

// TestStoreAddressInfoFingerprintSource checks which root fingerprint each
// kind of child address reports. Seed-derived children take the wallet's
// cached root; imported-account children and every child of a shell wallet,
// whose cached root is zero, keep the fingerprint the Store holds.
func TestStoreAddressInfoFingerprintSource(t *testing.T) {
	t.Parallel()

	const (
		cached = uint32(0x87654321)
		stored = uint32(0x12345678)
	)

	tests := []struct {
		name     string
		cached   uint32
		imported bool
		want     uint32
	}{
		{
			name:   "derived child uses cached root",
			cached: cached,
			want:   cached,
		},
		{
			name:     "imported child keeps stored root",
			cached:   cached,
			imported: true,
			want:     stored,
		},
		{
			name:   "shell wallet keeps stored root",
			cached: 0,
			want:   stored,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Arrange: One BIP84 child with a stored fingerprint that
			// differs from the wallet's cached root.
			account := uint32(0)
			storedFingerprint := stored
			_, script, pubKey := expectedStoreAddress(
				t, storeDerivationAccountPubKey(t), db.WitnessPubKey,
				0, 0,
			)
			w := &Wallet{
				cfg:               Config{ChainParams: &chainParams},
				masterFingerprint: tc.cached,
			}

			// Act: Convert the Store record through the wallet.
			info, err := w.storeAddressInfo(&db.AddressInfo{
				AccountNumber:        &account,
				MasterKeyFingerprint: &storedFingerprint,
				KeyScope: db.KeyScope(
					waddrmgr.KeyScopeBIP0084,
				),
				AddrType:          db.WitnessPubKey,
				IsImported:        tc.imported,
				HasDerivationPath: true,
				ScriptPubKey:      script,
				PubKey:            pubKey,
			}, btcec.ParsePubKey)

			// Assert: The fingerprint comes from the expected source.
			require.NoError(t, err)
			require.NotNil(t, info.Derivation)
			require.NotNil(t, info.Derivation.MasterKeyFingerprint)
			require.EqualValues(t, tc.want,
				*info.Derivation.MasterKeyFingerprint)
		})
	}
}
