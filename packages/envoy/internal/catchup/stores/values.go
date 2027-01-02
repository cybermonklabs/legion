package stores

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/jsonobject"
)

// ErrRecordVersion prevents an older build from overwriting a newer record format.
var ErrRecordVersion = errors.New("stores: unsupported record version")

// Fields holds the fields of a stored object as JSON, with those that this build does not know.
type Fields map[string]json.RawMessage

func versioned(body []byte) (Fields, error) {
	fields, err := jsonobject.Decode(body)
	if err != nil {
		return nil, fmt.Errorf("stores: read the record: %w", err)
	}
	var version int
	if err := json.Unmarshal(fields["v"], &version); err != nil || version != 1 {
		return nil, ErrRecordVersion
	}
	return fields, nil
}

func decodeValue(kind string, body []byte, value any) (Fields, error) {
	fields, err := versioned(body)
	if err != nil {
		return nil, err
	}
	if err := checkKindSize(kind, body); err != nil {
		return nil, err
	}
	return fields, json.Unmarshal(body, value)
}

func encodeValue(fields Fields, value any) ([]byte, error) {
	all, err := jsonobject.Merged(fields, value)
	if err != nil {
		return nil, err
	}
	all["v"] = json.RawMessage("1")
	return jsonobject.Encode(all)
}
