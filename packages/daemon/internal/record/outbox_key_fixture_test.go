package record

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The daemon's outbox keys (OutboxPublishKey, OutboxKey, ParseOutboxKey) against the outbox_keys rows of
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
			Name                  string `json:"name"`
			Key                   string `json:"key"`
			DaemonRow             int64  `json:"daemon_row"`
			DaemonCreatedAtMicros int64  `json:"daemon_created_at_micros"`
			ListenerHashes        bool   `json:"listener_hashes"`
		} `json:"outbox_keys"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	legacyRows, timedRows := 0, 0
	for _, row := range fixture.OutboxKeys {
		var wantTime time.Time
		if row.DaemonCreatedAtMicros != 0 {
			wantTime = time.UnixMicro(row.DaemonCreatedAtMicros).UTC()
		}
		id, createdAt, _, ok := ParseOutboxKey(row.Key)
		if want := row.DaemonRow > 0; ok != want || (ok && (id != row.DaemonRow || !createdAt.Equal(wantTime))) {
			t.Errorf("%s: ParseOutboxKey(%q) = %d, %s, %v; want %d, %s, %v", row.Name, row.Key, id, createdAt, ok, row.DaemonRow, wantTime, want)
		}
		if row.DaemonRow == 0 {
			continue
		}
		var built string
		if wantTime.IsZero() {
			legacyRows++
			built = OutboxKey(row.DaemonRow)
		} else {
			timedRows++
			built = OutboxPublishKey(row.DaemonRow, wantTime)
		}
		if built != row.Key {
			t.Errorf("%s: key for row %d at %s = %q, want %q", row.Name, row.DaemonRow, wantTime, built, row.Key)
		}
		if !row.ListenerHashes {
			t.Errorf("%s: the daemon writes %q, and the fixture has the listener not hash it", row.Name, row.Key)
		}
	}
	if legacyRows == 0 || timedRows == 0 {
		t.Fatalf("the fixture must cover both outbox key forms, got %d ID-only and %d timed rows", legacyRows, timedRows)
	}
}
