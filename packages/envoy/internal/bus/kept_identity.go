package bus

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/textproto"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

const keptIdentityHeader = "Envoy-Kept-Copy"
const keptFrameSeparator = ":frame:"

const emptyKeptOriginalKey = "="

// KeptAfterSeparator joins a legacy publication to the ended copy it follows.
const KeptAfterSeparator = ":after:"

// TakenFrameKeyPrefix reserves the listener's takeover-copy envelope keys.
const TakenFrameKeyPrefix = "agent.takeover."

// WithdrawnCopyPrefix distinguishes withdrawal envelopes from takeover mail.
const WithdrawnCopyPrefix = "withdrawn."

// KeptCopyIdentity carries logical coordinates on a trusted role kept lane.
type KeptCopyIdentity struct {
	Key     string
	Role    string
	Frame   uint64
	Attempt int
	After   uint64
}

// LogicalID derives a publication name from explicit writer coordinates, without parsing an ID.
func (identity KeptCopyIdentity) LogicalID() string {
	var logical string
	if identity.Frame != 0 {
		logical = TakenFrameMsgID(identity.Key, identity.Role, identity.Frame)
	} else {
		logical = KeptAttemptMsgID(identity.Key, identity.Role, identity.Attempt)
	}
	if identity.After != 0 {
		logical += KeptAfterSeparator + strconv.FormatUint(identity.After, 10)
	}
	return logical
}

// ErrInvalidKeptIdentity refuses missing or inconsistent kept publication coordinates.
var ErrInvalidKeptIdentity error = refusal("a kept copy has missing or invalid identity coordinates")

// TakenFrameMsgID names the logical publication shared by a copy and its withdrawal.
func TakenFrameMsgID(key, role string, seq uint64) string {
	return KeptMsgID(key, role) + keptFrameSeparator + strconv.FormatUint(seq, 10)
}

// TakenFrameDedupeKey preserves the envelope key independently of its storage ID.
func TakenFrameDedupeKey(key, source string, seq uint64) string {
	sum := sha256.Sum256([]byte(key + keptFrameSeparator + strconv.FormatUint(seq, 10)))
	prefix := TakenFrameKeyPrefix
	if strings.HasPrefix(key, PublishDedupePrefix) {
		prefix = PublishDedupePrefix
		if source == "dispatch" {
			prefix += "takeover."
		}
	}
	return prefix + hex.EncodeToString(sum[:16])
}

// LegacyTakenFrameOf reads only the unkeyed publication form.
func LegacyTakenFrameOf(logical, role string) (key string, seq uint64, ok bool) {
	key, seq, ok = legacyMarkedKeptID(logical, role, keptFrameSeparator)
	if key == "" {
		return "", 0, false
	}
	return key, seq, ok
}

func legacyMarkedKeptID(logical, role, mark string) (key string, seq uint64, ok bool) {
	suffix := KeptMsgID("", role) + mark
	at := strings.LastIndex(logical, suffix)
	if at < 0 {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(logical[at+len(suffix):], 10, 64)
	return logical[:at], seq, err == nil
}

func copyKeyMatches(item contracts.Envelope, identity KeptCopyIdentity) bool {
	if identity.Frame == 0 {
		return identity.Key == MsgIDKey(item).String()
	}
	return takenCopyKeyMatches(item.DedupeKey, identity) || takenCopyKeyMatches(strings.TrimPrefix(item.DedupeKey, WithdrawnCopyPrefix), identity)
}

func takenCopyKeyMatches(key string, identity KeptCopyIdentity) bool {
	return key == TakenFrameDedupeKey(identity.Key, "", identity.Frame) || key == TakenFrameDedupeKey(identity.Key, "dispatch", identity.Frame)
}

func logicalKeptIdentity(logical, role string, item contracts.Envelope) (KeptCopyIdentity, bool) {
	if identity, ok := logicalKeptBase(logical, role, item); ok {
		return identity, true
	}
	at := strings.LastIndex(logical, KeptAfterSeparator)
	if at < 0 {
		return KeptCopyIdentity{}, false
	}
	raw := logical[at+len(KeptAfterSeparator):]
	after, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || after == 0 || strconv.FormatUint(after, 10) != raw {
		return KeptCopyIdentity{}, false
	}
	identity, ok := logicalKeptBase(logical[:at], role, item)
	identity.After = after
	return identity, ok
}

func logicalKeptBase(logical, role string, item contracts.Envelope) (KeptCopyIdentity, bool) {
	identity := KeptCopyIdentity{Role: role, Key: MsgIDKey(item).String(), Attempt: 1}
	first := KeptMsgID(identity.Key, role)
	if logical == first {
		return identity, true
	}
	if raw, ok := strings.CutPrefix(logical, first+keptAttemptSeparator); ok {
		attempt, err := strconv.Atoi(raw)
		if err == nil && attempt >= 2 && strconv.Itoa(attempt) == raw {
			identity.Attempt = attempt
			return identity, true
		}
	}
	if key, frame, ok := LegacyTakenFrameOf(logical, role); ok {
		identity.Key, identity.Frame = key, frame
		return identity, copyKeyMatches(item, identity)
	}
	return KeptCopyIdentity{}, false
}

func keptIdentityOf(subject string, header nats.Header) (*KeptCopyIdentity, bool) {
	role, _, trusted := ParseKeptRoleSubject(subject)
	if !trusted {
		return nil, false
	}
	values := header.Values(keptIdentityHeader)
	if len(values) == 0 {
		return nil, false
	}
	if len(values) != 1 {
		return nil, true
	}
	fields := strings.Split(values[0], " ")
	if len(fields) < 4 || len(fields) > 5 || fields[0] != "1" {
		return nil, true
	}
	attempt, err := strconv.Atoi(fields[1])
	if err != nil || attempt < 1 || strconv.Itoa(attempt) != fields[1] {
		return nil, true
	}
	frame, frameErr := strconv.ParseUint(fields[2], 10, 64)
	after, afterErr := strconv.ParseUint(fields[3], 10, 64)
	if frameErr != nil || afterErr != nil || strconv.FormatUint(frame, 10) != fields[2] || strconv.FormatUint(after, 10) != fields[3] ||
		(frame == 0 && len(fields) != 4) || (frame != 0 && (len(fields) != 5 || attempt != 1)) {
		return nil, true
	}
	identity := &KeptCopyIdentity{Role: role, Frame: frame, Attempt: attempt, After: after}
	if frame != 0 && fields[4] != emptyKeptOriginalKey {
		key, err := base64.RawURLEncoding.Strict().DecodeString(fields[4])
		if err != nil || len(key) == 0 || base64.RawURLEncoding.EncodeToString(key) != fields[4] {
			return nil, true
		}
		identity.Key = string(key)
	}
	return identity, false
}

// UsesKeyedMessageIDs reports whether this client's derived storage IDs use its configured key.
func (c *Client) UsesKeyedMessageIDs() bool { return c.messageIDKey != nil }

var natsHeaderValueReplacer = strings.NewReplacer("\r", " ", "\n", " ")

func natsHeaderValue(value string) string {
	return natsHeaderValueReplacer.Replace(textproto.TrimString(value))
}

func (c *Client) envelopeHeader(subject string, item contracts.Envelope, logical string, identity *KeptCopyIdentity, header nats.Header) (nats.Header, error) {
	if role, _, kept := ParseKeptRoleSubject(subject); kept {
		if identity != nil && (!validCopyCoordinates(*identity, item, role) || identity.LogicalID() != logical) {
			return nil, fmt.Errorf("%w: role %s", ErrInvalidKeptIdentity, role)
		}
		if c.messageIDKey != nil {
			if identity == nil {
				return nil, fmt.Errorf("%w: role %s", ErrInvalidKeptIdentity, role)
			}
			if header == nil {
				header = make(nats.Header, 2)
			}
			value := "1 " + strconv.Itoa(identity.Attempt) + " " + strconv.FormatUint(identity.Frame, 10) + " " + strconv.FormatUint(identity.After, 10)
			if identity.Frame != 0 {
				key := emptyKeptOriginalKey
				if identity.Key != "" {
					key = base64.RawURLEncoding.EncodeToString([]byte(identity.Key))
				}
				value += " " + key
				if natsHeaderValue(header.Get(KeptKeepKeyHeader)) == natsHeaderValue(identity.Key) {
					header.Del(KeptKeepKeyHeader)
				}
			}
			header.Set(keptIdentityHeader, value)
		}
	}
	physical := c.storageID("envelope", logical)
	if physical != "" {
		if header == nil {
			header = make(nats.Header, 1)
		}
		header.Set(nats.MsgIdHdr, string(physical))
	}
	return header, nil
}

func recoverOmittedKeepKey(stored *StoredMessage, header nats.Header) {
	if stored.Sequence != 0 && stored.Keep.For > 0 && len(header.Values(KeptKeepKeyHeader)) == 0 && canonicalStorageID(stored.MsgID) {
		role, _, kept := ParseKeptRoleSubject(stored.Subject)
		var item contracts.Envelope
		if kept && json.Unmarshal(stored.Data, &item) == nil {
			if identity, valid := validatedKeptIdentity(*stored, item, role); valid && identity.Frame != 0 {
				stored.Keep.Key = identity.Key
			}
		}
	}
}

func validCopyCoordinates(identity KeptCopyIdentity, item contracts.Envelope, role string) bool {
	return identity.Role == role && identity.Attempt >= 1 &&
		(identity.Frame == 0 || identity.Attempt == 1) && keptEnvelopeMatches(item, role) && copyKeyMatches(item, identity)
}

func keyedKeptID(msgID string) bool {
	return strings.HasPrefix(msgID, storageIDPrefix) && !strings.Contains(msgID, ":")
}

func validatedKeptIdentity(stored StoredMessage, item contracts.Envelope, role string) (KeptCopyIdentity, bool) {
	if !keyedKeptID(stored.MsgID) {
		return logicalKeptIdentity(stored.MsgID, role, item)
	}
	if !canonicalStorageID(stored.MsgID) {
		return KeptCopyIdentity{}, false
	}
	owner, _, trusted := ParseKeptRoleSubject(stored.Subject)
	if !trusted || owner != role || !keptEnvelopeMatches(item, role) {
		return KeptCopyIdentity{}, false
	}
	if stored.Keep.CopyInvalid || stored.Keep.Copy == nil {
		return KeptCopyIdentity{}, false
	}
	identity := *stored.Keep.Copy
	if identity.Frame == 0 && identity.Key == "" {
		identity.Key = MsgIDKey(item).String()
	}
	if !validCopyCoordinates(identity, item, role) || stored.Sequence != 0 && identity.After >= stored.Sequence {
		return KeptCopyIdentity{}, false
	}
	return identity, true
}

func keptEnvelopeMatches(item contracts.Envelope, role string) bool {
	if topicRole, named := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); named && topicRole != "" {
		claim, _ := contracts.RoleClaimOf(topicRole)
		if claim.Key != "" {
			return claim.Key == role
		}
	}
	claim, _ := contracts.RoleClaimOf(item.Role)
	return claim.Key != "" && claim.Key == role
}

// InvalidKeptIdentity rejects contradictory or missing keyed-copy metadata on role kept lanes.
func InvalidKeptIdentity(stored StoredMessage, item contracts.Envelope, role string) bool {
	if !keyedKeptID(stored.MsgID) {
		return false
	}
	_, valid := validatedKeptIdentity(stored, item, role)
	return !valid
}

// KeptCopyFormer reports whether a former holder may have received this copy.
func KeptCopyFormer(stored StoredMessage, item contracts.Envelope, role string) bool {
	if !keyedKeptID(stored.MsgID) {
		_, _, frame := legacyMarkedKeptID(stored.MsgID, role, keptFrameSeparator)
		_, _, after := legacyMarkedKeptID(stored.MsgID, role, KeptAfterSeparator)
		return frame || after
	}
	identity, valid := validatedKeptIdentity(stored, item, role)
	return valid && (identity.Frame != 0 || identity.After != 0)
}

// KeptFrameOriginal returns the original forward coordinates from a validated kept copy.
func KeptFrameOriginal(stored StoredMessage, item contracts.Envelope, role string) (string, uint64, bool) {
	identity, valid := validatedKeptIdentity(stored, item, role)
	return identity.Key, identity.Frame, valid && identity.Frame > 0
}

// WithdrawnKeptFrame recognizes a withdrawal without requiring the writer's key.
func WithdrawnKeptFrame(stored StoredMessage, item contracts.Envelope, role string) bool {
	identity, valid := validatedKeptIdentity(stored, item, role)
	return valid && identity.Frame > 0 && strings.HasPrefix(item.DedupeKey, WithdrawnCopyPrefix) &&
		takenCopyKeyMatches(strings.TrimPrefix(item.DedupeKey, WithdrawnCopyPrefix), identity)
}

// ValidatedKeptAttempt returns known source coordinates, never the legacy parser's default.
func ValidatedKeptAttempt(stored StoredMessage, item contracts.Envelope, role string) (attempt int, after uint64, known bool) {
	identity, valid := validatedKeptIdentity(stored, item, role)
	return identity.Attempt, identity.After, valid
}
