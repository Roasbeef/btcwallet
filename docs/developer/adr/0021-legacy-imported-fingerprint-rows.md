# ADR 0021: Legacy Imported Fingerprint Rows in kvdb

## Status

- **Status:** Proposed
- **Date:** 2026-12-10

## Relationships

- **Amends:** [ADR 0013](0013-normalized-account-address-identity.md) for how
  kvdb reads imported account rows that have no side-bucket fingerprint.
- **Supersedes:** None.
- **Amended by:** None.
- **Superseded by:** None.

## 1. Problem

ADR 0013 makes the master fingerprint of an imported account optional: nil
means the caller omitted it, and `&0` is a supplied fingerprint that happens
to be zero. kvdb keeps that distinction in the `account-master-fingerprint`
side bucket. A row with no side-bucket entry falls back to the waddrmgr native
value, and the first implementation read a native zero as nil.

Every imported account written before the side bucket existed has no entry.
lnd before the SQL port created each remote-signer (watch-only) wallet by
importing every account xpub with fingerprint zero, and built PSBT
derivation origins from that zero. After an upgrade those rows read back as
nil, `GetDerivationInfo` fails for every address under them, and the node can
no longer have its remote signer sign any of its on-chain inputs
(btcwallet#1628).

## 2. Context

waddrmgr's `NewAccountWatchingOnly` always took a fingerprint argument, so a
legacy imported row never omitted one: its native value, zero included, is
what the caller supplied. Omission only became expressible with the new
`CreateImportedAccount` and its `*MasterFingerprint` parameter.

### Constraints

- The kvdb layout must stay readable by v0.19.0, which rejects any value in
  `account-master-fingerprint` that is not four bytes wide.
- SQL semantics do not change. SQL stores the fingerprint as a nullable column
  and never had legacy rows.

## 3. Decision

kvdb reads an imported account's fingerprint in this order:

1. A four-byte value in `account-master-fingerprint` is the fingerprint.
2. An entry for the account in the new `account-fingerprint-omitted` bucket
   means the caller omitted the fingerprint, and it reads back as nil.
3. Otherwise the row is legacy and its native waddrmgr value is the
   fingerprint, including zero.

`CreateImportedAccount` writes the omission marker when
`MasterFingerprint` is nil, and writes the value to the side bucket otherwise.
Derived accounts keep their existing rule.

## 4. Rationale

The native value of a legacy row is the only record of what the caller
supplied, and for lnd it is the value every PSBT the wallet ever produced was
built with. Reading it as known restores old behavior for all legacy rows. An
explicit marker for omission keeps the ADR 0013 distinction for accounts
created after the side bucket. The marker lives in its own bucket so the
fingerprint bucket keeps a single four-byte value shape that older releases
can parse.

## 5. Alternatives Considered

### Alternative: Empty value in the fingerprint bucket

Rejected. It needs no new bucket, but v0.19.0 fails to read any account
carrying the marker, so a downgrade breaks.

### Alternative: Migrate legacy rows to write `&0`

Rejected. A migration has to tell legacy rows from v0.19.0 rows with an
omitted fingerprint, which need the same marker this decision adds, and adds
a version bump for no gain over reading the native value.

## 6. Consequences

### Positive

- Upgraded remote-signer wallets keep signing.
- A downgrade to v0.19.0 still opens the wallet; accounts with an omission
  marker read as nil there too, since v0.19.0 maps a native zero to nil.

### Negative and Risks

- An imported account created with a nil fingerprint by v0.19.0 before this
  change has no marker, so it now reads as `&0`. That matches what v0.18.1
  produced for the same account, and PSBT origins carry a zero fingerprint as
  they did then.

## 7. Implementation Overview

`wallet/internal/db/kvdb/accountstore_fingerprints.go` holds the buckets,
`readAccountMasterFingerprint`, and `resolveImportedMasterFingerprint`.
`TestLegacyWatchOnlyZeroFingerprintIsKnown` and
`TestOmittedFingerprintKeepsSideBucketReadable` cover the legacy read and the
downgrade layout.

## 8. References

- btcwallet#1628.
- [ADR 0013](0013-normalized-account-address-identity.md).
