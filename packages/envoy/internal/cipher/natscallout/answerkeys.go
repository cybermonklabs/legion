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

// The two keys answer uses on every request do, through nkeys, work whose result never changes
// for the key: nkeys v0.5.1 encodes an account key's public key at every PublicKey, which jwt's
// Encode asks for each claim it signs (keypair.go:212-229); and it computes the curve25519 shared
// key of the service's curve key and the server's at every Open and every Seal, with a second
// scalar multiplication through crypto/ecdh that refuses a key of low order (x25519SharedBoxKey).
// Each admitted request needs one box.Open and one box.Seal, four scalar multiplications through
// nkeys, and two public-key encodings (two JWT encodes). issuerKey and curveKey keep those results
// until Wipe, curveKey once per server key, after which each answers as its nkeys key, wiped, does.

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

// Wipe wipes the nkeys key as nkeys' own Wipe does, which clears its seed and private key (nkeys
// v0.5.1 keypair.go:184-191), so that its Sign and PublicKey answer nkeys' error for a wiped key,
// and erases the private key derived from that seed. Like nkeys' own Wipe, it is not safe beside
// the key's other methods.
func (k *issuerKey) Wipe() {
	k.KeyPair.Wipe()
	clear(k.private)
	k.private = nil
}

// curveKey is the service's curve key, which opens every request the server seals to it and seals
// every answer to the server's curve key, with the shared key of each server key it meets computed
// once (shared); every other method but Wipe is the nkeys key's own. Open and Seal read and write
// nkeys' own format: the version "xkv1", the nonce and the nacl box. Once Wipe has erased the raw
// private key and the shared keys, and set wiped, Open and Seal are the nkeys key's own too, which
// refuse a wiped key.
type curveKey struct {
	nkeys.KeyPair
	private [curveKeyBytes]byte
	// ecdhPrivate is private as crypto/ecdh reads it, with which sharedWith refuses a server key of
	// low order as nkeys does.
	ecdhPrivate *ecdh.PrivateKey
	wiped       bool

	mu     sync.Mutex
	shared map[string]*[curveKeyBytes]byte
}

// curveKeyBytes is the length of a raw curve25519 key.
const curveKeyBytes = 32

// curveNonceBytes is the length of a nacl box's nonce.
const curveNonceBytes = 24

// curveKeyLineBreaks drops the line breaks nkeys' own Seal and Open drop from a curve public key
// before they read it (decodePubCurveKey, nkeys v0.5.1 xkeys.go:308-319).
var curveKeyLineBreaks = strings.NewReplacer("\r", "", "\n", "")

// curveSharedBound is how many servers' shared keys a curveKey keeps: each nats-server makes a
// curve key of its own at each start, and the hub runs three (clusteredHubServers in
// packages/envoy/infra/gcp), so the bound holds the keys of several restarts of each. Past it the
// keys kept are dropped together and computed again as their servers' requests come, so requests
// that name many server keys cannot grow what the service holds.
const curveSharedBound = 16

// newCurveKey is key, a curve key pair, with its raw private key read once. Its seed is 32 bytes:
// nkeys.FromCurveSeed, which nkeys.FromSeed makes every curve key pair of a seed with, refuses any
// other (nkeys v0.5.1 xkeys.go:216-241), and CreateCurveKeys makes one of 32.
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

// sharedWith is the shared key of this key and server, a curve public key as nkeys encodes it, or
// the error decodeCurvePublic answers when server is no such key, or crypto/ecdh's when it is a key
// of low order, whose shared key is all zeros and so known to anyone: nkeys refuses it there too
// (x25519SharedBoxKey, nkeys v0.5.1 xkeys.go:344-363). A key not yet kept is decoded and its shared
// key computed under k's lock, so the first requests that name a server key at once compute its
// shared key once.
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

// decodeCurvePublic is the raw key of public, a curve public key as nkeys encodes it, read as
// nkeys' own Seal and Open read one (decodePubCurveKey, nkeys v0.5.1 xkeys.go:308-319): its line
// breaks dropped, then nkeys' own decoding of a key with the curve prefix byte, which must be an
// X25519 key of curveKeyBytes. It refuses what nkeys refuses; Seal and Open answer
// ErrInvalidRecipient and ErrInvalidSender for any key it refuses, as nkeys' do.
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

// Seal seals input to recipient, a curve public key, as nkeys' Seal does, with a nonce from
// crypto/rand.
func (k *curveKey) Seal(input []byte, recipient string) ([]byte, error) {
	return k.SealWithRand(input, recipient, rand.Reader)
}

// SealWithRand is Seal with the nonce read from random, or from crypto/rand when random is nil, as
// nkeys' own SealWithRand does (sealV1, nkeys v0.5.1 xkeys.go:401-403).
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

// Open opens input, sealed by sender, a curve public key, as nkeys' Open does, with its checks in
// nkeys' order (openV1, nkeys v0.5.1 xkeys.go:479-509): a box too short for the version, then the
// version, then a box too short for the nonce and the nacl box's overhead, then the sender.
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

// Wipe wipes the nkeys key as nkeys' own Wipe does, which clears its seed and marks it wiped
// (nkeys v0.5.1 xkeys.go:569-577), after which nkeys' PublicKey, Seed, Seal and Open answer
// ErrInvalidCurveKey, and erases the raw private key and the shared keys computed from it, so that
// Open and Seal answer as nkeys' wiped key does. Like nkeys' own Wipe, it is not safe beside the
// key's other methods.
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
