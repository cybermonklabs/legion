package signedrecord

import (
	"bytes"
	"cmp"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

var (
	ErrNoSignature  = errors.New("signedrecord: no signature")
	ErrBadSignature = errors.New("signedrecord: the signature does not verify")
	ErrReplay       = errors.New("signedrecord: a gen below the one already accepted")
	ErrFork         = errors.New("signedrecord: a record at the gen already accepted that is not the one accepted")
	ErrBackdated    = errors.New("signedrecord: a gen above the one accepted, signed before it by more than the clock-skew allowance")
	ErrSkewed       = errors.New("signedrecord: signed further from the reader's clock than the clock-skew allowance")
	ErrBadField     = errors.New("signedrecord: a field that cannot be signed")
)

func KeyID(key ed25519.PublicKey) string {
	digest := sha256.Sum256(key)
	return base64.RawURLEncoding.EncodeToString(digest[:keyIDBytes])
}

const keyIDBytes = 8

type UnlistedKeyError struct {
	KeyID string
}

func (e *UnlistedKeyError) Error() string {
	return fmt.Sprintf("%v: signed by key id %s, which no listed key has", ErrBadSignature, e.KeyID)
}

func (e *UnlistedKeyError) Unwrap() error { return ErrBadSignature }

const (
	holdRowTag          = "nats-hold-v1"
	holdRowPausedTag    = "nats-hold-v2"
	recordTag           = "nats-hold-record-v1"
	recordDeleteTag     = "nats-hold-record-delete-v1"
	cutoverTag          = "nats-cutover-v1"
	retirementWindowTag = "nats-retirement-window-v1"
	recordsManifestTag  = "envoy-kv-records-manifest-v1"
)

// PausedConsumer is one consumer of one stream that a hold resumes: while the hold is held, the
// operator may send that consumer's PAUSE and no other's.
type PausedConsumer struct {
	// The stream's name.
	Stream string `json:"stream"`
	// The consumer's name on that stream.
	Consumer string `json:"consumer"`
}

// HoldRow is the signed lines of the hold row. A row that lists no paused consumer has the five
// lines of nats-hold-v1, so a row signed before the list existed verifies unchanged. A row that
// lists any has them under nats-hold-v2, followed by each consumer's stream and name in order, so
// a build that knows no list reads it as unknown rather than as a row with none.
func HoldRow(gen uint64, phase, holdID string, signedAt time.Time, paused ...PausedConsumer) []string {
	lines := []string{holdRowTag, strconv.FormatUint(gen, 10), phase, holdID, signedAt.UTC().Format(time.RFC3339Nano)}
	if len(paused) == 0 {
		return lines
	}
	lines[0] = holdRowPausedTag
	for _, consumer := range sortedPaused(paused) {
		lines = append(lines, consumer.Stream, consumer.Consumer)
	}
	return lines
}

// SamePausedConsumers reports whether a and b list the same consumers, in any order.
func SamePausedConsumers(a, b []PausedConsumer) bool {
	return slices.Equal(sortedPaused(a), sortedPaused(b))
}

func sortedPaused(paused []PausedConsumer) []PausedConsumer {
	return slices.SortedFunc(slices.Values(paused), func(a, b PausedConsumer) int {
		return cmp.Or(cmp.Compare(a.Stream, b.Stream), cmp.Compare(a.Consumer, b.Consumer))
	})
}

func Record(holdID, kind, key string, gen uint64, value []byte) []string {
	digest := ""
	if canonical, err := Canonical(value); err == nil {
		sum := sha256.Sum256(canonical)
		digest = hex.EncodeToString(sum[:])
	}
	return []string{recordTag, holdID, kind, key, strconv.FormatUint(gen, 10), digest}
}

func RecordDelete(holdID, kind, key string, gen uint64) []string {
	return []string{recordDeleteTag, holdID, kind, key, strconv.FormatUint(gen, 10)}
}

func Cutover(family, state, holdID string, holdGen uint64) []string {
	return []string{cutoverTag, family, state, holdID, strconv.FormatUint(holdGen, 10)}
}

// RetirementWindow is the signed lines of the retirement window's row. The times the window opened,
// lapses and closed are not among them: the broker's database sets each after the operator signs.
func RetirementWindow(gen uint64, state string, signedAt time.Time) []string {
	return []string{retirementWindowTag, strconv.FormatUint(gen, 10), state, signedAt.UTC().Format(time.RFC3339Nano)}
}

func RecordsManifest(manifest []byte) []string {
	sum := sha256.Sum256(manifest)
	return []string{recordsManifestTag, hex.EncodeToString(sum[:])}
}

func Canonical(value []byte) ([]byte, error) {
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return nil, fmt.Errorf("%w: the value is not JSON: a syntax error at byte %d", ErrBadField, syntax.Offset)
		}
		return nil, fmt.Errorf("%w: the value is not JSON", ErrBadField)
	}
	if decoder.More() {
		return nil, fmt.Errorf("%w: the value holds more than one JSON value", ErrBadField)
	}
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(decoded); err != nil {
		return nil, fmt.Errorf("%w: the value does not encode again", ErrBadField)
	}
	return bytes.TrimSuffix(out.Bytes(), []byte("\n")), nil
}

func message(lines []string) ([]byte, error) {
	for index, line := range lines {
		if strings.ContainsAny(line, "\n\r") {
			return nil, fmt.Errorf("%w: field %d holds a line break", ErrBadField, index)
		}
	}
	if len(lines) > 0 && lines[0] == recordTag && (len(lines) != 6 || !sha256Hex(lines[5])) {
		return nil, fmt.Errorf("%w: the record's value is not JSON, or its digest is no SHA-256 digest in hex", ErrBadField)
	}
	return []byte(strings.Join(lines, "\n")), nil
}

func sha256Hex(s string) bool {
	if len(s) != hex.EncodedLen(sha256.Size) {
		return false
	}
	for _, r := range s {
		if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f') {
			return false
		}
	}
	return true
}

func Sign(key ed25519.PrivateKey, lines []string) (string, error) {
	if len(key) != ed25519.PrivateKeySize {
		return "", errors.New("signedrecord: no signing key")
	}
	msg, err := message(lines)
	if err != nil {
		return "", err
	}
	return KeyID(key.Public().(ed25519.PublicKey)) + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, msg)), nil
}

func Verify(keys []ed25519.PublicKey, sig string, lines []string) error {
	if sig == "" {
		return ErrNoSignature
	}
	msg, err := message(lines)
	if err != nil {
		return err
	}
	kid, encoded, named := strings.Cut(sig, ".")
	if !named {
		encoded = sig
	}
	raw, ok := decodeExact(encoded, ed25519.SignatureSize)
	if named {
		_, idOK := decodeExact(kid, keyIDBytes)
		ok = ok && idOK
	}
	if !ok {
		return fmt.Errorf("%w: the signature does not decode", ErrBadSignature)
	}
	listed := false
	for _, key := range keys {
		if len(key) != ed25519.PublicKeySize || (named && KeyID(key) != kid) {
			continue
		}
		listed = true
		if ed25519.Verify(key, msg, raw) {
			return nil
		}
	}
	switch {
	case !named:
		return fmt.Errorf("%w: signed with no key id, and no listed key verifies it", ErrBadSignature)
	case !listed:
		return &UnlistedKeyError{KeyID: kid}
	}
	return fmt.Errorf("%w: key %s did not sign these lines", ErrBadSignature, kid)
}

func decodeExact(s string, n int) ([]byte, bool) {
	if len(s) != base64.RawURLEncoding.EncodedLen(n) {
		return nil, false
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return decoded, err == nil && len(decoded) == n
}

func ParsePublicKeys(setting, raw string) ([]ed25519.PublicKey, error) {
	var keys []ed25519.PublicKey
	entries := strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	for index, entry := range entries {
		key, err := base64.RawURLEncoding.Strict().DecodeString(entry)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%s entry %d is not the unpadded base64url of a %d-byte Ed25519 public key", setting, index+1, ed25519.PublicKeySize)
		}
		for earlier, listed := range keys {
			if listed.Equal(ed25519.PublicKey(key)) {
				return nil, fmt.Errorf("%s entries %d and %d are one key, id %s: list each key once", setting, earlier+1, index+1, KeyID(listed))
			}
		}
		keys = append(keys, ed25519.PublicKey(key))
	}
	return keys, nil
}

type Floor struct {
	mu       sync.Mutex
	gen      uint64
	digest   [sha256.Size]byte
	signedAt time.Time
	timeGen  uint64
	accepted bool
}

const SignedAtSkew = 5 * time.Minute

func WithinSkewOf(signedAt, now time.Time) error {
	if signedAt.Before(now.Add(-SignedAtSkew)) || signedAt.After(now.Add(SignedAtSkew)) {
		return fmt.Errorf("%w: signed at %s, and the reader's clock reads %s", ErrSkewed,
			signedAt.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
	}
	return nil
}

func NotBackdated(gen uint64, signedAt time.Time, latestGen uint64, latestAt, now time.Time) error {
	if latestAt.After(now.Add(SignedAtSkew)) {
		if signedAt.Before(now.Add(-SignedAtSkew)) {
			return fmt.Errorf("%w: gen %d signed at %s, and the reader's clock reads %s, which it is judged against since the latest signing time is further ahead of that clock than the allowance",
				ErrBackdated, gen, signedAt.UTC().Format(time.RFC3339), now.UTC().Format(time.RFC3339))
		}
		return nil
	}
	if signedAt.Before(latestAt.Add(-SignedAtSkew)) {
		return fmt.Errorf("%w: gen %d signed at %s, before gen %d signed at %s", ErrBackdated, gen,
			signedAt.UTC().Format(time.RFC3339), latestGen, latestAt.UTC().Format(time.RFC3339))
	}
	return nil
}

func (f *Floor) Admits(gen uint64, signedAt time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.backdated(gen, signedAt)
}

func (f *Floor) backdated(gen uint64, signedAt time.Time) error {
	if !f.accepted || gen <= f.gen {
		return nil
	}
	return NotBackdated(gen, signedAt, f.timeGen, f.signedAt, time.Now())
}

func (f *Floor) Accept(gen uint64, signedAt time.Time, lines []string) error {
	digest := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.backdated(gen, signedAt); err != nil {
		return err
	}
	switch {
	case !f.accepted || gen > f.gen:
		if !f.accepted || signedAt.After(f.signedAt) {
			f.signedAt, f.timeGen = signedAt, gen
		}
		f.gen, f.digest, f.accepted = gen, digest, true
		return nil
	case gen < f.gen:
		return fmt.Errorf("%w: gen %d, after gen %d", ErrReplay, gen, f.gen)
	case digest != f.digest:
		return fmt.Errorf("%w: gen %d", ErrFork, gen)
	}
	return nil
}

func (f *Floor) Reached(gen uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.accepted && gen <= f.gen
}
