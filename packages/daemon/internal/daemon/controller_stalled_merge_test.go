package daemon

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const stalledMergeLimit = 180 * time.Minute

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
