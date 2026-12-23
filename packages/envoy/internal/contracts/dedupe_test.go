package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDedupeKeyNamesTheUpstreamEvent(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture struct {
		Keys []struct {
			Name     string   `json:"name"`
			Envelope Envelope `json:"envelope"`
			Names    bool     `json:"names"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	if len(fixture.Keys) == 0 {
		t.Fatal("the dedupe-key fixture holds no rows")
	}
	for _, row := range fixture.Keys {
		if got := DedupeKeyNamesTheUpstreamEvent(row.Envelope); got != row.Names {
			t.Errorf("%s: DedupeKeyNamesTheUpstreamEvent = %v, want %v", row.Name, got, row.Names)
		}
	}
}
