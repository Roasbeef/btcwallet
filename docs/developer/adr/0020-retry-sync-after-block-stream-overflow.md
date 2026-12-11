# ADR 0020: Retry Sync After Block Stream Overflow

## Status

- **Status:** Proposed
- **Date:** 2026-12-10

## Relationships

- **Amends:** [ADR 0017](0017-manager-chain-routing.md) for the Wallet's
  response to a block stream overflow.
- **Supersedes:** None.
- **Amended by:** None.
- **Superseded by:** None.

## 1. Problem

ADR 0017 routes every subscription loss observed while relying on a live
subscription, including a block stream overflow, to a single-Wallet fatal
stop. Nothing restarts a stopped Wallet, so it stays down for the rest of the
process lifetime.

An overflow is reachable without any fault: it happens whenever the backend
connects more than 100 blocks faster than the syncer applies them. A node
whose only peer comes back after a long partition, or whose host wakes from
sleep, sees exactly that. The `wallet sync block burst` integration test
reproduces it on btcd, bitcoind and Neutrino with a 500-block reconnect.

An embedding daemon keeps running after the stop. In lnd's case that means a
node with open channels and no on-chain wallet: it can't sweep, fund, or bump
fees until an operator restarts it.

## 2. Context

The syncer already recovers from a large gap without a subscription. When
the wallet is more than a few blocks behind, `advanceChainSync` retires the
live subscription, catches up by batch scan with ancestry checks, and opens a
fresh subscription at the tip. Before an overflow error reaches the
controller, the syncer has already retired the subscription and aborted any
in-flight batch, so it never commits past dropped events. That is the same
state a restarted sync run starts from.

### Constraints

- A batch must never commit past dropped block events, disconnects included.
- Sibling Wallets must not be stalled by one slow subscriber.
- Every other subscription loss keeps its fatal treatment.

## 3. Decision

A block stream overflow ends the current sync run with the error, as before,
but the controller treats it as transient: it restarts the sync loop with the
usual retry backoff instead of sending the Wallet to Manager for teardown.
The restarted run catches up from persisted state and opens a new
subscription at the tip.

Source shutdown and any other subscription error still stop the Wallet as
ADR 0017 describes.

## 4. Rationale

An overflow means the subscriber fell behind, not that the chain source
failed or that state is inconsistent. The recovery path already exists and is
exercised by every large-gap catch-up, so retrying adds no new mechanism. The
chain client still retires only the slow subscription, so sibling isolation
is unchanged.

## 5. Alternatives Considered

### Alternative: Unbounded block stream

Restores the pre-rewrite queue and never overflows, but gives up the memory
bound ADR 0017 chose and couples a slow Wallet's backlog to process memory.

### Alternative: Larger buffer

Moves the threshold without removing the failure; a long enough partition
still stops the Wallet.

### Alternative: Treat overflow as a gap inside the syncer

Clearing the subscription and continuing in place from every
`handleSubClosed` caller would let a batch in flight commit past dropped
disconnects, which the existing pre-commit check exists to prevent.

## 6. Consequences

### Positive

- A Wallet survives a burst of any length and returns to live mode on its own.
- No new recovery code: the retry reuses the existing catch-up path.

### Negative and Risks

- A backend that keeps outpacing the syncer makes the Wallet cycle through
  catch-up instead of stopping. Each cycle still makes progress, and the retry
  backoff bounds how often it reopens a subscription.
- The Wallet reports Syncing during the retry backoff and the catch-up that
  follows, so callers that gate on Synced wait slightly longer.
- Restarting the loop cancels an in-flight targeted account rescan. Such a
  rescan has no waiting caller, so the syncer logs a warning naming the
  dropped height range and the rescan must be requested again. Other retried
  errors already had this effect before this decision.

## 7. Implementation Overview

`Wallet.runSyncLoop` excludes `chain.ErrEventSubscriptionBufferFull` from the
fatal `ErrEventSubscriptionClosed` branch, so the error takes the retry path.

## 8. References

- [ADR 0017: Direct Wallet Chain Subscriptions](0017-manager-chain-routing.md)
