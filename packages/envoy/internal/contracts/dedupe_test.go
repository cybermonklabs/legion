package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dedupeKeyNamesItsEvent's test in packages/contracts/src/envelope.test.ts reads the same rows: the
// stream's MsgId and every host's dedupe answer one question, so a key either side misjudges is a
// repeat one of them drops and the other does not, or a distinct event both lose.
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

// The Legion daemon outbox key space is every key that begins with legion-outbox:, alone or behind
// the role forward's prefix, whatever follows: a caller's key there, one spelled as a row's content
// key among them, is hashed with its content as the daemon's own key is (bus.MsgIDKey).
func TestIsLegionOutboxKey(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]bool{
		"legion-outbox:1":                             true,
		"legion-outbox:9007199254740993":              true,
		RoleForwardDedupePrefix + "legion-outbox:41":  true,
		"legion-outbox:":                              true,
		"legion-outbox:4a":                            true,
		"legion-outbox:3#" + strings.Repeat("ab", 32): true,
		RoleForwardDedupePrefix + "legion-outbox:":    true,
		"legion-outbox:4" + RoleForwardDedupePrefix:   true,
		"xlegion-outbox:4":                            false,
		"publish.legion-outbox:4":                     false,
		"legion-outbox":                               false,
		"":                                            false,
	} {
		if got := IsLegionOutboxKey(key); got != want {
			t.Errorf("IsLegionOutboxKey(%q) = %v, want %v", key, got, want)
		}
	}
}
