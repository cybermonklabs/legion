package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// dedupeKeyNamesItsEvent's test in packages/contracts/src/envelope.test.ts reads the same rows: the
// stream's MsgId and every host's dedupe answer one question, so a key either side misjudges is a
// repeat one of them drops and the other does not, or a distinct event both lose.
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

// The Legion daemon outbox key space is every key that begins with legion-outbox:, alone or behind
// the role forward's prefix, whatever follows: a caller's key there, one spelled as a row's content
// key among them, is hashed with its content as the daemon's own key is (bus.MsgIDKey). The rows
// are the fixture's outbox_keys, which the daemon's record.ParseOutboxKey is tested against too
// (TestOutboxKeyAgreesWithTheSharedFixture in packages/daemon/internal/record): a key the daemon
// writes is a key the listener hashes, so a change of the daemon's key that the listener would stop
// hashing fails one of the two.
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

// dedupeKeys is packages/contracts/fixtures/dedupe-keys.json.
type dedupeKeys struct {
	Keys []struct {
		Name     string   `json:"name"`
		Envelope Envelope `json:"envelope"`
		Names    bool     `json:"names"`
	} `json:"keys"`
	// OutboxKeys are keys of the Legion daemon outbox key space and near it: the row the daemon
	// writes the key for (0 for none), and whether the listener hashes the key with its content.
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
