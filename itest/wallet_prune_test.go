//go:build itest

package itest

import (
	"github.com/btcsuite/btcd/btcutil/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/btcsuite/btcwallet/bwtest"
	"github.com/stretchr/testify/require"
)

const (
	// prunedOfflineBlocks is how many blocks are mined after the offline
	// deposit. Core keeps the last 288 blocks and -fastprune block files
	// hold roughly 250 empty regtest blocks, so this leaves the deposit's
	// whole file below the prune height.
	prunedOfflineBlocks = 700

	// coreMinBlocksToKeep is Core's MIN_BLOCKS_TO_KEEP: pruneblockchain never
	// prunes within this many blocks of the tip.
	coreMinBlocksToKeep = 288
)

// testWalletSyncPrunedCatchUp checks that a wallet closed while its pruned
// bitcoind backend prunes past the wallet's sync tip still catches up and
// credits a deposit confirmed while it was closed. The backend has no filter
// index, so the catch-up downloads every full block in the gap.
func testWalletSyncPrunedCatchUp(h *bwtest.HarnessTest) {
	assertPrunedCatchUp(h, false)
}

// testWalletSyncPrunedCatchUpFilters is testWalletSyncPrunedCatchUp on a
// backend that serves compact filters, so the catch-up downloads only the
// matched, pruned deposit block.
func testWalletSyncPrunedCatchUpFilters(h *bwtest.HarnessTest) {
	assertPrunedCatchUp(h, true)
}

// assertPrunedCatchUp runs the pruned catch-up scenario with or without the
// backend's compact filter index.
func assertPrunedCatchUp(h *bwtest.HarnessTest, blockFilterIndex bool) {
	// Only the bitcoind itest jobs install Core, and only Core prunes.
	if h.Backend.Name() != "bitcoind" {
		h.Skip("pruned catch-up requires bitcoind")
	}

	// Arrange: funding returns only once the wallet has synced the funding
	// block, so the later gap starts above it and the reopen is a catch-up,
	// not an initial sync. The wallet derives its deposit address while
	// open, so the address is watched when the wallet later reopens.
	pruned := h.UsePrunedBitcoind(blockFilterIndex)
	w, funding := h.NewWallet(bwtest.WalletFixture{
		Amounts: []btcutil.Amount{oneBTC},
	})
	pkScript, err := txscript.PayToAddrScript(h.NewWalletAddress(w))
	require.NoError(h, err)

	var (
		depositTxid  chainhash.Hash
		depositBlock chainhash.Hash
	)

	// Act: while the wallet is closed, confirm a deposit, bury it, and
	// prune the backend past it. Then reopen the wallet.
	w = h.ReloadWalletAfter(w, func() {
		txid := h.SendOutput(&wire.TxOut{
			Value:    oneBTC,
			PkScript: pkScript,
		}, bwtest.MinerFeeRate)
		block := h.MineBlockWithTx(h.AssertTxInMempool(*txid))
		depositTxid, depositBlock = *txid, block.BlockHash()

		h.GenerateBlocks(prunedOfflineBlocks)
		_, tip := h.GetBestBlock()
		pruneHeight := pruned.Prune(tip - coreMinBlocksToKeep)
		h.Logf("funded at height %d, deposit at height %d, pruned "+
			"backend below height %d, tip %d", funding.BlockHeight,
			funding.BlockHeight+1, pruneHeight, tip)

		// The scenario only holds if the deposit's block is gone.
		require.False(h, pruned.HasBlock(depositBlock),
			"deposit block %v was not pruned", depositBlock)
	})

	// Assert: the reopened wallet reaches the tip and holds the deposit.
	h.AssertWalletSynced(w)

	deposit, err := w.GetTx(h.Context(), depositTxid)
	require.NoError(h, err)
	require.Equal(h, btcutil.Amount(oneBTC), deposit.Value)
	require.NotNil(h, deposit.Block)
	require.Equal(h, depositBlock, deposit.Block.Hash)
}
