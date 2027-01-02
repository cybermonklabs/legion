package stores

import (
	"encoding/json"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Compared names the stores for which the lists were compared or first seen, and the log's last number then. It is 0 in
// what an older build says of a comparison.
type Compared struct {
	LogID     string `json:"log_id"`
	RecordsID string `json:"records_id"`
	LogLast   uint64 `json:"log_last,omitempty"`

	fields Fields
}

// UnmarshalJSON keeps the fields that this build does not know for the next write.
func (c *Compared) UnmarshalJSON(body []byte) (err error) {
	type plain Compared
	c.fields, err = jsonobject.DecodeInto(body, (*plain)(c))
	return err
}

// MarshalJSON writes the unknown fields back beside the known ones.
func (c Compared) MarshalJSON() ([]byte, error) {
	type plain Compared
	return jsonobject.EncodeFrom(c.fields, plain(c))
}

// SameStores says that both name one log and one store of the records, wherever the log ended.
func (c *Compared) SameStores(as Compared) bool {
	return c != nil && c.LogID == as.LogID && c.RecordsID == as.RecordsID
}

func (c Compared) check() error {
	if c.LogID == "" || c.RecordsID == "" || c.LogLast > native.JSONSequenceMax {
		return errors.New("stores: the compared stores of the duty are malformed")
	}
	return nil
}

// DecodeCompared reads done_for, uncopied_for, open_from or first_seen of the lists duty. It is nil where the duty does
// not have the word.
func DecodeCompared(raw json.RawMessage) (*Compared, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var value *Compared
	if err := json.Unmarshal(raw, &value); err != nil || value == nil {
		return nil, err
	}
	if err := value.check(); err != nil {
		return nil, err
	}
	return value, nil
}

// EncodeCompared writes done_for, uncopied_for, open_from or first_seen of the lists duty.
func EncodeCompared(value Compared) (json.RawMessage, error) {
	if err := value.check(); err != nil {
		return nil, err
	}
	return value.MarshalJSON()
}
