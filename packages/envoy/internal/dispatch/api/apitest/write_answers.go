//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

func JsonFields(t *testing.T, what string, object []byte) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil {
		t.Fatalf("decode %s: %v (%s)", what, err, object)
	}
	return fields
}
