package supervise

import (
	"log/slog"
	"testing"
)

const (
	staleHoldLine = "supervise: the process speaks another plugin contract, so this daemon refuses its every legion call; the task waits for the process the refresh lane's relaunch starts"
	floorHoldLine = "supervise: a plugin floor holds the pending task back from this session's older plugin; it goes with the relaunch that brings a plugin at the floor"
	floorWarnLine = "supervise: the pending task needs a newer plugin than this session registered, and no relaunch of this daemon can bring one, so the task stays owed and is not sent"
)

func wantHoldLines(t *testing.T, h *harness, line string, level slog.Level, attrs func(delivery string) map[string]string, deliveries ...string) {
	t.Helper()
	records := h.records.of(line)
	if len(records) != len(deliveries) {
		t.Fatalf("%q was written %d times, want once for each of the held deliveries %v", line, len(records), deliveries)
	}
	for i, r := range records {
		if r.level != level {
			t.Fatalf("%q is %s, want %s", line, r.level, level)
		}
		for key, value := range attrs(deliveries[i]) {
			if got, ok := r.attr(key); !ok || got.String() != value {
				t.Fatalf("line %d of %q carries %s %v (present %v), want %s", i+1, line, key, got, ok, value)
			}
		}
	}
}
