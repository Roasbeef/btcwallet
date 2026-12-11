//go:build itest

package itest

import (
	"errors"
	"math"

	"github.com/btcsuite/btcd/address/v2"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/btcsuite/btcwallet/bwtest"
	"github.com/btcsuite/btcwallet/bwtest/wait"
	"github.com/btcsuite/btcwallet/chain"
	"github.com/btcsuite/btcwallet/wallet"
	"github.com/stretchr/testify/require"
)

// errPhantomPaymentKept reports that a replaced-away payment is still a
// wallet UTXO.
var errPhantomPaymentKept = errors.New("replaced payment still listed")

// outsidePayer is a P2WPKH key outside every wallet, standing in for the
// counterparty that pays the wallet and then replaces the payment.
type outsidePayer struct {
	key      *btcec.PrivateKey
	pkScript []byte
}

// newOutsidePayer derives the outside payer's key and output script.
func newOutsidePayer(h *bwtest.HarnessTest) *outsidePayer {
	key, _ := btcec.PrivKeyFromBytes(
		chainhash.HashB([]byte("unmined cleanup outside payer")),
	)

	hash := address.Hash160(key.PubKey().SerializeCompressed())
	addr, err := address.NewAddressWitnessPubKeyHash(hash, h.NetParams())
	require.NoError(h, err)

	pkScript, err := txscript.PayToAddrScript(addr)
	require.NoError(h, err)

	return &outsidePayer{key: key, pkScript: pkScript}
}

// spend returns a signed tx spending the payer's coin to one output. When
// replaceable is set, the input signals BIP 125 replaceability.
func (p *outsidePayer) spend(h *bwtest.HarnessTest, coin wire.OutPoint,
	coinValue int64, out *wire.TxOut, replaceable bool) *wire.MsgTx {

	tx := wire.NewMsgTx(2)
	txIn := wire.NewTxIn(&coin, nil, nil)

	if replaceable {
		txIn.Sequence = wire.MaxTxInSequenceNum - 2
	}

	tx.AddTxIn(txIn)
	tx.AddTxOut(out)

	fetcher := txscript.NewCannedPrevOutputFetcher(p.pkScript, coinValue)
	witness, err := txscript.WitnessSignature(
		tx, txscript.NewTxSigHashes(tx, fetcher), 0, coinValue,
		p.pkScript, txscript.SigHashAll, p.key, true,
	)
	require.NoError(h, err)

	tx.TxIn[0].Witness = witness

	return tx
}

// testUnminedReplacedPaymentCleared verifies that an incoming payment its
// sender replaces away stops being a wallet coin (btcwallet#1620), and that
// retrying the wallet's unmined transactions does not bring it back. The
// replacement spends only the sender's coin and pays only the sender. The
// wallet watches the payment's foreign input (ADR 0022), so the confirmed
// replacement is delivered and drops the payment at once; before that watch,
// only the missing-inputs cleanup on retry removed the dead payment.
//
// The case needs a full node: the cleanup relies on testmempoolaccept.
func testUnminedReplacedPaymentCleared(h *bwtest.HarnessTest) {
	if _, ok := h.ChainClient.(*chain.NeutrinoClient); ok {
		h.Skip("missing-inputs cleanup requires testmempoolaccept")
	}

	// Arrange: fund an outside payer, then have it pay the wallet with a
	// replaceable tx.
	receiver, _ := h.NewWallet(bwtest.WalletFixture{})
	payer := newOutsidePayer(h)

	fundingHash := h.SendOutput(
		wire.NewTxOut(oneBTC, payer.pkScript), bwtest.MinerFeeRate,
	)
	fundingTx := h.AssertTxInMempool(*fundingHash)
	h.MineBlockWithTx(fundingTx)

	coin := wire.OutPoint{Hash: *fundingHash}
	for i, out := range fundingTx.TxOut {
		if string(out.PkScript) == string(payer.pkScript) {
			coin.Index = uint32(i)
		}
	}

	receiverScript, err := txscript.PayToAddrScript(
		h.NewWalletAddress(receiver),
	)
	require.NoError(h, err)

	payment := payer.spend(
		h, coin, oneBTC, wire.NewTxOut(oneBTC-1_000, receiverScript),
		true,
	)
	_, err = h.ChainClient.SendRawTransaction(payment, false)
	require.NoError(h, err)

	paymentOut := wire.OutPoint{Hash: payment.TxHash()}
	err = wait.NoError(func() error {
		_, err := receiver.GetUtxo(h.Context(), paymentOut)

		return err
	}, pollTimeout)
	require.NoError(h, err, "receiver did not see the payment")

	// Act: the payer replaces the payment with a higher-fee tx paying only
	// itself, and the replacement confirms.
	replacement := payer.spend(
		h, coin, oneBTC, wire.NewTxOut(oneBTC-10_000, payer.pkScript),
		false,
	)
	_, err = h.ChainClient.SendRawTransaction(replacement, false)
	require.NoError(h, err)
	h.MineBlockWithTx(replacement)
	h.AssertWalletSynced(receiver)

	// paymentDropped reports nil once the payment is no longer a wallet
	// coin.
	paymentDropped := func() error {
		_, err := receiver.GetUtxo(h.Context(), paymentOut)
		switch {
		case err == nil:
			return errPhantomPaymentKept

		case errors.Is(err, wallet.ErrUnknownOutput):
			return nil

		default:
			return err
		}
	}

	// The wallet watches the payment's foreign input, so the confirmed
	// replacement is delivered and drops the payment without waiting for
	// a retry. The intermediate state, where the payment is still listed
	// until the wallet retries its unmined transactions, no longer exists.
	require.NoError(h, wait.NoError(paymentDropped, pollTimeout))

	// Re-entering live mode, as a restart or reconnect does, retries the
	// wallet's unmined transactions. A short resync takes the same path.
	_, tipHeight := h.GetBestBlock()
	require.NoError(h, receiver.Resync(h.Context(), uint32(tipHeight-1)))
	h.AssertWalletSynced(receiver)

	// Assert: the retry has nothing left to clear, and the payment stays
	// out of the wallet's coins.
	require.NoError(h, paymentDropped())

	utxos, err := receiver.ListUnspent(h.Context(), wallet.UtxoQuery{
		MaxConfs: math.MaxInt32,
	})
	require.NoError(h, err)
	require.Empty(h, utxos)
}
