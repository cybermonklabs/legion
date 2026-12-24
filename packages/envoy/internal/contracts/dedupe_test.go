package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDedupeKeyNamesTheUpstreamEvent(t *testing.T) {
	t.Parallel()
	fixture := readDedupeKeys(t)
	if len(fixture.Keys) == 0 {
		t.Fatal("the dedupe-key fixture holds no rows")
	}
	for _, row := range fixture.Keys {
		if got := DedupeKeyNamesTheUpstreamEvent(row.Envelope); got != row.Names {
			t.Errorf("%s: DedupeKeyNamesTheUpstreamEvent = %v, want %v", row.Name, got, row.Names)
		}
	}
}

func TestIsLegionOutboxKey(t *testing.T) {
	t.Parallel()
	fixture := readDedupeKeys(t)
	daemonRows := 0
	for _, row := range fixture.OutboxKeys {
		if got := IsLegionOutboxKey(row.Key); got != row.ListenerHashes {
			t.Errorf("%s: IsLegionOutboxKey(%q) = %v, want %v", row.Name, row.Key, got, row.ListenerHashes)
		}
		if row.DaemonRow > 0 {
			daemonRows++
			if !row.ListenerHashes {
				t.Errorf("%s: the daemon writes %q, and the fixture has the listener not hash it", row.Name, row.Key)
			}
		}
	}
	if daemonRows == 0 {
		t.Fatal("the fixture's outbox_keys hold no key the daemon writes")
	}
}

type dedupeKeys struct {
	Keys []struct {
		Name     string   `json:"name"`
		Envelope Envelope `json:"envelope"`
		Names    bool     `json:"names"`
	} `json:"keys"`
	OutboxKeys []struct {
		Name           string `json:"name"`
		Key            string `json:"key"`
		DaemonRow      int64  `json:"daemon_row"`
		ListenerHashes bool   `json:"listener_hashes"`
	} `json:"outbox_keys"`
}

func readDedupeKeys(t *testing.T) dedupeKeys {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture dedupeKeys
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	return fixture
}
