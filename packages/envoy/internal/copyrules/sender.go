package copyrules

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/internal/contracts"
)

// SenderByIDAlone is text with nothing of its sender but the id. The listener cut the sender to what the
// session may see that the message names, and the one that replaced it can have fewer rights.
func SenderByIDAlone(text []byte) ([]byte, error) {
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
