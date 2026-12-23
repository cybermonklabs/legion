package natscallout

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"strings"
	"sync"

	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/nacl/box"
)

type issuerKey struct {
	nkeys.KeyPair
	public  string
	private ed25519.PrivateKey
}

func rawSeed(key nkeys.KeyPair) ([]byte, error) {
	seed, err := key.Seed()
	if err != nil {
		return nil, err
	}
	_, raw, err := nkeys.DecodeSeed(seed)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func newIssuerKey(key nkeys.KeyPair) (*issuerKey, error) {
	raw, err := rawSeed(key)
	if err != nil {
		return nil, err
	}
	public, err := key.PublicKey()
	if err != nil {
		return nil, err
	}
	return &issuerKey{KeyPair: key, public: public, private: ed25519.NewKeyFromSeed(raw)}, nil
}

func (k *issuerKey) PublicKey() (string, error) {
	if k.private == nil {
		return k.KeyPair.PublicKey()
	}
	return k.public, nil
}

func (k *issuerKey) Sign(input []byte) ([]byte, error) {
	if k.private == nil {
		return k.KeyPair.Sign(input)
	}
	return ed25519.Sign(k.private, input), nil
}

func (k *issuerKey) Wipe() {
	k.KeyPair.Wipe()
	clear(k.private)
	k.private = nil
}

type curveKey struct {
	nkeys.KeyPair
	private     [curveKeyBytes]byte
	ecdhPrivate *ecdh.PrivateKey
	wiped       bool

	mu     sync.Mutex
	shared map[string]*[curveKeyBytes]byte
}

const curveKeyBytes = 32

const curveNonceBytes = 24

var curveKeyLineBreaks = strings.NewReplacer("\r", "", "\n", "")

const curveSharedBound = 16

func newCurveKey(key nkeys.KeyPair) (*curveKey, error) {
	raw, err := rawSeed(key)
	if err != nil {
		return nil, err
	}
	k := &curveKey{KeyPair: key, shared: map[string]*[curveKeyBytes]byte{}}
	copy(k.private[:], raw)
	clear(raw)
	if k.ecdhPrivate, err = ecdh.X25519().NewPrivateKey(k.private[:]); err != nil {
		return nil, err
	}
	return k, nil
}

func (k *curveKey) sharedWith(server string) (*[curveKeyBytes]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if shared, kept := k.shared[server]; kept {
		return shared, nil
	}
	public, err := decodeCurvePublic(server)
	if err != nil {
		return nil, err
	}
	peer, err := ecdh.X25519().NewPublicKey(public[:])
	if err != nil {
		return nil, err
	}
	secret, err := k.ecdhPrivate.ECDH(peer)
	if err != nil {
		return nil, err
	}
	clear(secret)
	shared := new([curveKeyBytes]byte)
	box.Precompute(shared, public, &k.private)
	if len(k.shared) >= curveSharedBound {
		clear(k.shared)
	}
	k.shared[server] = shared
	return shared, nil
}

func decodeCurvePublic(public string) (*[curveKeyBytes]byte, error) {
	alg, raw, err := nkeys.DecodeWithAlg(nkeys.PrefixByteCurve, []byte(curveKeyLineBreaks.Replace(public)))
	if err != nil {
		return nil, err
	}
	if alg != nkeys.AlgX25519 || len(raw) != curveKeyBytes {
		clear(raw)
		return nil, nkeys.ErrInvalidCurveKey
	}
	return (*[curveKeyBytes]byte)(raw), nil
}

func (k *curveKey) Seal(input []byte, recipient string) ([]byte, error) {
	return k.SealWithRand(input, recipient, rand.Reader)
}

func (k *curveKey) SealWithRand(input []byte, recipient string, random io.Reader) ([]byte, error) {
	if k.wiped {
		return k.KeyPair.SealWithRand(input, recipient, random)
	}
	shared, err := k.sharedWith(recipient)
	if err != nil {
		return nil, nkeys.ErrInvalidRecipient
	}
	if random == nil {
		random = rand.Reader
	}
	var nonce [curveNonceBytes]byte
	if _, err := io.ReadFull(random, nonce[:]); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(nkeys.XKeyVersionV1)+curveNonceBytes+len(input)+box.Overhead)
	out = append(append(out, nkeys.XKeyVersionV1...), nonce[:]...)
	return box.SealAfterPrecomputation(out, input, &nonce, shared), nil
}

func (k *curveKey) Open(input []byte, sender string) ([]byte, error) {
	if k.wiped {
		return k.KeyPair.Open(input, sender)
	}
	version := len(nkeys.XKeyVersionV1)
	if len(input) < version {
		return nil, nkeys.ErrInvalidEncrypted
	}
	if !bytes.Equal(input[:version], []byte(nkeys.XKeyVersionV1)) {
		return nil, nkeys.ErrInvalidEncVersion
	}
	header := version + curveNonceBytes
	if len(input) < header+box.Overhead {
		return nil, nkeys.ErrInvalidEncrypted
	}
	shared, err := k.sharedWith(sender)
	if err != nil {
		return nil, nkeys.ErrInvalidSender
	}
	var nonce [curveNonceBytes]byte
	copy(nonce[:], input[version:header])
	opened, ok := box.OpenAfterPrecomputation(nil, input[header:], &nonce, shared)
	if !ok {
		return nil, nkeys.ErrCouldNotDecrypt
	}
	return opened, nil
}

func (k *curveKey) Wipe() {
	k.KeyPair.Wipe()
	k.wiped = true
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.private[:])
	k.ecdhPrivate = nil
	for _, shared := range k.shared {
		clear(shared[:])
	}
	clear(k.shared)
}
