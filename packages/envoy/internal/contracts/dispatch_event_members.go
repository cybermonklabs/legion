package contracts

import (
	"bytes"
	"encoding/json"
)

// WithoutReplyParent returns the payload of a Dispatch envelope without the earlier message that its event answers: with
// a null in_reply_to and without the text that it quotes from there. A payload that names none comes back as it is.
func WithoutReplyParent(payload string) (string, error) {
	if payload == "" {
		return payload, nil
	}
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
	if parent, named := members["in_reply_to"]; !named || bytes.Equal(parent, []byte("null")) {
		return payload, nil
	}
	members["in_reply_to"] = json.RawMessage("null")
	delete(members, "reply_body")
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
