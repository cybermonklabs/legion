package main

// The one read of a stored message that the session relay (sessionRelays.takeOverFrame), a
// takeover pass (takenFrame), the kept lane's walk (judgeKeptRoleCopy) and the edge's frame rule
// (edgeFrameVerdict) share, so the four tell a role message by one rule. It reads through the one
// reader of a frame's top-level fields (githubevent.TopLevelFields), which the edge's exact-key
// read of a field (githubevent.ExactString) reads through too, so the edge and the relay read each
// field of a frame alike.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/githubevent"
	"github.com/sjawhar/envoy/internal/store"
)

// errRoleFrameUnreadable is readRoleFrame's answer for a message no read can tell a role message
// or not: after a leading UTF-8 BOM, it is not a JSON object, or it names no role and its topic or
// its role mark is present and not a string.
var errRoleFrameUnreadable = errors.New("the message's role cannot be read")

// roleFrame is what readRoleFrame reads of a stored message: the message past its byte order mark,
// which envelope reads whole, the raw values of its topic, its role mark and its event id by their
// exact keys, nil for a field the message does not hold, and the role it is a message of, empty
// for a message that is no role message.
type roleFrame struct {
	data                 []byte
	topic, mark, eventID json.RawMessage
	role                 string
}

// readRoleFrame reads data, past a leading UTF-8 BOM, as a JSON object
// (githubevent.EachTopLevelField) and tells its role from two fields alone, each by its exact key:
// the topic, as the plugins' transport reads it (InboundEnvelopeSchema in
// packages/envoy-client/src/delivery.ts, whose topic renderInbound reads), and the role mark,
// which no plugin reads from an inbound frame, so the rule for it is the listener's own. A message
// whose topic is a role's topic (roleOfLaneTopic) is a role message of that role whatever else it
// carries, and one whose topic names no role is a role message of the role its role mark names, in
// either form, keyed as its claim is (store.RoleClaimKeyOf). A reader that matched keys without
// regard to case, as encoding/json does into a struct, would take a later "TOPIC" key as the
// topic, which the plugins' transport does not; one that decoded the whole envelope would refuse a
// message for a field that tells no role, such as an event id written as a number; and one with
// encoding/json's limit on nesting would refuse a message with a value nested deeper than 10,000,
// which JSON.parse reads. Each would hand a role message to a session that does not hold the role.
// A null field is an absent one.
//
// The read keeps the topic, the role mark and the event id alone, and leaves every other field to
// envelope: the session relay makes this read of every frame it judges, before it reads a claim
// (sessionRelays.takeOverFrame), so it makes no allocation for each key a frame holds, and reads
// the others only for a role message it copies. Its error names a field and the JSON type it
// holds, or a key quoted and cut to githubevent's shownChars characters, and never a whole value or
// key, which can be as long as the message: the kept lane's walk logs it (judgeKeptRoleCopy). The
// answer is errRoleFrameUnreadable for a message no read can tell a role message or not.
func readRoleFrame(data []byte) (roleFrame, error) {
	frame := roleFrame{data: bytes.TrimPrefix(data, githubevent.BOM)}
	err := githubevent.EachTopLevelField(frame.data, func(key, value []byte) {
		switch {
		case githubevent.KeyNames(key, "topic"):
			frame.topic = value
		case githubevent.KeyNames(key, "role"):
			frame.mark = value
		case githubevent.KeyNames(key, "event_id"):
			frame.eventID = value
		}
	})
	if err != nil {
		return roleFrame{}, fmt.Errorf("%w: it is not a JSON object: %w", errRoleFrameUnreadable, err)
	}
	topic, topicErr := fieldText("topic", frame.topic)
	mark, markErr := fieldText("role", frame.mark)
	if role, ok := roleOfLaneTopic(topic); ok {
		frame.role = role
		return frame, nil
	}
	if mark != "" {
		frame.role = store.RoleClaimKeyOf(mark)
		if frame.role != "" {
			return frame, nil
		}
	}
	if err := errors.Join(topicErr, markErr); err != nil {
		return roleFrame{}, fmt.Errorf("%w: %w", errRoleFrameUnreadable, err)
	}
	return frame, nil
}

// fieldText is the string raw, the value of the frame's field name, holds: empty when the field is
// absent or null, and an error naming the field and the JSON type it holds when that is not a
// string. The error holds nothing of the value, which can be as long as the message.
func fieldText(name string, raw json.RawMessage) (string, error) {
	if raw == nil || string(raw) == "null" {
		return "", nil
	}
	var value string
	if raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", fmt.Errorf("its %s is %s, not a string", name, jsonType(raw))
	}
	return value, nil
}

// jsonType names the JSON type of raw, a value githubevent.EachTopLevelField kept as its raw text.
// It reads only the first byte of an object, an array or a string, so it names one nested at any
// depth.
func jsonType(raw json.RawMessage) string {
	switch raw[0] {
	case '{':
		return "a JSON object"
	case '[':
		return "a JSON array"
	case '"':
		return "a JSON string that does not decode"
	}
	switch {
	case string(raw) == "true" || string(raw) == "false":
		return "a JSON boolean"
	case json.Valid(raw):
		return "a JSON number"
	}
	return "no JSON value"
}

// envelope is the frame's envelope read field by field, each by its exact key, from every
// top-level field the message holds, which readRoleFrame left to this read: the session relay
// reads them only for a role message it copies. A field whose value the envelope's type for it
// does not take is left unset, rather than refusing the whole message as a decode into the
// envelope would, and an integer field written as a JSON number with a zero fraction, such as
// 1795191371979.0, is read as that integer, while one written as a JSON string is left unset, as
// encoding/json leaves it (wholeNumber). Nothing here applies the wire rules or the envelope's own
// (decodeStoredEnvelope), so a message is copied and forwarded whatever they would say of it: an
// urgency or a source a newer build adds is a string the envelope holds, and the copy keeps it for
// the holder's reader to judge; an expects_reply word ExpectsReply does not know is a value that
// field cannot hold, so the copy leaves it out, and the holder reads the message with no
// expects_reply. Every field of the envelope is read this way, the kept lane's walk needing them
// all - the dedupe key, the source, the sender's session, the role mark and the payload to judge a
// copy, and every field to forward it - and a field a later version of the envelope adds is read
// the same way with no change here.
func (f roleFrame) envelope() contracts.Envelope {
	fields := map[string]json.RawMessage{}
	// readRoleFrame read these bytes by the same walk with no error, so this walk ends the same
	// way; the last value of a repeated key wins, as JSON.parse keeps it.
	_ = githubevent.EachTopLevelField(f.data, func(key, value []byte) { fields[githubevent.Key(key)] = value })
	var item contracts.Envelope
	value := reflect.ValueOf(&item).Elem()
	for i := range value.NumField() {
		field := value.Type().Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		raw, ok := fields[name]
		if !ok || name == "" || name == "-" {
			continue
		}
		slot := reflect.New(field.Type)
		if err := json.Unmarshal(raw, slot.Interface()); err == nil {
			value.Field(i).Set(slot.Elem())
			continue
		}
		if whole, ok := wholeNumber(raw); ok {
			switch {
			case field.Type.Kind() == reflect.Int64:
				value.Field(i).SetInt(whole)
			case field.Type.Kind() == reflect.Pointer && field.Type.Elem().Kind() == reflect.Int64:
				value.Field(i).Set(reflect.ValueOf(&whole))
			}
		}
	}
	return item
}

// wholeNumber is raw read as a JSON number with no fraction that an int64 holds, and whether it is
// one. A JSON string that holds a number is none: encoding/json refuses it for an integer, and the
// envelope's schema types such a field as an integer.
func wholeNumber(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || raw[0] == '"' {
		return 0, false
	}
	var number json.Number
	if err := json.Unmarshal(raw, &number); err != nil {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(number.String(), 64)
	if err != nil || parsed != math.Trunc(parsed) || math.Abs(parsed) >= math.MaxInt64 {
		return 0, false
	}
	return int64(parsed), true
}
