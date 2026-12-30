//go:build testhooks

package apitest

import (
	"encoding/json"
	"testing"
)

func RequireEmptySelected(t *testing.T, where string, raw json.RawMessage) {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("%s: decode answer %s: %v", where, raw, err)
	}
	if selected, ok := fields["selected"]; !ok || string(selected) != "[]" {
		t.Fatalf("%s: answer = %s, want \"selected\":[]", where, raw)
	}
}
