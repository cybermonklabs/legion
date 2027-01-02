package model

import (
	"encoding/json"
	"testing"
)

func TestAskCarriesTheBacklinkCountKey(t *testing.T) {
	count := 3
	encoded, err := json.Marshal(Ask{ID: "ask-1", ReferencedByCount: &count})
	if err != nil {
		t.Fatalf("encode ask: %v", err)
	}
	ask := map[string]any{}
	if err := json.Unmarshal(encoded, &ask); err != nil {
		t.Fatalf("decode ask: %v", err)
	}
	if ask[ReferencedByCountKey] != float64(count) {
		t.Fatalf("ask[%q] = %#v, want %d: %s", ReferencedByCountKey, ask[ReferencedByCountKey], count, encoded)
	}
}
