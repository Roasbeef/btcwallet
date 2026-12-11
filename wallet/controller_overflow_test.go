package wallet

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/btcsuite/btcwallet/chain"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// TestRunSyncLoopRetriesBufferOverflow verifies that the sync loop restarts
// the syncer after its block event buffer overflows instead of stopping the
// Wallet, while any other subscription loss still stops it.
//
// An overflow only means the backend connected blocks faster than the syncer
// applied them, such as when its peer reconnects after a long partition. The
// syncer has already aborted without committing past the dropped events, so a
// retry catches up from persisted state. A stopped Wallet would leave a
// caller such as lnd running without a wallet until it restarts.
func TestRunSyncLoopRetriesBufferOverflow(t *testing.T) {
	t.Parallel()

	overflow := fmt.Errorf("%w: %w", ErrEventSubscriptionClosed,
		chain.ErrEventSubscriptionBufferFull)

	testCases := []struct {
		name      string
		err       error
		wantFatal bool
	}{
		{
			name:      "buffer overflow retries",
			err:       overflow,
			wantFatal: false,
		},
		{
			name:      "source closed stops",
			err:       ErrEventSubscriptionClosed,
			wantFatal: true,
		},
		{
			name: "wrapped source error stops",
			err: fmt.Errorf("%w: %w", ErrEventSubscriptionClosed,
				errors.New("chain source failed")),
			wantFatal: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			t.Cleanup(cancel)

			fatal := make(chan *Wallet, 1)
			proc := &mockChainProcessor{}
			w := &Wallet{
				cfg: Config{
					WalletSyncRetryInterval: time.Millisecond,
				},
				lifetimeCtx:   ctx,
				cancel:        cancel,
				fatalStopChan: fatal,
				sync:          proc,
			}

			// The first run ends with the subscription error. A
			// retried run stands for a healthy syncer and returns
			// once the Wallet shuts down.
			proc.On("run", mock.Anything).Return(tc.err).Once()

			retried := make(chan struct{})
			proc.On("run", mock.Anything).Run(func(mock.Arguments) {
				close(retried)

				<-ctx.Done()
			}).Return(nil).Maybe()

			done := make(chan struct{})
			go func() {
				defer close(done)

				w.runSyncLoop()
			}()

			if tc.wantFatal {
				select {
				case got := <-fatal:
					require.Same(t, w, got)
				case <-time.After(5 * time.Second):
					t.Fatal("wallet was not sent for a fatal stop")
				}

				<-done
				proc.AssertNumberOfCalls(t, "run", 1)

				return
			}

			select {
			case <-retried:
			case <-fatal:
				t.Fatal("overflow stopped the wallet")
			case <-time.After(5 * time.Second):
				t.Fatal("sync loop did not retry")
			}

			cancel()
			<-done
			require.Empty(t, fatal)
		})
	}
}
