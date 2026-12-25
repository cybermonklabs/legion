package daemon

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stalledMergeLimit = 180 * time.Minute

func TestAReconcileTickLeavesUndeliveredMergesForTheMergerToReport(t *testing.T) {
	t.Parallel()
	clock := &stalledMergeClock{}
	ticks := make(chan time.Time)
	tune := func(o *overrides) { o.clock, o.controllerTicks, o.outboxSweep = clock, ticks, doneByChecksOutboxSweep }
	r := newDoneByChecksRigWith(t, doneByChecksOptions{tune: tune, issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
		{title: "Gadgets publish a changelog", verification: doneByChecksVerification, number: doneByChecksGadgetsPull, head: doneByChecksGadgetsHead},
		{title: "Sprockets rotate under load", verification: doneByChecksVerification, number: doneByChecksSprocketPull, head: doneByChecksSprocketHead},
	}})
	stale, young, delivered := r.issues[0].key, r.issues[1].key, r.issues[2].key
	followOutbox(t, r.st.Pool(), clock)
	recordOutboxWrites(t, r.st.Pool())

	r.on(delivered)
	r.walkToMerging(doneByChecksSprocketPull, doneByChecksSprocketHead)
	r.mergeAndComplete(doneByChecksSprocketPull, doneByChecksSprocketMerge)
	r.awaitIssue(delivered, "its delivered merge", inVerifying)

	r.on(young)
	r.walkToReview(doneByChecksGadgetsHead)
	r.walkReview(doneByChecksGadgetsPull, doneByChecksGadgetsHead)

	r.on(stale)
	r.walkToReview(stepRecordsHead)
	r.walkReview(doneByChecksPull, stepRecordsHead)
	entered := clock.Now()
	r.mergedWithoutDelivery(doneByChecksPull, doneByChecksMergeCommit)
	settled := clock.Now()

	r.on(young)
	r.mergedWithoutDelivery(doneByChecksGadgetsPull, doneByChecksGadgetsMerge)

	r.stillUndelivered(stale, doneByChecksPull, young, doneByChecksGadgetsPull, delivered)
	r.tickWithoutMergeWake(ticks, clock, entered.Add(stalledMergeLimit-time.Minute))
	r.stillUndelivered(stale, doneByChecksPull, young, doneByChecksGadgetsPull, delivered)
	r.tickWithoutMergeWake(ticks, clock, settled.Add(stalledMergeLimit+time.Minute))
	r.stillUndelivered(stale, doneByChecksPull, young, doneByChecksGadgetsPull, delivered)
	r.on(stale)
	status, body := postMergeReport(r, r.worker(claim.RoleMerger), doneByChecksPull, doneByChecksMergeCommit)
	if got := r.d.state().Issues[stale]; status != http.StatusOK || got.Phase == phase.Merging {
		t.Fatalf("after the tick, the merger's confirmed report answered %d %s and left %s in %s", status, body, stale, got.Phase)
	}

	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		corrected, err := r.records.CorrectIssueRepository(ctx, tx, young, "acme/replacement", "main", "acme/replacement", clock.Now())
		if err == nil && !corrected {
			t.Error("the repository correction did not update the younger issue")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.tickWithoutMergeWake(ticks, clock, settled.Add(stalledMergeLimit+101*time.Minute))
	if got := r.d.state().Issues[young]; got.Repo != "acme/replacement" || got.RepoBefore != liveRepo {
		t.Fatalf("after the repository correction %s reports repository %q, previously %q; want acme/replacement, previously %s",
			young, got.Repo, got.RepoBefore, liveRepo)
	}
}

type stalledMergeClock struct {
	stillClock
	ahead atomic.Int64
}

func (c *stalledMergeClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

func (c *stalledMergeClock) moveTo(t *testing.T, at time.Time) {
	t.Helper()
	if now := c.Now(); !at.After(now) {
		t.Fatalf("the daemon's clock already reads %s; the run moves it forward only, so not to %s",
			now.UTC().Format(time.RFC3339Nano), at.UTC().Format(time.RFC3339Nano))
	}
	c.ahead.Store(int64(time.Until(at)))
	t.Logf("the daemon's clock reads %s, %s ahead of the wall clock", at.UTC().Format(time.RFC3339Nano),
		time.Duration(c.ahead.Load()).Round(time.Second))
}

func followOutbox(t *testing.T, pool *store.Pool, clock *stalledMergeClock) {
	t.Helper()
	ctx := t.Context()
	stopped := make(chan struct{})
	t.Cleanup(func() { <-stopped })
	go func() {
		defer close(stopped)
		each := time.NewTicker(100 * time.Millisecond)
		defer each.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-each.C:
			}
			if _, err := pool.Exec(ctx, `update outbox set next_at = now()
				where attempts = 0 and lease_token = '' and next_at > now() and next_at <= $1`, clock.Now()); err != nil {
				if ctx.Err() == nil {
					t.Errorf("bring due the outbox rows queued for a moment the daemon's clock has passed: %v", err)
				}
				return
			}
		}
	}()
}

func (r *doneByChecksRig) mergedWithoutDelivery(number int, commit string) {
	r.t.Helper()
	r.walkSignOff()
	r.taskOf(r.worker(claim.RoleMerger))
	r.standIn.merge(number, commit)
	r.t.Logf("GitHub merged pull request #%d of %s as %s; neither its closed nor its push reaches the daemon", number, r.key, commit)
	r.openInMerging(r.key, number)
}

func (r *doneByChecksRig) openInMerging(issue string, number int) {
	t := r.t
	t.Helper()
	got := r.d.state().Issues[issue]
	if got.Phase != phase.Merging {
		t.Fatalf("%s stands in %s with pull request %+v, want merging: GitHub merged #%d and the daemon was told nothing of it", issue, got.Phase, got.PullRequest, number)
	}
	for _, task := range got.Tasks {
		if pr := task.PullRequest; pr != nil && pr.Number == number {
			if pr.State != string(record.PullRequestOpen) {
				t.Fatalf("%s's task %s holds pull request #%d %s, want open: GitHub merged it and the daemon was told nothing of it", issue, task.ID, number, pr.State)
			}
			return
		}
	}
	t.Fatalf("the daemon's state serves no task of %s whose own pull request is #%d (tasks %+v)", issue, number, got.Tasks)
}

func (r *doneByChecksRig) stillUndelivered(stale string, staleNumber int, young string, youngNumber int, delivered string) {
	t := r.t
	t.Helper()
	r.openInMerging(stale, staleNumber)
	r.openInMerging(young, youngNumber)
	if got := r.d.state().Issues[delivered]; got.Phase == phase.Merging {
		t.Fatalf("%s stands in merging, want it out of merging since its delivered merge", delivered)
	}
}

func (r *doneByChecksRig) tickWithoutMergeWake(ticks chan<- time.Time, clock *stalledMergeClock, at time.Time) {
	t := r.t
	t.Helper()
	clock.moveTo(t, at)
	pool := r.st.Pool()
	applied := controllerTicks(t, pool)
	select {
	case ticks <- at:
	case <-t.Context().Done():
		t.Fatal("the daemon did not take its reconciliation tick")
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon's record of the reconciliation tick", func() bool {
		return controllerTicks(t, pool) > applied
	})
	var wakes int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox_written where kind = 'controller_notice'
		and payload->>'kind' = 'tick'`).Scan(&wakes); err != nil || wakes != 0 {
		t.Fatalf("after reconciling at %s: %d controller tick wakes written, %v; want none", at, wakes, err)
	}
}
