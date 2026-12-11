//go:build itest

package itest

import (
	"bytes"

	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/btcsuite/btcwallet/bwtest"
	"github.com/btcsuite/btcwallet/wallet"
	"github.com/stretchr/testify/require"
)

// syncBurstBlocks is how many blocks a reconnecting peer hands the chain
// backend at once. It is several times the wallet's 100-event subscription
// buffer, so a syncer that falls behind the backend's delivery rate would
// overflow it.
const syncBurstBlocks = 500

// testWalletSyncBlockBurst verifies that a live wallet survives its backend
// connecting a large backlog of blocks at once, as happens when a node's
// only peer reconnects after a long partition or the host wakes from sleep.
// The wallet must reach the new tip and keep serving calls afterwards rather
// than stopping on a chain event buffer overflow.
func testWalletSyncBlockBurst(h *bwtest.HarnessTest) {
	w, _ := h.NewWallet(bwtest.WalletFixture{})
	funding := h.FundWallet(w, oneBTC)
	require.Len(h, funding.WalletOutpoints, 1)

	// Arrange: a second miner extends the current tip in isolation, so the
	// main miner and the backend learn all of its blocks on reconnect.
	peer := h.SpawnTempMiner()
	blocks := peer.MineEmptyBlocks(syncBurstBlocks)
	tip := blocks[len(blocks)-1].BlockHash()
	_, startHeight := h.GetBestBlock()

	// Act: reconnect, so the backlog arrives as one burst.
	h.ConnectToMiner(peer)
	h.WaitForMinerTip(tip, startHeight+syncBurstBlocks)

	// Assert: the wallet catches up and is still running.
	h.AssertWalletSynced(w)
	assertWalletServes(h, w, funding.WalletOutpoints[0], 0)
}

// testWalletSyncDeepReorgBurst verifies that a live wallet survives a reorg
// that disconnects a block holding its funding and connects a much longer
// competing branch in one burst. The wallet must follow the new branch, see
// the funding confirmed again once the miner re-mines it, and keep serving
// calls. Whether the burst overflows the block event buffer depends on how
// fast the backend delivers it, so this covers reorg plus burst handling
// rather than the overflow itself.
func testWalletSyncDeepReorgBurst(h *bwtest.HarnessTest) {
	w, _ := h.NewWallet(bwtest.WalletFixture{})
	_, forkHeight := h.GetBestBlock()
	peer := h.SpawnTempMiner()

	funding := h.FundWallet(w, oneBTC)
	require.Len(h, funding.WalletOutpoints, 1)

	// Arrange: the isolated miner builds a longer branch without the
	// funding block.
	blocks := peer.MineEmptyBlocks(syncBurstBlocks)
	tip := blocks[len(blocks)-1].BlockHash()

	// Act: reconnect, so the reorg and the backlog arrive as one burst.
	h.ConnectToMiner(peer)
	h.WaitForMinerTip(tip, forkHeight+syncBurstBlocks)

	// Assert: the wallet follows the new branch and is still running. The
	// reorged funding is back in the miner's mempool, so the next block
	// confirms it again.
	h.AssertWalletSynced(w)
	assertWalletServes(h, w, funding.WalletOutpoints[0], 1)
}

// testWalletSyncBurstCarriesPayment verifies that a payment confirmed inside a
// block burst reaches the wallet. The burst overflows the live subscription,
// which discards buffered block events along with any wallet transactions
// they carry, so the coin must be recovered by the catch-up scan that follows.
func testWalletSyncBurstCarriesPayment(h *bwtest.HarnessTest) {
	w, _ := h.NewWallet(bwtest.WalletFixture{})
	addr := h.NewWalletAddress(w)
	pkScript, err := txscript.PayToAddrScript(addr)
	require.NoError(h, err)

	// Arrange: the isolated miner matures its first coinbases, pays the
	// wallet from them, and buries the payment under the rest of the
	// burst.
	peer := h.SpawnTempMiner()
	_, startHeight := h.GetBestBlock()

	const matureBlocks = 110
	peer.MineEmptyBlocks(matureBlocks)

	const amount = btcutil.Amount(2_500_000)

	txid := peer.SendOutput(
		&wire.TxOut{Value: int64(amount), PkScript: pkScript},
		bwtest.MinerFeeRate,
	)
	payBlock := peer.MineBlocksAndAssertNumTxns(1, 1)[0]
	require.Equal(h, *txid, payBlock.Transactions[1].TxHash())

	blocks := peer.MineEmptyBlocks(syncBurstBlocks - matureBlocks - 1)
	tip := blocks[len(blocks)-1].BlockHash()

	var coin wire.OutPoint
	for i, out := range payBlock.Transactions[1].TxOut {
		if bytes.Equal(out.PkScript, pkScript) {
			coin = wire.OutPoint{Hash: *txid, Index: uint32(i)}
		}
	}

	require.Equal(h, *txid, coin.Hash)

	// Act: reconnect, so the payment arrives inside the burst.
	h.ConnectToMiner(peer)
	h.WaitForMinerTip(tip, startHeight+syncBurstBlocks)

	// Assert: the wallet holds the coin, confirmed at its burst depth.
	h.AssertWalletSynced(w)

	utxo, err := w.GetUtxo(h.Context(), coin)
	require.NoError(h, err)
	require.Equal(h, amount, utxo.Amount)
	require.Equal(h, int32(syncBurstBlocks-matureBlocks), utxo.Confirmations)

	assertWalletServes(h, w, coin, 0)
}

// assertWalletServes checks that w still follows the chain after a burst: one
// more block must reach it through the live subscription, and a wallet read
// must succeed. numTxns is how many transactions the miner's mempool holds.
func assertWalletServes(h *bwtest.HarnessTest, w *wallet.Wallet,
	coin wire.OutPoint, numTxns int) {

	h.Helper()

	// Mining waits until every harness wallet is synced to the new block,
	// which a wallet stopped by a lost subscription never is.
	h.MineBlocksAndAssertNumTxns(1, numTxns)

	utxo, err := w.GetUtxo(h.Context(), coin)
	require.NoError(h, err)
	require.Equal(h, coin, utxo.OutPoint)
}
