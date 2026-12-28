package contracts

import (
	"bytes"
	"encoding/json"
	"strings"
)

// WithoutReplyParent returns the payload of a Dispatch envelope without the earlier message that its event answers: with
// a null in_reply_to and without the text that it quotes from there. A payload that names none comes back as it is.
func WithoutReplyParent(payload string) (string, error) {
	return changeEventMembers(payload, func(members map[string]json.RawMessage) bool {
		parent, named := members["in_reply_to"]
		if !named || bytes.Equal(parent, []byte("null")) {
			return false
		}
		members["in_reply_to"] = json.RawMessage("null")
		delete(members, "reply_body")
		return true
	})
}

// WithoutReferenceCounts returns the payload of a Dispatch envelope without the counts of its event
// (ReferenceCountsField), and one that holds none as it is.
func WithoutReferenceCounts(payload string) (string, error) {
	if !strings.Contains(payload, ReferenceCountsField) {
		return payload, nil
	}
	return changeEventMembers(payload, func(members map[string]json.RawMessage) bool {
		held := len(members)
		delete(members, ReferenceCountsField)
		return len(members) != held
	})
}

// changeEventMembers has change edit the members of the event's own payload, whether the envelope carries the event alone or
// beside a delivery, and keeps the stored order of the rest.
func changeEventMembers(payload string, change func(members map[string]json.RawMessage) bool) (string, error) {
	var frame map[string]json.RawMessage
	if err := json.Unmarshal([]byte(payload), &frame); err != nil {
		return "", err
	}
	event, stored := frame, []byte(payload)
	_, targeted := frame["delivery"]
	if targeted {
		event, stored = nil, frame["event"]
		if err := json.Unmarshal(stored, &event); err != nil {
			return "", err
		}
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(event["payload"], &members); err != nil {
		return "", err
	}
	if !change(members) {
		return payload, nil
	}
	encoded, err := EncodeInStoredOrder(event["payload"], members)
	if err != nil {
		return "", err
	}
	event["payload"] = encoded
	if encoded, err = EncodeInStoredOrder(stored, event); err == nil && targeted {
		frame["event"] = encoded
		encoded, err = EncodeInStoredOrder([]byte(payload), frame)
	}
	return string(encoded), err
}
