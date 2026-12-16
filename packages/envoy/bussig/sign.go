package bussig

import (
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
)

// Purpose opens a signature's signed text: one per lane, so a signature made for one lane is no
// signature on another.
type Purpose string

const (
	GitHubEnvelope Purpose = "github-envelope-v1" // the webhook listener's messages on notifications.github.>
	GitHubDelivery Purpose = "github-delivery-v1" // the webhook listener's raw deliveries on github.delivery.>
	GitHubChange   Purpose = "github-change-v1"   // the GitHub projector's changes on github.change.>
	DispatchEvent  Purpose = "dispatch-event-v1"  // Dispatch's messages on notifications.dispatch.>
)

const (
	HeaderSignature    = "Legion-Signature"
	HeaderKeyID        = "Legion-Key-Id"
	HeaderSignedAt     = "Legion-Signed-At"
	HeaderSignedFields = "Legion-Signed-Fields"
	// HeaderPrefix begins every signature header. A reader that hands a message on copies every
	// header under it, and Nats-Msg-Id, which the signature covers too, so the next reader can
	// verify it.
	HeaderPrefix = "Legion-"
)

const (
	// ListenerSigningKeyEnv holds the seed of the listener that receives GitHub's webhook.
	ListenerSigningKeyEnv = "GITHUB_INGEST_SIGNING_KEY"
	// DispatchSigningKeyEnv holds Dispatch's seed.
	DispatchSigningKeyEnv = "DISPATCH_EVENT_SIGNING_KEY"
	// TrustDirEnv names a reader's trust directory (LoadTrust).
	TrustDirEnv = "LEGION_BUS_TRUST_DIR"
)

// MaxStoreLag is how far a message's store time may lie from its signing time. A bus client
// signs each send attempt as it sends it, so a genuine copy is stored within its attempt's own
// bound, which is seconds; a signed message stored further from its signing is a replay.
const MaxStoreLag = 5 * time.Minute

// The labels that derive Signer.idKey and Signer.heldKey from the seed. The keys differ, so no
// input of MessageID gives an id of HeldCopyID's.
const (
	messageIDLabel  = "bus-message-id-v1"
	heldCopyIDLabel = "bus-held-copy-id-v1"
)

// strict is base64url with no padding that refuses a final character whose unused bits are set,
// so one key, seed or signature has one spelling.
var strict = base64.RawURLEncoding.Strict()

// Field is a header a signature covers beside the subject, the message id and the payload.
type Field struct{ Header, Value string }

// Signer signs one producer's messages. A reader holds only its public key.
type Signer struct {
	key     ed25519.PrivateKey
	keyID   string
	idKey   []byte
	heldKey []byte
}

// ParseSigner reads a signing key: the 32-byte Ed25519 seed as base64url with no padding.
// Surrounding white space is ignored, since a secret store often keeps a final newline.
func ParseSigner(seed string) (*Signer, error) {
	text := strings.TrimSpace(seed)
	raw, err := strict.DecodeString(text)
	if err != nil || strict.EncodeToString(raw) != text {
		return nil, fmt.Errorf("the signing key is not base64url with no padding: %v", err)
	}
	if len(raw) != ed25519.SeedSize {
		return nil, fmt.Errorf("the signing key holds %d bytes, want an Ed25519 seed of %d", len(raw), ed25519.SeedSize)
	}
	derive := func(label string) []byte {
		mac := hmac.New(sha256.New, raw)
		mac.Write([]byte(label))
		return mac.Sum(nil)
	}
	key := ed25519.NewKeyFromSeed(raw)
	return &Signer{
		key: key, keyID: strict.EncodeToString(key.Public().(ed25519.PublicKey)),
		idKey: derive(messageIDLabel), heldKey: derive(heldCopyIDLabel),
	}, nil
}

// KeyID is the signer's public key as base64url with no padding: what a reader lists in its keys.
func (s *Signer) KeyID() string { return s.keyID }

// Keys holds the signer's own key alone, to ask whether a stored message is one it signed.
func (s *Signer) Keys() Keys {
	return Keys{byID: map[string]ed25519.PublicKey{s.keyID: s.key.Public().(ed25519.PublicKey)}}
}

// Seal signs msg for purpose p at at, over its subject, its Nats-Msg-Id, its payload and fields,
// and sets each field and the signature headers on it, replacing those of an earlier seal: a
// client seals each send attempt.
func (s *Signer) Seal(p Purpose, msg *nats.Msg, fields []Field, at time.Time) error {
	if !purposeValue(p) {
		return fmt.Errorf("the purpose %q is not a purpose's name", p)
	}
	if !subjectValue(msg.Subject) {
		return fmt.Errorf("the subject %q is empty or holds a space or control character", msg.Subject)
	}
	msgID, err := optionalHeader(msg.Header, nats.MsgIdHdr)
	if err != nil {
		return err
	}
	names := make([]string, len(fields))
	for i, field := range fields {
		names[i] = field.Header
		if !headerValue(field.Value) {
			return fmt.Errorf("the value of field %s holds a control character or begins or ends with white space, which nats.go would not send as it is", field.Header)
		}
	}
	if err := checkFieldNames(names); err != nil {
		return err
	}
	ms := at.UnixMilli()
	if ms < 0 {
		return fmt.Errorf("the signing time %s is before 1970", at)
	}
	if msg.Header == nil {
		msg.Header = nats.Header{}
	}
	for _, name := range []string{HeaderSignature, HeaderKeyID, HeaderSignedAt, HeaderSignedFields} {
		msg.Header.Del(name)
	}
	for _, field := range fields {
		msg.Header.Set(field.Header, field.Value)
	}
	if len(fields) > 0 {
		msg.Header.Set(HeaderSignedFields, strings.Join(names, ","))
	}
	signature := ed25519.Sign(s.key, signingText(p, s.keyID, msg.Subject, msgID, fields, ms, msg.Data))
	msg.Header.Set(HeaderSignature, strict.EncodeToString(signature))
	msg.Header.Set(HeaderKeyID, s.keyID)
	msg.Header.Set(HeaderSignedAt, strconv.FormatInt(ms, 10))
	return nil
}

// MessageID is a Nats-Msg-Id for id on subject that another client of the hub cannot compute
// before the producer's copy exists, so it cannot store a forgery under it first.
func (s *Signer) MessageID(subject, id string) string {
	mac := hmac.New(sha256.New, s.idKey)
	mac.Write([]byte(subject + "\n" + id))
	return "msg." + strict.EncodeToString(mac.Sum(nil))
}

// HeldCopyID is the Nats-Msg-Id a producer stores its copy under when the stream already held
// another record, at sequence heldSeq, under msgID: a duplicate answer for a record that does not
// verify under the producer's own key is a forgery that must not suppress the genuine copy. No
// message id spells it, and another client cannot compute it.
func (s *Signer) HeldCopyID(subject, msgID string, heldSeq uint64) string {
	mac := hmac.New(sha256.New, s.heldKey)
	mac.Write([]byte(subject + "\n" + msgID + "\n" + strconv.FormatUint(heldSeq, 10)))
	return "held." + strict.EncodeToString(mac.Sum(nil))
}

// signingText is the text a signature covers (the package doc gives its lines).
func signingText(p Purpose, keyID, subject, msgID string, fields []Field, signedAt int64, data []byte) []byte {
	digest := sha256.Sum256(data)
	var text strings.Builder
	text.WriteString(string(p) + "\n")
	text.WriteString("key-id " + keyID + "\n")
	text.WriteString("subject " + subject + "\n")
	text.WriteString("msg-id " + msgID + "\n")
	for _, field := range fields {
		text.WriteString(field.Header + " " + field.Value + "\n")
	}
	text.WriteString("signed-at " + strconv.FormatInt(signedAt, 10) + "\n")
	text.WriteString("body-sha256 " + hex.EncodeToString(digest[:]) + "\n")
	return []byte(text.String())
}

// reservedFields are the headers no signature lists as a field, lowercased: the signature's own,
// and the message id, which has a line of its own.
var reservedFields = map[string]bool{
	strings.ToLower(HeaderSignature): true, strings.ToLower(HeaderKeyID): true,
	strings.ToLower(HeaderSignedAt): true, strings.ToLower(HeaderSignedFields): true,
	strings.ToLower(nats.MsgIdHdr): true,
}

// checkFieldNames refuses a field list that names a header that is not a plain name, a reserved
// header, or one header twice in any case.
func checkFieldNames(names []string) error {
	seen := map[string]bool{}
	for _, name := range names {
		lower := strings.ToLower(name)
		switch {
		case !fieldName(name):
			return fmt.Errorf("the signed field %q is not a header name of letters, digits and dashes", name)
		case reservedFields[lower]:
			return fmt.Errorf("the signed field %s is a header no signature lists as a field", name)
		case seen[lower]:
			return fmt.Errorf("the signed fields name %s twice", name)
		}
		seen[lower] = true
	}
	return nil
}

func fieldName(name string) bool {
	if name == "" || name[0] == '-' {
		return false
	}
	for _, r := range name {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}

func purposeValue(p Purpose) bool {
	if p == "" {
		return false
	}
	for _, r := range p {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z') {
			return false
		}
	}
	return true
}

// headerValue is whether value can be a line of the signed text and crosses the wire unchanged:
// UTF-8 with no control character, and no white space at either end, which nats.go trims as it
// sends and nats.js trims as it reads (String.prototype.trim: Unicode white space and U+FEFF).
func headerValue(value string) bool {
	if !utf8.ValidString(value) || strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(value)
	last, _ := utf8.DecodeLastRuneInString(value)
	edge := func(r rune) bool { return unicode.IsSpace(r) || r == '\ufeff' }
	return value == "" || !edge(first) && !edge(last)
}

func subjectValue(subject string) bool {
	return subject != "" && headerValue(subject) && !strings.Contains(subject, " ")
}
