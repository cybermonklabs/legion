package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A notice for an architect whose launch the wake pacing parks waits for that launch on the
// launch's routine wait (parkedWait), held for its architect (errNoticeWaits), and settle logs its
// attempt at waitWarnAttempts at Debug, as it logs every attempt of a routine wait after the first:
// the notice's wait is routine exactly when its delivery's launch wait is (deliveryLaunchOf,
// wait.OnlyRoutine). Over a wave the park can hold the launch for an hour and more, the row tried
// again at most parkedWakeBound apart all that time, and nobody has to act on it: the launch's
// turn ends it. The row is due at that bound, the moment the wait names (wait.UntilAt).
//
// The negative control is the notice's wait as the plain wrap of errNoticeWaits and the wake's
// wait, with no mark of its own: the parked launch's attempt is then logged at Warn.
func TestANoticeForAnArchitectWhoseLaunchIsParkedWaitsAtDebug(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// parked is whether the wake pacing holds the architect's launch, a start of the queued
		// claim having launched it on the session it kept.
		parked bool
		// waited is the wait the row's error names, with %s for the architect's claim token: the
		// notice's row waits for that claim's launch (deliverNotice).
		waited string
		level  string
	}{
		{"a launch the wake pacing parks", true, "waits for %s's launch, which the wake pacing holds until", "DEBUG"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			trees := outboxTreeStore(t, pool, "LEGION-1")
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if tc.parked {
				// A machine takes its deps where it is built, so the clock and the pacing go in
				// before the claim is created. The pacing lets the launch out an hour ahead
				// (parkedFor), and the clock fires no timer the test does not fire (heldClock).
				clock := &heldClock{}
				sup.deps.Clock, sup.deps.WakePace = clock, parkedFor(clock, time.Hour)
			}
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			waited := fmt.Sprintf(tc.waited, token)
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateQueued, Session: "ses-architect", SessionFile: t.TempDir() + "/session.jsonl"}, "")
			if err != nil {
				t.Fatalf("create the architect's queued claim: %v", err)
			}
			if tc.parked {
				if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil && !wait.OnlyRoutine(err) {
					t.Fatalf("start the architect's queued claim: %v", err)
				}
				if held := machine.View(); held.State != supervise.StateLaunching || held.Locator != nil ||
					held.WakeWaiting == nil || held.WakeWaiting.Kind != supervise.WakeLaunch {
					t.Fatalf("the architect is %s recording %+v with wake %+v, want it launching with no process under the resume the pacing parked",
						held.State, held.Locator, held.WakeWaiting)
				}
			}
			publisher := &holderPublisher{}
			logs := &syncBuffer{}
			now := time.Now().UTC()
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees, notices: publisher,
				project: "legion", now: func() time.Time { return now },
				log: slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, now))
			if _, err := pool.Exec(ctx, "update outbox set attempts = $1 where kind = $2", waitWarnAttempts, string(record.OutboxKindNotice)); err != nil {
				t.Fatalf("age the notice row to attempt %d: %v", waitWarnAttempts, err)
			}

			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			waits := linesOf(t, logs, "outbox row waits")
			if len(waits) != 1 || waits[0]["level"] != tc.level || !strings.Contains(fmt.Sprint(waits[0]["error"]), errNoticeWaits.Error()) ||
				!strings.Contains(fmt.Sprint(waits[0]["error"]), waited) {
				t.Fatalf("the notice logged %v at attempt %d, want one wait at %s, held for its architect and naming %q:\n%s",
					waits, waitWarnAttempts, tc.level, waited, logs.String())
			}
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("the waiting notice published %d times, want none", attempts)
			}
			row, present := readHeldRow(t, pool, "LEGION-1")
			if !present || row.attempts != waitWarnAttempts+1 {
				t.Fatalf("after the run the notice row is present=%t with %s, want it kept to run again after %d attempts", present, row, waitWarnAttempts+1)
			}
			if due := now.Add(parkedWakeBound).Truncate(time.Microsecond); tc.parked && !row.nextAt.Equal(due) {
				t.Fatalf("the parked notice row is due at %s, want %s, parkedWakeBound on, the moment its wait names", row.nextAt, due)
			}
		})
	}
}
