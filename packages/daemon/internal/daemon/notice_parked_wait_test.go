package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestANoticeForAnArchitectWhoseLaunchIsParkedWaitsAtDebug(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		parked bool
		waited string
		level  string
	}{
		{"a launch the wake pacing parks", true, "the phase-finished notice of LEGION-1 waits for its architect's launch, which the wake pacing holds until", "DEBUG"},
		{"a released pod the row's wake brings back", false, "the phase-finished notice of LEGION-1 waits for the released pod of LEGION-1's architect to come back", "WARN"},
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
				clock := &heldClock{}
				sup.deps.Clock, sup.deps.WakePace = clock, parkedFor(clock, time.Hour)
			}
			token := mustClaimToken(t, "LEGION-1", claim.RoleArchitect)
			machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: supervise.StateSuspended,
				SuspendedBy: supervise.SuspendedByReleased, Session: "ses-architect", SessionFile: t.TempDir() + "/session.jsonl"}, "")
			if err != nil {
				t.Fatalf("create the released architect's claim: %v", err)
			}
			if tc.parked {
				if err := machine.Handle(ctx, supervise.RequestRuleResume{Claim: token, Reason: "a wake of the released architect"}); err != nil {
					t.Fatalf("resume the released architect: %v", err)
				}
				if held := machine.View(); held.State != supervise.StateLaunching || held.Locator != nil ||
					held.WakeWaiting == nil || held.WakeWaiting.Kind != supervise.WakeLaunch {
					t.Fatalf("the architect is %s recording %+v with wake %+v, want it launching with no process under the resume the pacing parked",
						held.State, held.Locator, held.WakeWaiting)
				}
			} else if err := trees.PutClaim(ctx, machine.Claim()); err != nil {
				t.Fatalf("record the released architect's claim: %v", err)
			}
			publisher := &holderPublisher{}
			publisher.setAbsent(notify.RoleTopicPrefix + string(token))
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
			if len(waits) != 1 || waits[0]["level"] != tc.level ||
				!strings.Contains(fmt.Sprint(waits[0]["error"]), tc.waited) {
				t.Fatalf("the notice logged %v at attempt %d, want one wait at %s, held for its architect and naming %q:\n%s",
					waits, waitWarnAttempts, tc.level, tc.waited, logs.String())
			}
			attempts, delivered := publisher.snapshot()
			kept := publisher.keptCopies()
			if attempts != 1 || len(kept) != 1 || len(delivered) != 0 {
				t.Fatalf("the waiting notice made %d publish attempts, kept %+v and delivered %+v; want one kept copy and no delivery", attempts, kept, delivered)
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
