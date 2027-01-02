package api

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
)

func jsonFields(t *testing.T, what string, object []byte) map[string]string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(object, &fields); err != nil {
		t.Fatalf("decode %s, %s: %v", what, object, err)
	}
	written := make(map[string]string, len(fields))
	for name, value := range fields {
		written[name] = string(value)
	}
	return written
}

func fieldNames(fields map[string]string) []string {
	return slices.Sorted(maps.Keys(fields))
}
