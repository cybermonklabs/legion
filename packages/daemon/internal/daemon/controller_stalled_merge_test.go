package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stalledMergeLimit = 180 * time.Minute

// TestTheControllerSeesAnOverdueTaskMergeWithoutDeliveries: GitHub merges the own pull request of
// a task in merging, and neither GitHub's closed of it nor the push of its merge reaches the
// daemon, so the task stands in merging with its pull request open and nothing of it moves. The
// tick the daemon sends its project's controller names that task, its issue and its pull request
// at the first periodic wake past the limit, and at no wake before it (R40, R42). Two tasks on
// branches and pull requests of their own are named at neither wake: one whose merge GitHub's
// closed delivered, which left merging, and one GitHub merged with nothing delivered either, which
// entered merging 100 minutes after the first and so stands inside the limit at the second wake.
//
// The limit is hours, so the run moves the daemon's clock past it rather than waiting
// (stalledMergeClock), and each wake is the daemon's real tick, applied when the run sends it
// (overrides.controllerTicks).
func TestTheControllerSeesAnOverdueTaskMergeWithoutDeliveries(t *testing.T) {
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
	staleTask := r.mergedWithoutDelivery(doneByChecksPull, doneByChecksMergeCommit)
	settled := clock.Now()

	r.on(young)
	youngTask := r.mergedWithoutDelivery(doneByChecksGadgetsPull, doneByChecksGadgetsMerge)
	started, err := r.st.Pool().Exec(t.Context(), `update step_starts set started_at = $1
		where issue = $2 and task = $3 and role = 'merger' and run = 'open'`,
		settled.Add(100*time.Minute), young, youngTask)
	if err != nil || started.RowsAffected() != 1 {
		t.Fatalf("date %s's younger merger run: updated %d rows, error %v", young, started.RowsAffected(), err)
	}

	r.stillUndelivered(stale, doneByChecksPull, young, doneByChecksGadgetsPull, delivered)
	before := r.stalledMergeTick(ticks, clock, entered.Add(stalledMergeLimit-time.Minute))
	if len(before.StalledMerges) != 0 {
		t.Errorf("the tick a minute short of the limit after %s entered merging names %+v as stalled merges, want none: no entry has stood still for %s (tick notice %s)",
			stale, before.StalledMerges, stalledMergeLimit, before.payload)
	}

	r.stillUndelivered(stale, doneByChecksPull, young, doneByChecksGadgetsPull, delivered)
	past := r.stalledMergeTick(ticks, clock, settled.Add(stalledMergeLimit+time.Minute))
	want := stalledMergeEntry{Issue: stale, Task: staleTask, Repo: liveRepo, Number: doneByChecksPull}
	named := slices.IndexFunc(past.StalledMerges, func(entry stalledMergeEntry) bool {
		return entry.Issue == want.Issue && entry.Task == want.Task && strings.EqualFold(entry.Repo, want.Repo) && entry.Number == want.Number
	})
	if named < 0 {
		t.Errorf("the tick a minute past the limit after %s's merge entry last could move names no stalled merge of task %s, pull request %s#%d: GitHub merged it, neither its closed nor the push of its merge was delivered, the daemon still holds it open in merging, and the controller's periodic wake does not list it (stalled merges %+v; tick notice %s)",
			stale, staleTask, liveRepo, doneByChecksPull, past.StalledMerges, past.payload)
	}
	for _, entry := range past.StalledMerges {
		switch entry.Issue {
		case young:
			t.Errorf("the tick a minute past the stale entry's limit names %s's merge %+v, which entered merging 100 minutes after it and is inside the limit", young, entry)
		case delivered:
			t.Errorf("the tick a minute past the stale entry's limit names %s's merge %+v, whose closed GitHub delivered", delivered, entry)
		}
	}
	if len(past.StalledMerges) > 1 {
		t.Errorf("the tick a minute past the limit names %d stalled merges %+v, want the one of %s", len(past.StalledMerges), past.StalledMerges, stale)
	}
	if t.Failed() {
		return
	}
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
	corrected := r.stalledMergeTick(ticks, clock, settled.Add(stalledMergeLimit+101*time.Minute))
	if slices.ContainsFunc(corrected.StalledMerges, func(entry stalledMergeEntry) bool { return entry.Issue == young }) {
		t.Fatalf("the tick listed a pull request of the old repository after a correction: %+v", corrected.StalledMerges)
	}
}

type stalledMergeClock struct {
	stillClock
	ahead atomic.Int64
}

// Now is the wall clock moved ahead.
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

func (r *doneByChecksRig) mergedWithoutDelivery(number int, commit string) string {
	r.t.Helper()
	r.walkSignOff()
	r.taskOf(r.worker(claim.RoleMerger))
	r.standIn.merge(number, commit)
	r.t.Logf("GitHub merged pull request #%d of %s as %s; neither its closed nor its push reaches the daemon", number, r.key, commit)
	return r.openInMerging(r.key, number)
}

func (r *doneByChecksRig) openInMerging(issue string, number int) string {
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
			return task.ID
		}
	}
	t.Fatalf("the daemon's state serves no task of %s whose own pull request is #%d (tasks %+v)", issue, number, got.Tasks)
	return ""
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

type stalledMergeNotice struct {
	Kind          string              `json:"kind"`
	StalledMerges []stalledMergeEntry `json:"stalledMerges"`
	Slots         json.RawMessage     `json:"slots"`
	payload       string
}

type stalledMergeEntry struct {
	Issue  string `json:"issue"`
	Task   string `json:"task"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

func (r *doneByChecksRig) stalledMergeTick(ticks chan<- time.Time, clock *stalledMergeClock, at time.Time) stalledMergeNotice {
	t := r.t
	t.Helper()
	clock.moveTo(t, at)
	topic := notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))
	published, applied := len(r.publishedTicks(topic)), controllerTicks(t, r.st.Pool())
	ticks <- at
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon's record of the controller tick", func() bool {
		return controllerTicks(t, r.st.Pool()) > applied
	})
	var notices []stalledMergeNotice
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the tick's notice on the controller's role topic", func() bool {
		notices = r.publishedTicks(topic)
		return len(notices) > published
	})
	if len(notices) != published+1 {
		t.Fatalf("one controller tick published %d tick notices, want 1", len(notices)-published)
	}
	got := notices[published]
	if len(got.Slots) == 0 || string(got.Slots) == "null" {
		t.Fatalf("the tick notice carries no slots reading, so it is not the tick's lists that were read: %s", got.payload)
	}
	t.Logf("the tick at %s published its notice to %s: %s", at.UTC().Format(time.RFC3339Nano), topic, got.payload)
	return got
}

func (r *doneByChecksRig) publishedTicks(topic string) []stalledMergeNotice {
	r.t.Helper()
	var got []stalledMergeNotice
	for _, published := range r.notices.acceptedOn(topic) {
		var notice stalledMergeNotice
		if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
			r.t.Fatalf("decode the controller notice %q: %v", published.Payload, err)
		}
		if notice.Kind == string(record.TickNotice) {
			notice.payload = published.Payload
			got = append(got, notice)
		}
	}
	return got
}
