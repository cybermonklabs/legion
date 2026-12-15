package record

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The daemon's outbox key (OutboxKey, ParseOutboxKey) against the outbox_keys rows of
// packages/contracts/fixtures/dedupe-keys.json, which the listener's contracts.IsLegionOutboxKey is
// tested against too (TestIsLegionOutboxKey in packages/envoy/internal/contracts): the listener
// hashes every key the daemon writes with its content (bus.MsgIDKey), so a change of the daemon's
// key that the listener would stop hashing fails here or there, rather than leaving the daemon's
// republish of one row stored twice.
func TestOutboxKeyAgreesWithTheSharedFixture(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture struct {
		OutboxKeys []struct {
			Name           string `json:"name"`
			Key            string `json:"key"`
			DaemonRow      int64  `json:"daemon_row"`
			ListenerHashes bool   `json:"listener_hashes"`
		} `json:"outbox_keys"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	daemonRows := 0
	for _, row := range fixture.OutboxKeys {
		id, ok := ParseOutboxKey(row.Key)
		if want := row.DaemonRow > 0; ok != want || (ok && id != row.DaemonRow) {
			t.Errorf("%s: ParseOutboxKey(%q) = %d, %v; want %d, %v", row.Name, row.Key, id, ok, row.DaemonRow, want)
		}
		if row.DaemonRow == 0 {
			continue
		}
		daemonRows++
		if got := OutboxKey(row.DaemonRow); got != row.Key {
			t.Errorf("%s: OutboxKey(%d) = %q, want %q", row.Name, row.DaemonRow, got, row.Key)
		}
		if !row.ListenerHashes {
			t.Errorf("%s: the daemon writes %q, and the fixture has the listener not hash it", row.Name, row.Key)
		}
	}
	if daemonRows == 0 {
		t.Fatal("the fixture's outbox_keys hold no key the daemon writes")
	}
}
