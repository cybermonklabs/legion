package accesswire

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/go-jose/go-jose/v4"
)

const (
	recordType jose.ContentType = "dispatch-access-record+jwt"
	answerType jose.ContentType = "dispatch-access-answer+jwt"

	maxNumber = 1<<53 - 1
)

// ErrSignature says that no configured key has signed what stands there, or that it is no such
// document.
var ErrSignature = errors.New("access list: not signed by a configured key")

var errNoKey = errors.New("access list: there is no key")

// Record is the number and the hash of one list as Dispatch has signed them. Its text is a compact
// ES256 JWS, and Number and Hash are read from that text, so neither can differ from what is
// signed. A follower stores the text beside the list's bytes and sends it with its next question.
// The zero Record, whose text is empty, says that no list is held. Two records of one list can
// have different texts, since each signature differs, so compare Number and Hash.
type Record struct {
	number int64
	hash   string
	signed string
}

type recordClaims struct {
	Number int64  `json:"number"`
	Hash   string `json:"hash"`
}

// ParseRecord reads a record's text, and does not verify its signature: Keys.VerifyRecord does. A
// follower's own stored record needs no signature that still verifies, since Dispatch's key can
// have changed after it was stored.
func ParseRecord(signed string) (Record, error) {
	if signed == "" {
		return Record{}, nil
	}
	parsed, err := parse(signed, recordType)
	if err != nil {
		return Record{}, err
	}
	var claims recordClaims
	if err := json.Unmarshal(parsed.UnsafePayloadWithoutVerification(), &claims); err != nil {
		return Record{}, fmt.Errorf("access list: read a record: %w", err)
	}
	if err := checkNumber(claims.Number); err != nil {
		return Record{}, err
	}
	if !strings.HasPrefix(claims.Hash, hashPrefix) {
		return Record{}, errors.New("access list: a record has a hash of another kind")
	}
	return Record{number: claims.Number, hash: claims.Hash, signed: signed}, nil
}

// Number is the list's number, 0 where no list is held. It rises with each change and can jump.
func (r Record) Number() int64 { return r.number }

// Hash is the hash of the list's bytes (Hash), empty where no list is held.
func (r Record) Hash() string { return r.hash }

// String is the signed text, which ParseRecord reads.
func (r Record) String() string { return r.signed }

// MarshalText writes the signed text.
func (r Record) MarshalText() ([]byte, error) { return []byte(r.signed), nil }

// UnmarshalText reads the signed text as ParseRecord does, without verifying it.
func (r *Record) UnmarshalText(text []byte) error {
	record, err := ParseRecord(string(text))
	if err != nil {
		return err
	}
	*r = record
	return nil
}

func checkNumber(number int64) error {
	if number < 1 || number > maxNumber {
		return fmt.Errorf("access list: the number %d is not from 1 to %d", number, int64(maxNumber))
	}
	return nil
}

// Signer signs records and answers with Dispatch's own key.
type Signer struct {
	key jose.JSONWebKey
}

// NewSigner takes Dispatch's key, which has to be on P-256.
func NewSigner(key *ecdsa.PrivateKey) (Signer, error) {
	if key == nil {
		return Signer{}, errNoKey
	}
	if !(&jose.JSONWebKey{Key: key}).Valid() {
		return Signer{}, errors.New("access list: the private key is incomplete")
	}
	id, err := keyID(&key.PublicKey)
	if err != nil {
		return Signer{}, err
	}
	return Signer{key: jose.JSONWebKey{Key: key, KeyID: id}}, nil
}

// Record signs a number for the list whose bytes are body. The number is from 1 to 2^53-1, so that
// a reader that holds JSON numbers as floating point keeps it whole.
func (s Signer) Record(number int64, body []byte) (Record, error) {
	if err := checkNumber(number); err != nil {
		return Record{}, err
	}
	claims := recordClaims{Number: number, Hash: Hash(body)}
	signed, err := s.sign(recordType, claims)
	if err != nil {
		return Record{}, err
	}
	return Record{number: claims.Number, hash: claims.Hash, signed: signed}, nil
}

func (s Signer) sign(typ jose.ContentType, claims any) (string, error) {
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: s.key}, (&jose.SignerOptions{}).WithType(typ))
	if err != nil {
		return "", fmt.Errorf("access list: sign: %w", err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", fmt.Errorf("access list: sign: %w", err)
	}
	signed, err := signer.Sign(payload)
	if err != nil {
		return "", fmt.Errorf("access list: sign: %w", err)
	}
	return signed.CompactSerialize()
}

// Keys are Dispatch's public keys as a reader has them configured: one, or during a change of key
// the old one and the new one. A signature counts only under one of these, never under a key that
// comes with it.
type Keys struct {
	set jose.JSONWebKeySet
}

// NewKeys takes the configured public keys, each on P-256. Without any, nothing verifies.
func NewKeys(public ...*ecdsa.PublicKey) (Keys, error) {
	var keys Keys
	for _, key := range public {
		id, err := keyID(key)
		if err != nil {
			return Keys{}, err
		}
		keys.set.Keys = append(keys.set.Keys, jose.JSONWebKey{Key: key, KeyID: id})
	}
	return keys, nil
}

// VerifyRecord answers ErrSignature where no configured key has signed record, as for the zero
// Record.
func (k Keys) VerifyRecord(record Record) error {
	_, err := k.verify(record.signed, recordType)
	return err
}

func (k Keys) verify(compact string, typ jose.ContentType) ([]byte, error) {
	signed, err := parse(compact, typ)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSignature, err)
	}
	payload, err := signed.Verify(k.set)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSignature, err)
	}
	return payload, nil
}

func parse(compact string, typ jose.ContentType) (*jose.JSONWebSignature, error) {
	signed, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return nil, fmt.Errorf("access list: read a signed text: %w", err)
	}
	if got, _ := signed.Signatures[0].Protected.ExtraHeaders[jose.HeaderType].(string); got != string(typ) {
		return nil, fmt.Errorf("access list: a signed text is no %s", typ)
	}
	return signed, nil
}

func keyID(key *ecdsa.PublicKey) (string, error) {
	if key == nil {
		return "", errNoKey
	}
	if !(&jose.JSONWebKey{Key: key}).Valid() {
		return "", errors.New("access list: the public key is incomplete")
	}
	if key.Curve != elliptic.P256() {
		return "", errors.New("access list: the key is not on P-256")
	}
	sum, err := (&jose.JSONWebKey{Key: key}).Thumbprint(crypto.SHA256)
	if err != nil {
		return "", fmt.Errorf("access list: name the key: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}
