package bus

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
)

const keptIdentityHeader = "Envoy-Kept-Copy"
const keptFrameSeparator = ":frame:"
const keptAfterSeparator = ":after:"

// TakenFrameKeyPrefix reserves the listener's takeover-copy envelope keys.
const TakenFrameKeyPrefix = "agent.takeover."
const withdrawnCopyPrefix = "withdrawn."

// KeptCopyIdentity carries logical coordinates on a trusted role kept lane.
type KeptCopyIdentity struct {
	Key     string `json:"key"`
	Role    string `json:"role"`
	Frame   uint64 `json:"frame,omitempty"`
	Attempt int    `json:"attempt"`
	After   uint64 `json:"after,omitempty"`
}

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
	suffix := ":" + KeptRoleSubject(role) + keptFrameSeparator
	at := strings.LastIndex(logical, suffix)
	if at <= 0 {
		return "", 0, false
	}
	seq, err := strconv.ParseUint(logical[at+len(suffix):], 10, 64)
	return logical[:at], seq, err == nil && seq > 0 && strconv.FormatUint(seq, 10) == logical[at+len(suffix):]
}

func copyKeyMatches(item contracts.Envelope, identity KeptCopyIdentity) bool {
	if identity.Frame == 0 {
		return identity.Key == MsgIDKey(item).String()
	}
	return takenCopyKeyMatches(item.DedupeKey, identity) || takenCopyKeyMatches(strings.TrimPrefix(item.DedupeKey, withdrawnCopyPrefix), identity)
}

func takenCopyKeyMatches(key string, identity KeptCopyIdentity) bool {
	return key == TakenFrameDedupeKey(identity.Key, "", identity.Frame) || key == TakenFrameDedupeKey(identity.Key, "dispatch", identity.Frame)
}

func logicalKeptIdentity(logical, role string, item contracts.Envelope) (KeptCopyIdentity, bool) {
	if identity, ok := logicalKeptBase(logical, role, item); ok {
		return identity, true
	}
	at := strings.LastIndex(logical, keptAfterSeparator)
	if at < 0 {
		return KeptCopyIdentity{}, false
	}
	raw := logical[at+len(keptAfterSeparator):]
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
	if _, _, trusted := ParseKeptRoleSubject(subject); !trusted {
		return nil, false
	}
	values := header.Values(keptIdentityHeader)
	if len(values) == 0 {
		return nil, false
	}
	var identity KeptCopyIdentity
	if len(values) != 1 || json.Unmarshal([]byte(values[0]), &identity) != nil {
		return nil, true
	}
	return &identity, false
}

func keptEnvelopeHeader(subject string, item contracts.Envelope, logical string, header nats.Header) nats.Header {
	role, _, kept := ParseKeptRoleSubject(subject)
	if !kept {
		return header
	}
	identity, ok := logicalKeptIdentity(logical, role, item)
	if !ok {
		return header
	}
	if header == nil {
		header = make(nats.Header, 1)
	}
	data, _ := json.Marshal(identity)
	header.Set(keptIdentityHeader, string(data))
	return header
}

func validatedKeptIdentity(stored StoredMessage, item contracts.Envelope, role string) (KeptCopyIdentity, bool) {
	owner, _, trusted := ParseKeptRoleSubject(stored.Subject)
	if !trusted || owner != role || stored.Keep.CopyInvalid || !keptEnvelopeMatches(item, role) {
		return KeptCopyIdentity{}, false
	}
	identity := KeptCopyIdentity{}
	if stored.Keep.Copy != nil {
		identity = *stored.Keep.Copy
		if identity.Role != role || identity.Key == "" || identity.Attempt < 1 ||
			identity.Frame != 0 && identity.Attempt != 1 || !copyKeyMatches(item, identity) {
			return KeptCopyIdentity{}, false
		}
		if !canonicalStorageID(stored.MsgID) {
			legacy, valid := logicalKeptIdentity(stored.MsgID, role, item)
			if !valid || legacy != identity {
				return KeptCopyIdentity{}, false
			}
		}
	} else {
		var valid bool
		identity, valid = logicalKeptIdentity(stored.MsgID, role, item)
		if !valid {
			return KeptCopyIdentity{}, false
		}
	}
	if stored.Sequence != 0 && identity.After >= stored.Sequence {
		return KeptCopyIdentity{}, false
	}
	return identity, true
}

func keptEnvelopeMatches(item contracts.Envelope, role string) bool {
	if topicRole, named := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix); named {
		claim, err := contracts.RoleClaimOf(topicRole)
		return err == nil && claim.Key == role
	}
	claim, err := contracts.RoleClaimOf(item.Role)
	return err == nil && claim.Key == role
}

// InvalidKeptIdentity rejects contradictory or missing keyed-copy metadata on role kept lanes.
func InvalidKeptIdentity(stored StoredMessage, item contracts.Envelope, role string) bool {
	if stored.Keep.Copy == nil && !stored.Keep.CopyInvalid && !canonicalStorageID(stored.MsgID) {
		return false
	}
	_, valid := validatedKeptIdentity(stored, item, role)
	return !valid
}

// KeptFrameOriginal returns the original forward coordinates from a validated kept copy.
func KeptFrameOriginal(stored StoredMessage, item contracts.Envelope, role string) (string, uint64, bool) {
	identity, valid := validatedKeptIdentity(stored, item, role)
	return identity.Key, identity.Frame, valid && identity.Frame > 0
}

// WithdrawnKeptFrame recognizes a withdrawal without requiring the writer's key.
func WithdrawnKeptFrame(stored StoredMessage, item contracts.Envelope, role string) bool {
	identity, valid := validatedKeptIdentity(stored, item, role)
	return valid && identity.Frame > 0 && strings.HasPrefix(item.DedupeKey, withdrawnCopyPrefix) &&
		takenCopyKeyMatches(strings.TrimPrefix(item.DedupeKey, withdrawnCopyPrefix), identity)
}

// ValidatedKeptAttempt returns known source coordinates, never the legacy parser's default.
func ValidatedKeptAttempt(stored StoredMessage, item contracts.Envelope, role string) (attempt int, after uint64, known bool) {
	identity, valid := validatedKeptIdentity(stored, item, role)
	return identity.Attempt, identity.After, valid
}
