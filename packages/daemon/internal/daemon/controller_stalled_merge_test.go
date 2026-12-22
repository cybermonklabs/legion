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

// stalledMergeLimit is how long an entry of GitHub's merge queue may stand without moving before
// the project's controller is told of it at the daemon's periodic wake: the 180 minutes the spec's
// builder's choices give that wait of the controller's list (R40, R42).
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
	// The rows the daemon queues for a moment of its moved clock are brought due by SQL
	// (followOutbox), and the outbox's sweep runs them.
	tune := func(o *overrides) { o.clock, o.controllerTicks, o.outboxSweep = clock, ticks, doneByChecksOutboxSweep }
	r := newDoneByChecksRigWith(t, doneByChecksOptions{tune: tune, issues: []doneByChecksIssueSpec{
		{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
		{title: "Gadgets publish a changelog", verification: doneByChecksVerification, number: doneByChecksGadgetsPull, head: doneByChecksGadgetsHead},
		{title: "Sprockets rotate under load", verification: doneByChecksVerification, number: doneByChecksSprocketPull, head: doneByChecksSprocketHead},
	}})
	stale, young, delivered := r.issues[0].key, r.issues[1].key, r.issues[2].key
	followOutbox(t, r.st.Pool(), clock)

	// The delivered control merges before the stale task enters merging, so at the second wake its
	// entry is past the limit too, and only its delivered merge can keep it off the list.
	r.on(delivered)
	r.walkToMerging(doneByChecksSprocketPull, doneByChecksSprocketHead)
	// Its merger completes after the merge and ends its turn, as a merger does, so no claim of
	// the control waits on a registration once the clock moves.
	r.mergeAndComplete(doneByChecksSprocketPull, doneByChecksSprocketMerge)
	r.awaitIssue(delivered, "its delivered merge", inVerifying)

	// The young control's work is done on the wall clock; only its entry into merging waits for
	// the moved clock.
	r.on(young)
	r.walkToReview(doneByChecksGadgetsHead)
	r.walkReview(doneByChecksGadgetsPull, doneByChecksGadgetsHead)

	r.on(stale)
	r.walkToReview(stepRecordsHead)
	r.walkReview(doneByChecksPull, stepRecordsHead)
	// Nothing of the stale task can move before its owner's sign-off moves it into merging, so
	// a wake a minute short of the limit after this moment is inside the limit, however the
	// daemon dates the entry's last move.
	entered := clock.Now()
	staleTask := r.mergedWithoutDelivery(doneByChecksPull, doneByChecksMergeCommit)
	settled := clock.Now()

	r.on(young)
	youngTask := r.mergedWithoutDelivery(doneByChecksGadgetsPull, doneByChecksGadgetsMerge)
	// Date the younger run without moving the clock that delivers the merger's task.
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

// stalledMergeClock is the daemon's clock, ahead of the wall clock by ahead, so a run reaches a
// limit of hours without waiting for it. Its timers are stillClock's, which never fire, as the
// timers of the rig's own runtime are.
type stalledMergeClock struct {
	stillClock
	ahead atomic.Int64
}

// Now is the wall clock moved ahead.
func (c *stalledMergeClock) Now() time.Time { return time.Now().Add(time.Duration(c.ahead.Load())) }

// moveTo makes the clock read at from now on. The daemon orders what it records by this clock, so
// it moves forward only.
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

// followOutbox brings due, every tenth of a second until the test ends, each unleased first attempt
// of an outbox row queued for a moment clock has passed: the outbox takes its rows by the
// database's clock, which the run does not move, so without this a row the daemon queued at its
// moved clock would wait as long as the clock was moved.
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

// mergedWithoutDelivery is the owner's sign-off that moves the walk's issue into merging, its
// merger at work on its task, and GitHub's merge of pull request number as commit, of which the
// daemon is told nothing: no closed, and no push of the merge to main. It answers the task whose
// own pull request number is, which the daemon still holds open in merging.
func (r *doneByChecksRig) mergedWithoutDelivery(number int, commit string) string {
	r.t.Helper()
	r.walkSignOff()
	r.taskOf(r.worker(claim.RoleMerger))
	r.standIn.merge(number, commit)
	r.t.Logf("GitHub merged pull request #%d of %s as %s; neither its closed nor its push reaches the daemon", number, r.key, commit)
	return r.openInMerging(r.key, number)
}

// openInMerging is the task of issue whose own pull request number the daemon's state serves open,
// with issue in merging. It fails the test where the state serves anything else: a daemon that
// learned the merge another way has no stalled merge to list.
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

// stillUndelivered fails the test unless the daemon still holds each of the two undelivered merges
// open in merging and the delivered control out of merging, the standing each wake judges.
func (r *doneByChecksRig) stillUndelivered(stale string, staleNumber int, young string, youngNumber int, delivered string) {
	t := r.t
	t.Helper()
	r.openInMerging(stale, staleNumber)
	r.openInMerging(young, youngNumber)
	if got := r.d.state().Issues[delivered]; got.Phase == phase.Merging {
		t.Fatalf("%s stands in merging, want it out of merging since its delivered merge", delivered)
	}
}

// stalledMergeNotice is a tick notice as the controller's role topic carries it: its kind, the
// stalled merges it names, and the slots reading every tick carries, which shows the payload read
// is a tick's lists. payload is the notice as published.
type stalledMergeNotice struct {
	Kind          string              `json:"kind"`
	StalledMerges []stalledMergeEntry `json:"stalledMerges"`
	Slots         json.RawMessage     `json:"slots"`
	payload       string
}

// stalledMergeEntry is one stalled merge a tick names: the issue, the task, and the task's own pull
// request by its repository and number.
type stalledMergeEntry struct {
	Issue  string `json:"issue"`
	Task   string `json:"task"`
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

// stalledMergeTick moves the daemon's clock to at, has the daemon apply one controller tick there,
// and answers the tick notice that tick published on the project's controller's role topic, once
// the daemon's processed_events holds the tick and the listener holds its notice.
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

// publishedTicks is every tick notice the daemon published on topic, in the order the listener
// took them.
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
