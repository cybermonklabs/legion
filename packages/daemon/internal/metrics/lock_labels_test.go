package metrics

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestUnknownLockLabelWarnsOnce(t *testing.T) {
	// Not parallel: this test temporarily replaces the process-wide logger.
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	r := New("TEST", BuildInfo{}, testSets())
	o := r.LockObserver()
	o.LockWaited("not_a_lock", 0, false, time.Second, true)
	o.LockHeld("not_a_lock", time.Second)
	o.LockWaited("not_a_lock", 0, false, time.Second, true)
	if got := strings.Count(logs.String(), "metric label value refused"); got != 1 {
		t.Fatalf("unknown lock produced %d warnings, want one: %s", got, logs.String())
	}
	if !strings.Contains(logs.String(), "not_a_lock") {
		t.Fatalf("warning did not identify the refused value: %s", logs.String())
	}
	o.LockWaited("leader", 0, false, time.Second, true)
	requireSamples(t, r, `legion_lock_wait_seconds_total{lock="leader",project="TEST"} 1`)
}
