package natscallout

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"sync"

	"github.com/nats-io/nkeys"
	"golang.org/x/crypto/nacl/box"
)

// The two keys answer uses on every request do, through nkeys, work whose result never changes
// for the key: nkeys derives an account key's ed25519 private key from its seed at every Sign, and
// its public key at every PublicKey, which jwt's Encode asks for each claim it signs; and it
// computes the curve25519 shared key of the service's curve key and the server's at every Open
// and every Seal. A request answered with an admission is opened once and sealed once and signs
// two claims, so four curve25519 scalar multiplications and four ed25519 key derivations of its
// cost were that repeated work: 37% of the service's CPU in the restart storm at the broker
// container's 500m limit (TestACalloutStormAfterAServerRestartAdmitsEveryConnection, a CPU profile
// of its returning service), where that limit had the service refuse requests past their budget at
// the wait for a decision slot in 2 of 20 runs. issuerKey and curveKey keep each result once.

// issuerKey is the account key the service signs every answer with, its ed25519 private key and
// its public key derived once (newIssuerKey); every other method is the nkeys key's own.
type issuerKey struct {
	nkeys.KeyPair
	public  string
	private ed25519.PrivateKey
}

func newIssuerKey(key nkeys.KeyPair) (*issuerKey, error) {
	seed, err := key.Seed()
	if err != nil {
		return nil, err
	}
	_, raw, err := nkeys.DecodeSeed(seed)
	if err != nil {
		return nil, err
	}
	public, err := key.PublicKey()
	if err != nil {
		return nil, err
	}
	return &issuerKey{KeyPair: key, public: public, private: ed25519.NewKeyFromSeed(raw)}, nil
}

// PublicKey is the key's public key, as nkeys encodes it.
func (k *issuerKey) PublicKey() (string, error) { return k.public, nil }

// Sign signs input as nkeys signs it: ed25519 over input with the key's private key.
func (k *issuerKey) Sign(input []byte) ([]byte, error) { return ed25519.Sign(k.private, input), nil }

// curveKey is the service's curve key, which opens every request the server seals to it and seals
// every answer to the server's curve key, with the shared key of each server key it meets computed
// once (shared); every other method is the nkeys key's own. Open and Seal read and write nkeys'
// own format: the version "xkv1", the nonce and the nacl box.
type curveKey struct {
	nkeys.KeyPair
	private [curveKeyBytes]byte

	mu     sync.Mutex
	shared map[string]*[curveKeyBytes]byte
}

// curveKeyBytes is the length of a raw curve25519 key.
const curveKeyBytes = 32

// curveNonceBytes is the length of a nacl box's nonce.
const curveNonceBytes = 24

// curveSharedBound is how many servers' shared keys a curveKey keeps: each nats-server makes a
// curve key of its own at each start, and the hub runs three (clusteredHubServers in
// packages/envoy/infra/gcp), so the bound holds the keys of several restarts of each. Past it the
// keys kept are dropped together and computed again as their servers' requests come, so requests
// that name many server keys cannot grow what the service holds.
const curveSharedBound = 16

func newCurveKey(key nkeys.KeyPair) (*curveKey, error) {
	seed, err := key.Seed()
	if err != nil {
		return nil, err
	}
	_, raw, err := nkeys.DecodeSeed(seed)
	if err != nil {
		return nil, err
	}
	if len(raw) != curveKeyBytes {
		return nil, nkeys.ErrInvalidCurveSeed
	}
	k := &curveKey{KeyPair: key, shared: map[string]*[curveKeyBytes]byte{}}
	copy(k.private[:], raw)
	return k, nil
}

// sharedWith is the shared key of this key and server, a curve public key as nkeys encodes it, or
// err when server is no such key.
func (k *curveKey) sharedWith(server string) (*[curveKeyBytes]byte, error) {
	k.mu.Lock()
	shared, kept := k.shared[server]
	k.mu.Unlock()
	if kept {
		return shared, nil
	}
	raw, err := nkeys.Decode(nkeys.PrefixByteCurve, []byte(server))
	if err != nil || len(raw) != curveKeyBytes {
		return nil, err
	}
	var public [curveKeyBytes]byte
	copy(public[:], raw)
	shared = new([curveKeyBytes]byte)
	box.Precompute(shared, &public, &k.private)
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(k.shared) >= curveSharedBound {
		clear(k.shared)
	}
	k.shared[server] = shared
	return shared, nil
}

// Seal seals input to recipient, a curve public key, as nkeys' Seal does, with a nonce from
// crypto/rand.
func (k *curveKey) Seal(input []byte, recipient string) ([]byte, error) {
	return k.SealWithRand(input, recipient, rand.Reader)
}

// SealWithRand is Seal with the nonce read from random.
func (k *curveKey) SealWithRand(input []byte, recipient string, random io.Reader) ([]byte, error) {
	shared, err := k.sharedWith(recipient)
	if err != nil || shared == nil {
		return nil, nkeys.ErrInvalidRecipient
	}
	var nonce [curveNonceBytes]byte
	if _, err := io.ReadFull(random, nonce[:]); err != nil {
		return nil, err
	}
	out := make([]byte, 0, len(nkeys.XKeyVersionV1)+curveNonceBytes+len(input)+box.Overhead)
	out = append(append(out, nkeys.XKeyVersionV1...), nonce[:]...)
	return box.SealAfterPrecomputation(out, input, &nonce, shared), nil
}

// Open opens input, sealed by sender, a curve public key, as nkeys' Open does.
func (k *curveKey) Open(input []byte, sender string) ([]byte, error) {
	header := len(nkeys.XKeyVersionV1) + curveNonceBytes
	if len(input) <= header {
		return nil, nkeys.ErrInvalidEncrypted
	}
	if !bytes.Equal(input[:len(nkeys.XKeyVersionV1)], []byte(nkeys.XKeyVersionV1)) {
		return nil, nkeys.ErrInvalidEncVersion
	}
	shared, err := k.sharedWith(sender)
	if err != nil || shared == nil {
		return nil, nkeys.ErrInvalidSender
	}
	var nonce [curveNonceBytes]byte
	copy(nonce[:], input[len(nkeys.XKeyVersionV1):header])
	opened, ok := box.OpenAfterPrecomputation(nil, input[header:], &nonce, shared)
	if !ok {
		return nil, nkeys.ErrCouldNotDecrypt
	}
	return opened, nil
}
