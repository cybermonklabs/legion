package daemon

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func holdPollRig(t *testing.T, reader *failingPositionReader) (w *workflowRuntime, hold func(seq, target int64)) {
	t.Helper()
	return holdPollRigLogging(t, slog.NewTextHandler(io.Discard, nil))
}

func holdPollRigLogging(t *testing.T, lines slog.Handler) (w *workflowRuntime, hold func(seq, target int64)) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	log := slog.New(lines)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(record.NewStore(), engine, 1, "CAPTURE", log)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(context.Background(), tx, record.NewStore(), record.Issue{
			Key: "LEGION-EDGE", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Project: "CAPTURE", Title: "edge", Tree: "LEGION-EDGE", Phase: phase.Admitted,
			Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		})

	}); err != nil {
		t.Fatalf("seed root: %v", err)
	}
	hold = func(seq, target int64) {
		t.Helper()
		reconcileAdmission(t, pool, admission, []dispatch.IssueSummary{
			{Key: "LEGION-EDGE", ResolvedRepo: "sjawhar/legion", Title: "edge", Status: "todo", Rank: "A", HandedOver: true, LastSeq: seq},
		}, intake.BarrierAt(heldSource, target), intake.DispatchConsumerPosition{})
		if !admission.Held() {
			t.Fatalf("Held() = false after a listing at sequence %d behind the stream, want it held", seq)
		}
	}
	w = &workflowRuntime{
		pool: pool, admission: admission, handlers: []intake.Handler{engine, admission},
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, holdPollInterval: 10 * time.Millisecond,
	}
	return w, hold
}

func TestPollHoldReleaseReleasesASecondHoldTheSamePositionReaches(t *testing.T) {
	t.Parallel()
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true, Source: heldSource}}
	w, hold := holdPollRig(t, reader)
	pool, admission := w.pool, w.admission
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	hold(2, 5)
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	testwait.Eventually(t, "the first hold released", func() bool { return !admission.Held() })
	testwait.Eventually(t, "the poll's closing pass after the first release", func() bool {
		var closed bool
		if err := pool.QueryRow(context.Background(), `select exists(select 1 from processed_events
			where source = 'dispatch' and event_id like 'dispatch-position:CAPTURE:test-boot:closing:%')`).Scan(&closed); err != nil {
			t.Fatalf("read the poll's closing pass: %v", err)
		}
		return closed
	})

	release := reader.park()
	hold(3, 5)
	release()
	testwait.Eventually(t, "the second hold released by the same position", func() bool { return !admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}

func TestPollHoldReleaseUsesOnlyAcknowledgementsForAReplacementHoldBegunDuringARead(t *testing.T) {
	t.Parallel()
	const replacementTarget = 6
	for _, tc := range []struct {
		name     string
		position intake.DispatchConsumerPosition
		held     bool
	}{
		{name: "idle", position: intake.DispatchConsumerPosition{AckFloorStream: 4, Idle: true}, held: true},
		{name: "busy lanes beside idle lanes", position: intake.DispatchConsumerPosition{AckFloorStream: 4, CoveredThrough: 6}, held: true},
		{name: "sufficient acknowledgement", position: intake.DispatchConsumerPosition{AckFloorStream: 6, CoveredThrough: 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.position.Source = heldSource
			reader := &failingPositionReader{position: tc.position}
			w, hold := holdPollRig(t, reader)
			reads := func() int {
				reader.mu.Lock()
				defer reader.mu.Unlock()
				return reader.calls
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan struct{})
			hold(2, 5)
			original, _ := w.admission.HoldBarrier()
			first := reader.park()
			go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
			testwait.Eventually(t, "the first read begun", func() bool { return reads() == 1 })
			hold(3, replacementTarget)
			replacement, target := w.admission.HoldBarrier()
			if replacement == original || target != intake.BarrierAt(heldSource, replacementTarget) {
				t.Fatalf("replacement hold = (%d, %s), want a new version at target %d", replacement, target, replacementTarget)
			}
			second := reader.park()
			first()
			testwait.Eventually(t, "the first position applied", func() bool {
				return reads() == 2 || !w.admission.Held()
			})
			if held := w.admission.Held(); held != tc.held {
				t.Fatalf("after position %+v for the replaced hold, Held() = %t, want %t", tc.position, held, tc.held)
			}
			second()
			testwait.Eventually(t, "the hold released", func() bool { return !w.admission.Held() })
			cancel()
			testwait.Receive(t, "the hold-release poll to return after its cancel", done)
		})
	}
}

type atLine struct {
	slog.Handler
	message string
	run     func()
}

func (a atLine) Handle(_ context.Context, line slog.Record) error {
	if line.Message == a.message {
		a.run()
	}
	return nil
}

func TestAHeldIssueThatAnEventChangesDuringItsReleaseIsReleasedAtALaterPoll(t *testing.T) {
	t.Parallel()
	const key = "LEGION-SPARE"
	reader := &failingPositionReader{position: intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true, Source: heldSource}}
	var w *workflowRuntime
	changed := make(chan error, 1)
	change := sync.OnceFunc(func() {
		_, err := intake.ApplyFact(context.Background(), w.pool, "dispatch", "dispatch-9", intake.DispatchIssue{
			Key: key, Seq: 3, Type: "issue.updated", Status: "backlog", Title: "spare, renamed", Rank: "B", ResolvedRepo: "sjawhar/legion",
		}, w.handlers...)
		if err == nil && !w.admission.Held() {
			err = errors.New("the event left nothing held")
		}
		changed <- err
	})
	w, _ = holdPollRigLogging(t, atLine{slog.NewTextHandler(io.Discard, nil), "admission: the Dispatch consumer has caught up; releasing held roots", change})
	reconcileAdmission(t, w.pool, w.admission, []dispatch.IssueSummary{
		{Key: key, ResolvedRepo: "sjawhar/legion", Title: "spare", Status: "backlog", Rank: "B", LastSeq: 2},
	}, intake.BarrierAt(heldSource, 5), intake.DispatchConsumerPosition{})
	if !w.admission.Held() {
		t.Fatal("the listing of an issue that the daemon has not recorded is not held behind the stream")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { w.pollHoldReleaseWith(ctx, reader); close(done) }()
	if err := testwait.Receive(t, "the event between the release's commit and the end of its holds", changed); err != nil {
		t.Fatalf("UNKNOWN: the event did not change the held issue: %v", err)
	}
	testwait.Eventually(t, "the changed issue to be released at the same position", func() bool { return !w.admission.Held() })
	cancel()
	testwait.Receive(t, "the hold-release poll to return after its cancel", done)
}
