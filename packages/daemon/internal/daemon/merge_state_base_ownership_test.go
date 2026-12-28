package daemon

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestASupersededBaseLeaseKeepsTheBackgroundRead(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadUpdatedAt = captureHeadUpdated })
	var queries atomic.Int32
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			http.NotFound(w, r)
			return
		}
		node := batchNode(86, "head-86", "MERGEABLE", "BLOCKED")
		node["baseRefName"] = "release"
		if queries.Add(1) == 1 {
			node = batchNode(86, "head-elsewhere", "UNKNOWN", "UNKNOWN")
			node["baseRefName"] = "release"
			node["updatedAt"] = captureHeadUpdated.Add(-time.Minute)
		}
		_, _ = w.Write([]byte(batchAnswer(t, []int{86}, node)))
	}})
	w := readRuntime(pool, api, quietLogger())
	at := time.Now().UTC().Truncate(time.Microsecond).Add(time.Minute)
	clock := clocktest.New(at)
	w.mergeStateClock = clock
	row, work := claimBaseReviewRead(t, ctx, w)
	requests, err := w.queueDurableBaseBatch(ctx, row, work)
	if err != nil || len(requests) != 1 {
		t.Fatalf("queue the leased target: %d requests, error %v, want one", len(requests), err)
	}
	pull := requests[0].pull
	key, _ := w.heldUnder(pull)
	w.readBase(ctx, key)
	key, asked := w.heldUnder(pull)
	incompleteAt := at.Add(time.Second)
	applyFact(t, pool, "github", "competing-incomplete-observation", intake.PullRequestMergeability{
		Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "head-86",
		Mergeable: record.MergeabilityUnknown, MergeState: record.MergeStateUnknown, ReadAt: incompleteAt,
	}, w.handlers...)
	pr := *recordedPull(t, pool, "CAPTURE-1")
	if !pr.StateReadAt.Equal(incompleteAt) || !pr.StateReadAt.After(pr.MergeReadFence) || pr.MergeState != record.MergeStateUnknown {
		t.Fatalf("the newer incomplete observation did not apply beyond the unchanged fence: %+v", pr)
	}
	w.followOnBase(pr)
	if held, latest := w.heldUnder(pull); held != key || latest != asked || key == "" {
		t.Fatalf("the follow request replaced the active read: held by %q at %d, want %q at %d", held, latest, key, asked)
	}
	w.readBase(ctx, key)
	var outcome string
	if err := pool.QueryRow(ctx, `select outcome from base_merge_read_outcomes where outbox_id = $1`, row.ID).Scan(&outcome); err != nil || outcome != "superseded" {
		t.Fatalf("the older answer stored %q, error %v, want superseded", outcome, err)
	}
	if err := waitBaseFirstReads(ctx, requests); err != nil {
		t.Fatalf("complete the superseded leased read: %v", err)
	}
	if held, _ := w.heldUnder(pull); held != key {
		t.Fatalf("the superseded lease discarded the independent follow: held by %q, want %q", held, key)
	}
	clock.Set(incompleteAt.Add(time.Second))
	w.readBase(ctx, key)
	pr = *recordedPull(t, pool, "CAPTURE-1")
	if got := queries.Load(); got != 3 || pr.Base != "release" || pr.MergeState != record.MergeStateBlocked {
		t.Fatalf("GitHub was read %d times, base %s and state %s, want three reads and a blocked pull on release", got, pr.Base, pr.MergeState)
	}
}

func TestALateFailureCannotExhaustALeaseHeldByANewerAsk(t *testing.T) {
	t.Parallel()
	w, repo, first, reading := retargetedBaseForHandoffTest()
	first.failures = mergeStateLadderReads - 1
	w.queueBaseReads(repo, "main", []baseRequest{{pull: reading.pull, head: "head-new"}}, false)
	key, asked := w.heldUnder(reading.pull)
	if key != baseReadKey(repo, "release") || asked == reading.owed.asked {
		t.Fatalf("a newer ask did not preserve the lease on release: %q at ask %d", key, asked)
	}
	if _, retry := w.failBaseFirstReads(key, reading.pull, reading.owed, errors.New("a late error from the old ask")); retry {
		t.Fatal("the older ask was allowed to reschedule the new one")
	}
	select {
	case <-first.done:
		t.Fatal("a late failure exhausted the newer ask's first read")
	default:
	}
	if first.failures != mergeStateLadderReads-1 {
		t.Fatalf("the old ask used another attempt from the new ask: %d failures", first.failures)
	}
}

func TestARetargetedLeaseReadsTheNewHeadAfterTheClimb(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	seedOnMain(t, pool, "CAPTURE-1", 86, phase.Testing, "testing", "U")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/graphql" {
			t.Errorf("unexpected GitHub request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		node := batchNode(86, "head-new", "MERGEABLE", "BLOCKED")
		node["baseRefName"] = "release"
		_, _ = w.Write([]byte(batchAnswer(t, []int{86}, node)))
	}})
	w := readRuntime(pool, api, quietLogger())
	row, work := claimBaseReviewRead(t, ctx, w)
	requests, err := w.queueDurableBaseBatch(ctx, row, work)
	if err != nil || len(requests) != 1 {
		t.Fatalf("queue the leased target: %d requests, error %v, want one", len(requests), err)
	}
	pull := requests[0].pull
	key, _ := w.heldUnder(pull)
	place := w.baseReads[key].owed[pull]
	place.climb, place.head = false, "head-86"
	pr := *recordedPull(t, pool, "CAPTURE-1")
	w.moveBase(key, baseReading{pull: pull, pr: pr}, place, w.baseReads[key].repo, "release")
	recordCapture(t, pool, func(pr *record.PullRequest) { pr.HeadSHA = "head-new" })
	key, _ = w.heldUnder(pull)
	w.readBase(ctx, key)
	pr = *recordedPull(t, pool, "CAPTURE-1")
	if pr.Base != "release" || pr.HeadSHA != "head-new" || !pr.StateReadAt.After(pr.MergeReadFence) {
		t.Fatalf("the unfinished lease did not read the new head after the climb: %+v", pr)
	}
	if err := waitBaseFirstReads(ctx, requests); err != nil {
		t.Fatalf("complete the leased read of the new head: %v", err)
	}
}
