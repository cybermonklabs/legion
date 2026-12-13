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
// and every Seal. Each admitted request needs two service-side shared-key scalar multiplications
// (one box.Open and one box.Seal) and four repeated issuer key derivations (two JWT encodes, each
// calling PublicKey and Sign). issuerKey and curveKey cache those results until Wipe, after which
// each answers as its nkeys key, wiped, does.

// issuerKey is the account key the service signs every answer with, its ed25519 private key and
// its public key derived once (newIssuerKey); every other method but Wipe is the nkeys key's own.
// Once Wipe has erased the private key, which it leaves nil, Sign and PublicKey are the nkeys
// key's own too, and answer what nkeys answers for a wiped key.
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

// PublicKey is the key's public key, as nkeys encodes it; once the key is wiped, it is the nkeys
// key's own answer.
func (k *issuerKey) PublicKey() (string, error) {
	if k.private == nil {
		return k.KeyPair.PublicKey()
	}
	return k.public, nil
}

// Sign signs input as nkeys signs it: ed25519 over input with the key's private key; once the
// key is wiped, it is the nkeys key's own answer.
func (k *issuerKey) Sign(input []byte) ([]byte, error) {
	if k.private == nil {
		return k.KeyPair.Sign(input)
	}
	return ed25519.Sign(k.private, input), nil
}

// Wipe wipes the nkeys key as nkeys' own Wipe does, which randomizes its seed and drops it (nkeys
// v0.4.16 keypair.go:69-72), so that its Sign and PublicKey answer the error of a seed that does
// not decode, and erases the private key derived from that seed. Like nkeys' own Wipe, it is not
// safe beside the key's other methods.
func (k *issuerKey) Wipe() {
	k.KeyPair.Wipe()
	clear(k.private)
	k.private = nil
}

// curveKey is the service's curve key, which opens every request the server seals to it and seals
// every answer to the server's curve key, with the shared key of each server key it meets computed
// once (shared); every other method but Wipe is the nkeys key's own. Open and Seal read and write
// nkeys' own format: the version "xkv1", the nonce and the nacl box. Once Wipe has erased the raw
// private key and the shared keys, and set wiped, Open and Seal are the nkeys key's own too,
// which open and seal as the new key nkeys' Wipe leaves.
type curveKey struct {
	nkeys.KeyPair
	private [curveKeyBytes]byte
	wiped   bool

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
	raw, err := rawSeed(key)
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
	if k.wiped {
		return k.KeyPair.SealWithRand(input, recipient, random)
	}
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
	if k.wiped {
		return k.KeyPair.Open(input, sender)
	}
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

// Wipe wipes the nkeys key as nkeys' own Wipe does, which leaves it a new curve key of a random
// seed (nkeys v0.4.16 xkeys.go:177-179), and erases the raw private key and the shared keys
// computed from the old one, so that Open and Seal open and seal as the key PublicKey then
// reports. Like nkeys' own Wipe, it is not safe beside the key's other methods.
func (k *curveKey) Wipe() {
	k.KeyPair.Wipe()
	k.wiped = true
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.private[:])
	for _, shared := range k.shared {
		clear(shared[:])
	}
	clear(k.shared)
}
