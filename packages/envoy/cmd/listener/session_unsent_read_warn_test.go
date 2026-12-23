package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read the listener makes under a session's lock (bus.WithLockHeld) while its main connection is
// down, which the bus refuses at once and unsent, logs the line a lost read of the same bucket
// logs, naming the session, so a session left without its repair or its filter in an outage still
// has its line in the log. Each case cuts the main connection and makes one read:
//   - repair-record: a consumer repair's read of the session's record (registeredTarget);
//   - filter-row: the filter step's read of the session's interest row (storedFilterStep);
//   - fence-reread: the fence's read of the row again after a write landed (fenceFilterWrite).
//
// Each case also checks that the read answered the loss, unsent (bus.ErrRequestLostWithConnection,
// bus.RequestUnsent), which its caller waits out with the lock let go.
//
// The control is storedFilterStep returning a read the bus refused unsent before its WARN line:
// the filter-row case finds no line, and fails.
func TestAReadTheBusRefusedUnsentLogsTheLineALostReadLogs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		line string
		read func(t *testing.T, ctx context.Context, rig *sessionConsumerRig, sessionID string) error
	}{
		{"repair-record", "listener could not read the record of a session whose consumer it is repairing",
			func(t *testing.T, ctx context.Context, rig *sessionConsumerRig, sessionID string) error {
				_, found, err := rig.deps.consumers.registeredTarget(ctx, rig.deps, sessionID, 0)
				if found != registeredReadFailed {
					t.Errorf("the repair's finding = %v, want registeredReadFailed", found)
				}
				return err
			}},
		{"filter-row", "session consumer filter left unchanged: the session's interests could not be read",
			func(t *testing.T, ctx context.Context, rig *sessionConsumerRig, sessionID string) error {
				_, outcome, err := rig.deps.consumers.storedFilterStep(ctx, rig.deps.registry, sessionID, "the test's write")
				if outcome != filterWriteNotMade {
					t.Errorf("the filter step's outcome = %v, want filterWriteNotMade", outcome)
				}
				return err
			}},
		{"fence-reread", "session consumer filter written and left unjudged: the interest row could not be read again",
			func(_ *testing.T, ctx context.Context, rig *sessionConsumerRig, sessionID string) error {
				// The write is the test's: it reads nothing, so the fence's read of the row again is
				// the one read the row makes.
				return fenceFilterWrite(ctx, rig.deps.consumers.logger, rig.deps.registry, sessionID, "the test's write",
					func() (uint64, filterWriteOutcome) { return 1, filterWriteLanded })
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, hold, client := mainHeldRig(t)
			sessionID := "ses_unsent_read_warn_" + strings.ReplaceAll(tc.name, "-", "_")
			cutMainConnection(t, hold, client)
			err := tc.read(t, bus.WithLockHeld(testwait.Context(t)), rig, sessionID)
			if !errors.Is(err, bus.ErrRequestLostWithConnection) || !bus.RequestUnsent(err) {
				t.Errorf("the read answered %v, want the loss, unsent, which its caller waits out with the lock let go", err)
			}
			logged := 0
			for _, line := range strings.Split(rig.harness.logs.String(), "\n") {
				if strings.Contains(line, tc.line) && strings.Contains(line, sessionID) {
					logged++
				}
			}
			if logged != 1 {
				t.Fatalf("the %s read logged %q for %s %d times on a read the bus refused unsent, want once:\n%s", tc.name, tc.line, sessionID, logged, rig.harness.logs.String())
			}
		})
	}
}
