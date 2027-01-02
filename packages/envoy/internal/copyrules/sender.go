package copyrules

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
)

// SenderByIDAlone is text with nothing of its sender but the id, for a reader whose rights nobody held the
// sender's other fields to: a limited member's session, or one that replaced the session that the message names.
//
// A text that does not start as a JSON object names no sender and comes back as it is. One that does and
// cannot be read is an error, since a reader less strict than this one could still find a sender in it.
func SenderByIDAlone(text []byte) ([]byte, error) {
	if !bytes.HasPrefix(bytes.TrimSpace(roleframe.TrimBOM(text)), []byte("{")) {
		return text, nil
	}
	var fields, sender map[string]json.RawMessage
	if err := json.Unmarshal(text, &fields); err != nil {
		return nil, fmt.Errorf("copyrules: the message's fields without its sender's: %w", err)
	}
	if stated, held := fields["sender"]; held {
		if err := json.Unmarshal(stated, &sender); err != nil {
			return nil, fmt.Errorf("copyrules: the message's sender: %w", err)
		}
	}
	if sender == nil {
		return text, nil
	}
	alone, err := json.Marshal(map[string]json.RawMessage{"session_id": sender["session_id"]})
	if err != nil {
		return nil, fmt.Errorf("copyrules: the sender's id alone: %w", err)
	}
	fields["sender"] = alone
	return contracts.EncodeInStoredOrder(text, fields)
}
