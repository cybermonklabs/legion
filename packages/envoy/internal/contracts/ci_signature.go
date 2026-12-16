package contracts

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// The headers that carry a CI-lane message's signature. The webhook listener's publish writes
// them (bus.Client.PublishCI) and every reader of the lane checks them (VerifyCIMessage).
const (
	// CISignatureHeader is the Ed25519 signature over the message's signing input, base64url
	// with no padding.
	CISignatureHeader = "Envoy-CI-Signature"
	// CIKeyIDHeader names the signing key: its public key, base64url with no padding.
	CIKeyIDHeader = "Envoy-CI-Key-Id"
	// CISignedAtHeader is when the listener signed the message, in Unix milliseconds.
	CISignedAtHeader = "Envoy-CI-Signed-At"
	// CIDeliveryHeader is GitHub's delivery GUID: the X-GitHub-Delivery the listener received with
	// a body whose GitHub signature verified. GitHub's signature covers the body, not this header,
	// so the listener's signature vouches for that pairing and nothing more.
	CIDeliveryHeader = "Envoy-CI-Delivery"
	// CIEventHeader is GitHub's event name, which is the last token of the message's subject.
	CIEventHeader = "Envoy-CI-Event"
)

// ciSignatureVersion opens the signing input, so no signature over any other text of the key's
// can pass as a CI-lane signature.
const ciSignatureVersion = "envoy-ci-signature-v1"

// CIMessageRefused opens the text of every refusal VerifyCIMessage returns, and is the message of
// the ERROR line a reader logs for it (LogCIRefusal), which the deployment's alert matches.
const CIMessageRefused = "ci lane message refused"

// ErrCIMessageRefused is wrapped by every refusal of VerifyCIMessage.
var ErrCIMessageRefused = errors.New(CIMessageRefused)

// ciSubjectTokens is the token count of a CI-lane subject, notifications.ci.<owner>.<repo>.<event>.
const ciSubjectTokens = 5

// CISigner signs the webhook listener's CI-lane messages. The NATS user that publishes on the lane
// is not proof of the publisher: any client of the hub's account can have the server store a reply
// it chose on a CI subject. So each reader trusts a message only through its signature, and holds
// only the public key.
type CISigner struct {
	key   ed25519.PrivateKey
	keyID string
	// idKey keys MessageID: an HMAC key derived from the seed under ciMessageIDLabel.
	idKey []byte
	// heldKey keys HeldMessageID: an HMAC key derived from the seed under ciHeldMessageIDLabel.
	heldKey []byte
}

// ciMessageIDLabel and ciHeldMessageIDLabel derive CISigner.idKey and CISigner.heldKey from the
// seed. The two keys differ, so no input of MessageID gives an id of HeldMessageID's.
const (
	ciMessageIDLabel     = "envoy-ci-message-id-v1"
	ciHeldMessageIDLabel = "envoy-ci-held-message-id-v1"
)

// NewCISigner signs with key.
func NewCISigner(key ed25519.PrivateKey) *CISigner {
	derive := func(label string) []byte {
		mac := hmac.New(sha256.New, key.Seed())
		mac.Write([]byte(label))
		return mac.Sum(nil)
	}
	return &CISigner{
		key: key, keyID: base64.RawURLEncoding.EncodeToString(key.Public().(ed25519.PublicKey)),
		idKey: derive(ciMessageIDLabel), heldKey: derive(ciHeldMessageIDLabel),
	}
}

// MessageID is the Nats-Msg-Id the listener stores a CI-lane message for GitHub's delivery on
// subject under: an HMAC of the subject and the delivery under a key derived from the signing key.
// The stream's duplicate check keeps one copy of each delivery under it, as it would under the
// envelope's dedupe key, but another client of the hub cannot compute it before a copy exists. Once
// one exists its headers show the id, so the publisher still reads the record a duplicate names
// before it takes the duplicate as its copy (bus.Client.PublishCI).
func (s *CISigner) MessageID(subject, delivery string) string {
	mac := hmac.New(sha256.New, s.idKey)
	mac.Write([]byte(subject + "\n" + delivery))
	return "ci." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// HeldMessageID is the Nats-Msg-Id the listener stores a CI-lane message for GitHub's delivery on
// subject under when the stream already held another record, at sequence held, under the
// delivery's MessageID (bus.Client.PublishCI): an HMAC of the subject, the delivery and held under
// a key of its own. No delivery id, which a webhook header chooses, can give it, since MessageID's
// key is another, and another client cannot compute it before the copy exists.
func (s *CISigner) HeldMessageID(subject, delivery string, held uint64) string {
	mac := hmac.New(sha256.New, s.heldKey)
	mac.Write([]byte(subject + "\n" + delivery + "\n" + strconv.FormatUint(held, 10)))
	return "ci." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Verify is VerifyCIMessage under the signer's own public key alone: whether a message stored on
// subject is one this key signed.
func (s *CISigner) Verify(subject string, header map[string][]string, data []byte) (CIVerified, error) {
	return VerifyCIMessage(CIVerifyKeys{keys: map[string]ed25519.PublicKey{s.keyID: s.key.Public().(ed25519.PublicKey)}}, subject, header, data)
}

// ParseCISigningKey reads the listener's signing key from text, the 32-byte Ed25519 seed as
// base64url with no padding (the listener's ENVOY_CI_SIGNING_KEY). Surrounding white space is
// ignored, since a secret store often keeps a final newline.
func ParseCISigningKey(text string) (*CISigner, error) {
	seed, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(text))
	if err != nil {
		return nil, fmt.Errorf("the CI signing key is not base64url with no padding: %w", err)
	}
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("the CI signing key holds %d bytes, want an Ed25519 seed of %d", len(seed), ed25519.SeedSize)
	}
	return NewCISigner(ed25519.NewKeyFromSeed(seed)), nil
}

// KeyID is the signer's key id, its public key as base64url with no padding: the value a reader
// lists in its verify keys (ParseCIVerifyKeys).
func (s *CISigner) KeyID() string {
	return s.keyID
}

// Sign returns the signature headers of a message stored on subject, a CI-lane subject, for
// GitHub's delivery, whose data is the message's whole payload, signed at signedAt.
func (s *CISigner) Sign(subject, delivery string, data []byte, signedAt time.Time) (map[string]string, error) {
	event, err := ciSubjectEvent(subject)
	if err != nil {
		return nil, err
	}
	if !ciHeaderValue(delivery) {
		return nil, fmt.Errorf("the delivery %q is empty or holds a control character", delivery)
	}
	at := signedAt.UnixMilli()
	return map[string]string{
		CISignatureHeader: base64.RawURLEncoding.EncodeToString(ed25519.Sign(s.key, ciSigningInput(s.keyID, subject, event, delivery, at, data))),
		CIKeyIDHeader:     s.keyID,
		CISignedAtHeader:  strconv.FormatInt(at, 10),
		CIDeliveryHeader:  delivery,
		CIEventHeader:     event,
	}, nil
}

// CIVerifyKeys are the public keys a reader trusts for the CI lane, by key id.
type CIVerifyKeys struct {
	keys map[string]ed25519.PublicKey
}

// ParseCIVerifyKeys reads a reader's trusted keys from text, a comma-separated list of key ids
// (CISigner.KeyID), the readers' ENVOY_CI_VERIFY_KEYS. A rotation lists the old key and the new one
// until no stored message carries the old one. An empty list is refused: a reader with no key
// would refuse every message.
func ParseCIVerifyKeys(text string) (CIVerifyKeys, error) {
	keys := CIVerifyKeys{keys: map[string]ed25519.PublicKey{}}
	for _, id := range strings.Split(text, ",") {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		key, err := base64.RawURLEncoding.DecodeString(id)
		if err != nil || len(key) != ed25519.PublicKeySize {
			return CIVerifyKeys{}, fmt.Errorf("the CI verify key %q is not an Ed25519 public key as base64url with no padding", id)
		}
		keys.keys[id] = key
	}
	if len(keys.keys) == 0 {
		return CIVerifyKeys{}, errors.New("no CI verify key is listed")
	}
	return keys, nil
}

// CIVerified is what a valid signature vouches for, beside the message's subject and data.
type CIVerified struct {
	KeyID    string
	Event    string
	Delivery string
	SignedAt time.Time
}

// VerifyCIMessage checks a message read from the CI lane, stored on subject with header and data,
// against keys, and returns what its signature vouches for. A reader applies no CI-lane message
// this refuses: one with no signature or a malformed one, a key id keys does not hold, a
// signature that does not match, a subject that is not a CI-lane subject or not the one the
// listener signed, or data changed by one byte. Each refusal wraps ErrCIMessageRefused and names
// why. A signed message stored again, under the subject it was signed for, passes as the same
// delivery: readers keep one outcome per delivery GUID.
func VerifyCIMessage(keys CIVerifyKeys, subject string, header map[string][]string, data []byte) (CIVerified, error) {
	refuse := func(format string, args ...any) (CIVerified, error) {
		return CIVerified{}, fmt.Errorf("%w on %s: %s", ErrCIMessageRefused, subject, fmt.Sprintf(format, args...))
	}
	for _, name := range []string{CISignatureHeader, CIKeyIDHeader, CISignedAtHeader, CIDeliveryHeader, CIEventHeader} {
		got := header[name]
		if len(got) != 1 || !ciHeaderValue(got[0]) {
			return refuse("header %s is missing, repeated or malformed", name)
		}
	}
	event, err := ciSubjectEvent(subject)
	if err != nil {
		return refuse("%v", err)
	}
	if signedEvent := header[CIEventHeader][0]; signedEvent != event {
		return refuse("the event %q is not the subject's %q", signedEvent, event)
	}
	keyID := header[CIKeyIDHeader][0]
	key, ok := keys.keys[keyID]
	if !ok {
		return refuse("the key id %q is not a trusted key", keyID)
	}
	signedAt := header[CISignedAtHeader][0]
	at, err := strconv.ParseInt(signedAt, 10, 64)
	if err != nil {
		return refuse("the signing time %q is not Unix milliseconds", signedAt)
	}
	signature, err := base64.RawURLEncoding.DecodeString(header[CISignatureHeader][0])
	if err != nil || len(signature) != ed25519.SignatureSize {
		return refuse("the signature is not an Ed25519 signature as base64url with no padding")
	}
	delivery := header[CIDeliveryHeader][0]
	if !ed25519.Verify(key, ciSigningInput(keyID, subject, event, delivery, at, data), signature) {
		return refuse("the signature does not match the subject, the headers and the data")
	}
	return CIVerified{KeyID: keyID, Event: event, Delivery: delivery, SignedAt: time.UnixMilli(at).UTC()}, nil
}

// LogCIRefusal logs a message VerifyCIMessage refused, at ERROR, with CIMessageRefused as the
// line's message, so one alert matches every reader's refusals.
func LogCIRefusal(logger *slog.Logger, subject string, sequence uint64, err error) {
	logger.Error(CIMessageRefused, slog.String("subject", subject), slog.Uint64("stream_sequence", sequence), slog.String("error", err.Error()))
}

// ciSigningInput is the text a CI-lane signature covers: one line for each field, each ending in
// "\n", after ciSignatureVersion. No field holds a line break (ciHeaderValue, ciSubjectEvent), so
// no two inputs of different fields are the same text.
func ciSigningInput(keyID, subject, event, delivery string, signedAt int64, data []byte) []byte {
	digest := sha256.Sum256(data)
	return []byte(ciSignatureVersion + "\n" +
		"key-id " + keyID + "\n" +
		"subject " + subject + "\n" +
		"event " + event + "\n" +
		"delivery " + delivery + "\n" +
		"signed-at " + strconv.FormatInt(signedAt, 10) + "\n" +
		"body-sha256 " + hex.EncodeToString(digest[:]) + "\n")
}

// ciSubjectEvent is the event name of subject, a CI-lane subject of exactly
// notifications.ci.<owner>.<repo>.<event>: its last token.
func ciSubjectEvent(subject string) (string, error) {
	tokens := strings.Split(subject, ".")
	if !strings.HasPrefix(subject, CITopicPrefix) || len(tokens) != ciSubjectTokens || !ciHeaderValue(subject) || strings.ContainsAny(subject, " *>") {
		return "", fmt.Errorf("the subject %q is not a CI-lane subject, %s<owner>.<repo>.<event>", subject, CITopicPrefix)
	}
	for _, token := range tokens {
		if token == "" {
			return "", fmt.Errorf("the subject %q has an empty token", subject)
		}
	}
	return tokens[ciSubjectTokens-1], nil
}

// ciHeaderValue is whether value can be a signed header's value: not empty, and no control
// character, so it holds no line break.
func ciHeaderValue(value string) bool {
	return value != "" && !strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
}
