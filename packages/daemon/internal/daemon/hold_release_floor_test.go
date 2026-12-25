package daemon

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/streamfloor"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAHeldRootIsAdmittedWhileTheGitHubBacklogLiesBelowTheReadFloor stores a pull request event
// the GitHub consumer leaves waiting, waits two seconds and stores three messages no consumer
// reads, so a one-second read floor lies past the event, and holds a root for the Dispatch
// consumer to reach the stream's end. The GitHub consumer must read as not caught up because its
// waiting event lies below the floor, and the start read's wait for the GitHub backlog must end at
// its bound, naming the floor. The hold-release poll must still admit the root, from the Dispatch
// consumer's idle read at the floor. The control plants a Dispatch event the consumers leave
// waiting, above the floor: the poll reads the position, warns, and the root stays held.
func TestAHeldRootIsAdmittedWhileTheGitHubBacklogLiesBelowTheReadFloor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		plantedHold  bool
		wantReleased bool
	}{
		{name: "control: a Dispatch event waiting holds the root", plantedHold: true},
		{name: "nothing waits for the Dispatch consumer", wantReleased: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			pool := isolatedOutboxPool(t)
			js := workflowJetStream(t, workflowNATS(t))
			logged := &syncBuffer{}
			log := slog.New(slog.NewTextHandler(logged, nil))
			consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
				Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}, AckWait: time.Second, NakDelay: time.Millisecond, Logger: log,
				ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the held root's consumers"),
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the held root's consumers"),
				ReadFloor:                streamfloor.Bounds{Window: time.Second, Bytes: math.MaxUint64},
			})
			if err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			t.Cleanup(consumers.Close)
			publishTo := func(subject string) uint64 {
				t.Helper()
				ack, err := js.Publish(ctx, subject, []byte(`{}`))
				if err != nil {
					t.Fatalf("publish %s: %v", subject, err)
				}
				return ack.Sequence
			}
			event := publishTo("notifications.github.sjawhar.legion.pr.1")
			time.Sleep(2 * time.Second)
			for range 3 {
				publishTo("notifications.team.floor-filler")
			}
			through := publishTo("notifications.team.floor-filler")
			if row.plantedHold {
				through = publishTo("notifications.dispatch.issue.CAPTURE-3.issue.updated")
			}

			engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
			admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{
					Key: "LEGION-HELD", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "LEGION-HELD", Tree: "LEGION-HELD",
					Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
				})
			}); err != nil {
				t.Fatalf("seed the root: %v", err)
			}
			reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-HELD", ResolvedRepo: "sjawhar/legion", Title: "LEGION-HELD", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
			}, int64(through), intake.DispatchConsumerPosition{})
			drainFixtureRank(t, pool, admission, &outboxDispatch{}, engine, admission)
			if !admission.Held() {
				t.Fatalf("UNKNOWN: the root is not held for the Dispatch consumer to reach %d: the case's premise", through)
			}

			caught, err := consumers.GitHubCaughtUp(ctx, int64(through))
			if err != nil || caught.CaughtUp || !caught.BelowFloor || caught.Waiting != 1 {
				t.Fatalf("the GitHub consumer with its event at %d below the read floor reads %+v (%v), want not caught up, below the floor, 1 waiting", event, caught, err)
			}
			w := &workflowRuntime{
				pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
				dispatchProject: "CAPTURE", bootID: "test-boot", log: log, consumers: consumers,
				holdPollInterval: 20 * time.Millisecond, holdWarnAfter: 100 * time.Millisecond, holdWarnEvery: 100 * time.Millisecond,
				catchUpBound: 300 * time.Millisecond, catchUpEvery: 10 * time.Millisecond,
			}
			began := time.Now()
			if w.awaitGitHubBacklog(ctx) {
				t.Fatalf("the start read's wait for the GitHub backlog answered caught up, want its bound to pass")
			}
			if waited := time.Since(began); waited < w.catchUpBound {
				t.Fatalf("the start read's wait for the GitHub backlog ended after %s, before its bound %s", waited, w.catchUpBound)
			}
			if line := logLineOf(logged.String(), "the GitHub backlog was not caught up; reading anyway"); !strings.Contains(line, "below_read_floor=true") {
				t.Fatalf("the start read logged %q, want its wait's end naming the read floor", line)
			}

			polled, cancel := context.WithCancel(ctx)
			defer cancel()
			done := make(chan struct{})
			go func() { w.pollHoldRelease(polled); close(done) }()
			released := within(3*time.Second, func() bool { return !admission.Held() })
			cancel()
			testwait.Receive(t, "the hold-release poll to return after its cancel", done)
			if released != row.wantReleased {
				t.Fatalf("the hold released within 3 s: %t, want %t", released, row.wantReleased)
			}
			if row.plantedHold && !strings.Contains(logged.String(), "admission: a hold has not released") {
				t.Fatalf("UNKNOWN: the poll logged no warning of the hold, so it may not have read the position at all:\n%s", logged.String())
			}
		})
	}
}

func logLineOf(text, holds string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, holds) {
			return line
		}
	}
	return ""
}
