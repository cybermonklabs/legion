package bussig

import (
	"crypto/ed25519"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// RefusedLine is the message of the line a reader logs for a message it refused (LogRefusal),
// which the deployment's alert matches.
const RefusedLine = "bus message refused"

// ErrRefused is wrapped by every refusal Verify returns.
var ErrRefused = errors.New("bus signature refused")

// RefusalCode says why Verify refused a message.
type RefusalCode string

const (
	MissingHeader    RefusalCode = "missing_header"    // a signature header, or a field the reader requires, is absent
	RepeatedHeader   RefusalCode = "repeated_header"   // a header the signature reads holds more than one value
	MalformedHeader  RefusalCode = "malformed_header"  // a header the signature reads is not in its form
	UnknownKey       RefusalCode = "unknown_key"       // the key id is no key the reader trusts
	BadSignature     RefusalCode = "bad_signature"     // the signature does not match the purpose, subject, headers and payload
	MalformedSubject RefusalCode = "malformed_subject" // the subject is empty or holds a space or control character
)

// Refusal is the error of a message Verify refused.
type Refusal struct {
	Code   RefusalCode
	Detail string
}

func (r Refusal) Error() string { return string(r.Code) + ": " + r.Detail }

func (r Refusal) Unwrap() error { return ErrRefused }

func refuse(code RefusalCode, format string, args ...any) error {
	return Refusal{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Keys are the public keys a reader trusts for one lane, by key id.
type Keys struct {
	byID map[string]ed25519.PublicKey
}

// ParseKeys reads a comma-separated list of key ids (Signer.KeyID). White space around each is
// ignored, and an empty list holds no key. A rotation lists the old key and the new one until no
// stored message carries the old one.
func ParseKeys(list string) (Keys, error) {
	keys := Keys{byID: map[string]ed25519.PublicKey{}}
	for id := range strings.SplitSeq(list, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		key, err := parseKeyID(id)
		if err != nil {
			return Keys{}, err
		}
		keys.byID[id] = key
	}
	return keys, nil
}

func parseKeyID(id string) (ed25519.PublicKey, error) {
	key, err := strict.DecodeString(id)
	if err != nil || len(key) != ed25519.PublicKeySize || strict.EncodeToString(key) != id {
		return nil, fmt.Errorf("the key id %q is not an Ed25519 public key as base64url with no padding", id)
	}
	return key, nil
}

// Len is how many keys k holds.
func (k Keys) Len() int { return len(k.byID) }

// IDs are k's key ids, sorted.
func (k Keys) IDs() []string {
	ids := make([]string, 0, len(k.byID))
	for id := range k.byID {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// Verified is what a valid signature vouches for beside the subject and the payload.
type Verified struct {
	KeyID    string
	SignedAt time.Time
	MsgID    string
	// Fields are the signed fields' values by header name: a reader takes a field's value from
	// here, never from a header the signature may not cover.
	Fields map[string]string
}

// Verify checks a message stored on subject with header h and payload data against keys, as a
// signature for purpose p, and returns what the signature vouches for. required names the fields
// the reader acts on; a signature that does not cover each is refused. Each refusal is a Refusal
// wrapping ErrRefused.
func Verify(k Keys, p Purpose, subject string, h nats.Header, data []byte, required ...string) (Verified, error) {
	if !subjectValue(subject) {
		return Verified{}, refuse(MalformedSubject, "the subject %q is empty or holds a space or control character", subject)
	}
	signature, err := requiredHeader(h, HeaderSignature)
	if err != nil {
		return Verified{}, err
	}
	keyID, err := requiredHeader(h, HeaderKeyID)
	if err != nil {
		return Verified{}, err
	}
	signedAtText, err := requiredHeader(h, HeaderSignedAt)
	if err != nil {
		return Verified{}, err
	}
	listed, err := optionalHeader(h, HeaderSignedFields)
	if err != nil {
		return Verified{}, err
	}
	var names []string
	if listed != "" {
		names = strings.Split(listed, ",")
		if err := checkFieldNames(names); err != nil {
			return Verified{}, refuse(MalformedHeader, "%s: %v", HeaderSignedFields, err)
		}
	}
	msgID, err := optionalHeader(h, nats.MsgIdHdr)
	if err != nil {
		return Verified{}, err
	}
	fields := make([]Field, len(names))
	values := make(map[string]string, len(names))
	for i, name := range names {
		if len(h[name]) == 0 {
			return Verified{}, refuse(MissingHeader, "the signed field %s is absent", name)
		}
		value, err := optionalHeader(h, name)
		if err != nil {
			return Verified{}, err
		}
		fields[i] = Field{Header: name, Value: value}
		values[name] = value
	}
	for _, name := range required {
		if _, signed := values[name]; !signed {
			return Verified{}, refuse(MissingHeader, "the signature does not cover the field %s", name)
		}
	}
	if _, err := parseKeyID(keyID); err != nil {
		return Verified{}, refuse(MalformedHeader, "%s: %v", HeaderKeyID, err)
	}
	signedAt, err := parseMillis(signedAtText)
	if err != nil {
		return Verified{}, refuse(MalformedHeader, "%s %q is not Unix milliseconds", HeaderSignedAt, signedAtText)
	}
	raw, err := strict.DecodeString(signature)
	if err != nil || len(raw) != ed25519.SignatureSize {
		return Verified{}, refuse(MalformedHeader, "%s is not an Ed25519 signature as base64url with no padding", HeaderSignature)
	}
	public, ok := k.byID[keyID]
	if !ok {
		return Verified{}, refuse(UnknownKey, "the key id %s is not a key this reader trusts", keyID)
	}
	if !ed25519.Verify(public, signingText(p, keyID, subject, msgID, fields, signedAt, data), raw) {
		return Verified{}, refuse(BadSignature, "the signature does not match %s, the subject, the headers and the payload", p)
	}
	return Verified{KeyID: keyID, SignedAt: time.UnixMilli(signedAt).UTC(), MsgID: msgID, Fields: values}, nil
}

// requiredHeader is the one value of header name in h, which must be there and not empty.
func requiredHeader(h nats.Header, name string) (string, error) {
	if len(h[name]) == 0 {
		return "", refuse(MissingHeader, "the header %s is absent", name)
	}
	value, err := optionalHeader(h, name)
	if err == nil && value == "" {
		err = refuse(MalformedHeader, "the header %s is empty", name)
	}
	return value, err
}

// optionalHeader is the one value of header name in h, or "" when h holds none.
func optionalHeader(h nats.Header, name string) (string, error) {
	values := h[name]
	switch {
	case len(values) == 0:
		return "", nil
	case len(values) > 1:
		return "", refuse(RepeatedHeader, "the header %s holds %d values", name, len(values))
	case !headerValue(values[0]):
		return "", refuse(MalformedHeader, "the header %s holds a control character or begins or ends with white space", name)
	}
	return values[0], nil
}

// parseMillis reads decimal Unix milliseconds in their one spelling: digits, no sign and no
// leading zero.
func parseMillis(text string) (int64, error) {
	if text == "" || text[0] == '0' && len(text) > 1 || strings.ContainsFunc(text, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, errors.New("not decimal digits")
	}
	return strconv.ParseInt(text, 10, 64)
}
