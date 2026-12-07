package natscallout

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base32"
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

// curvePublicBytes is the length of a curve public key as nkeys encodes it, once decoded: its
// prefix byte, the raw key and a CRC-16.
const curvePublicBytes = 1 + curveKeyBytes + 2

// curvePublicEncoding is nkeys' own encoding of a key: base32 with no padding (nkeys' b32Enc).
var curvePublicEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// curveSharedBound is how many servers' shared keys a curveKey keeps: each nats-server makes a
// curve key of its own at each start, and the hub runs three (clusteredHubServers in
// packages/envoy/infra/gcp), so the bound holds the keys of several restarts of each. Past it the
// keys kept are dropped together and computed again as their servers' requests come, so requests
// that name many server keys cannot grow what the service holds.
const curveSharedBound = 16

// newCurveKey is key, a curve key pair, with its raw private key read once. Its seed is 32 bytes:
// nkeys.FromCurveSeed, which nkeys.FromSeed makes every curve key pair of a seed with, refuses any
// other (nkeys v0.4.16 xkeys.go:65), and CreateCurveKeys makes one of 32.
func newCurveKey(key nkeys.KeyPair) (*curveKey, error) {
	seed, err := key.Seed()
	if err != nil {
		return nil, err
	}
	_, raw, err := nkeys.DecodeSeed(seed)
	if err != nil {
		return nil, err
	}
	k := &curveKey{KeyPair: key, shared: map[string]*[curveKeyBytes]byte{}}
	copy(k.private[:], raw)
	return k, nil
}

// sharedWith is the shared key of this key and server, a curve public key as nkeys encodes it, or
// the error decodeCurvePublic answers when server is no such key. A key not yet kept is decoded
// and its shared key computed under k's lock, so the first requests that name a server key at
// once compute its shared key once.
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
	shared := new([curveKeyBytes]byte)
	box.Precompute(shared, public, &k.private)
	if len(k.shared) >= curveSharedBound {
		clear(k.shared)
	}
	k.shared[server] = shared
	return shared, nil
}

// decodeCurvePublic is the raw key of public, a curve public key as nkeys encodes it, decoded as
// nkeys' own Seal and Open decode one (decodePubCurveKey, nkeys v0.4.16 xkeys.go:91-120): base32
// with no padding of exactly curvePublicBytes, whose prefix byte is exactly PrefixByteCurve, under
// a CRC that holds. It refuses what nkeys refuses, with the error nkeys answers: base32's own,
// ErrInvalidCurveKey for another length, ErrInvalidPublicKey for another prefix byte and
// ErrInvalidChecksum for a CRC that does not hold. The one difference is a key that decodes to
// more bytes, which nkeys decodes into a buffer of curvePublicBytes and panics on: here it is
// ErrInvalidCurveKey.
func decodeCurvePublic(public string) (*[curveKeyBytes]byte, error) {
	raw := make([]byte, curvePublicEncoding.DecodedLen(len(public)))
	n, err := curvePublicEncoding.Decode(raw, []byte(public))
	if err != nil {
		return nil, err
	}
	if n != curvePublicBytes {
		return nil, nkeys.ErrInvalidCurveKey
	}
	if nkeys.PrefixByte(raw[0]) != nkeys.PrefixByteCurve {
		return nil, nkeys.ErrInvalidPublicKey
	}
	// nkeys.Decode checks the CRC as decodePubCurveKey does; the prefix byte it compares with its
	// low 3 bits masked is already exact here, so the CRC is all it can refuse.
	if _, err := nkeys.Decode(nkeys.PrefixByteCurve, []byte(public)); err != nil {
		return nil, err
	}
	return (*[curveKeyBytes]byte)(raw[1 : 1+curveKeyBytes]), nil
}

// Seal seals input to recipient, a curve public key, as nkeys' Seal does, with a nonce from
// crypto/rand.
func (k *curveKey) Seal(input []byte, recipient string) ([]byte, error) {
	return k.SealWithRand(input, recipient, rand.Reader)
}

// SealWithRand is Seal with the nonce read from random.
func (k *curveKey) SealWithRand(input []byte, recipient string, random io.Reader) ([]byte, error) {
	shared, err := k.sharedWith(recipient)
	if err != nil {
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
	if err != nil {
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
