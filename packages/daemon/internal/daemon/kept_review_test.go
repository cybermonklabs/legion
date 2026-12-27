package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func keptFactsRuntimeLogging(pool *store.Pool, api string, renames ghrepo.Renames, log *slog.Logger) *workflowRuntime {
	w := reviewReadRuntime(pool, api)
	w.repositories = newRepositories("CAPTURE", renames)
	cfg := config.Config{Project: "CAPTURE", Gates: config.Gates{Design: config.DesignGateRootIssues.Steps()}, RepositoryRenames: renames, AdmissionCap: 1,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	engineCfg := engineConfig(cfg, reviewReadApp, nil)
	engineCfg.Repositories = testRepositories
	w.engine, w.admission, w.handlers = composeWorkflow(record.NewStore(), cfg, engineCfg, workflowtest.Core, time.Now, log)
	return w
}

// forgetCapturePullRequest deletes CAPTURE-1's pull request 86, as a clear takes a row: the daemon
// then records no pull request of that number.
func forgetCapturePullRequest(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `delete from pull_requests where lower(repo) = 'acme/widgets' and number = 86`); err != nil {
		t.Fatalf("forget CAPTURE-1's pull request: %v", err)
	}
}

func replayGitHubReadStandIn(t *testing.T) string {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			_, _ = w.Write([]byte(`{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"` + captureHead +
				`"},"mergeable":true,"mergeable_state":"clean"}`))
		case "/repos/acme/widgets/pulls/86/reviews":
			_, _ = w.Write([]byte(`[]`))
		case "/repos/acme/widgets/rules/branches/main":
			_, _ = w.Write([]byte(`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"pr-checks-result"}]}}]`))
		case "/repos/acme/widgets/branches/main":
			_, _ = w.Write([]byte(`{"name":"main","protected":false}`))
		default:
			http.NotFound(w, r)
		}
	}}).URL
}

// keptStream is the creation time of the stream every kept fact of these tests is on.
var keptStream = time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)

<<<<<<< HEAD
||||||| merged common ancestors
// A review kept while a recorder makes its reads, after it read the kept reviews and before its
// transaction, is one that transaction cannot apply: the transaction rolls back, writing nothing,
// and the recorder reads the kept reviews again. In the run late-once, a review is kept in the
// first attempt's window only, and the second attempt records the pull request with both reviews
// applied. In the run late-every-time, a review is kept in every attempt's window: past the local
// attempts the recorder fails with a retryable error (a RetryLater that is Waiting, which a consumer
// naks and records as no failure), #86 is not recorded and every review stays kept; the recorder's
// retry, with no review coming in its window, records #86 and applies them all, the last one
// deciding the round.
//
// Control: let the recorder commit what it read before its transaction (apply a kept review its
// reads did not resolve as it was kept, or skip it), and late-every-time records #86 on its first
// run: the test finds the recording with no error where it wants none, or a review lost.
func TestAReviewKeptAfterARecordersReadsIsIncludedOnItsRetry(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	for _, tc := range []struct {
		name  string
		every bool
	}{
		{name: "late-once"},
		{name: "late-every-time", every: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			forgetCapturePullRequest(t, pool)
			var reads, writerReads atomic.Int64
			w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
			if err := keepAt(w, 10, keptReviewOf(101, "commented", 0)); err != nil {
				t.Fatalf("keep the first review: %v", err)
			}
			var planting atomic.Bool
			planting.Store(true)
			var attempts []int
			var plantErrs []error
			next := int64(102)
			restore := intake.UseTestHooks(intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, attempt int) {
				if _, opened := fact.(intake.PullRequestOpened); !opened {
					return
				}
				attempts = append(attempts, attempt)
				if !planting.Load() || (!tc.every && attempt > 1) {
					return
				}
				plantErrs = append(plantErrs, keepAt(w, uint64(next-80), keptReviewOf(next, "approved", int(next-100))))
				next++
			}})
			defer restore()
			at := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 11}, time.Now())
			_, err := intake.ApplyFact(at, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...)
			for i, planted := range plantErrs {
				if planted != nil {
					t.Fatalf("the review planted in window %d was not kept: %v", i+1, planted)
				}
			}
			if !tc.every {
				if err != nil {
					t.Fatalf("the recorder with a review kept in its first window: %v, want it recorded on its second attempt", err)
				}
				if want := []int{1, 2}; !slices.Equal(attempts, want) {
					t.Fatalf("the recorder ran attempts %v, want %v", attempts, want)
				}
			} else {
				var later *intake.RetryLater
				if !errors.As(err, &later) || !later.Waiting {
					t.Fatalf("the recorder with a review kept in every window = %v, want a retryable RetryLater that is Waiting", err)
				}
				if want := []int{1, 2, 3}; !slices.Equal(attempts, want) {
					t.Fatalf("the recorder ran attempts %v, want %v", attempts, want)
				}
				if _, pr := capturePhase(t, pool); pr != nil {
					t.Fatalf("#86 = %+v after the failed attempts, want no row: no partial commit", pr)
				}
				if got := keptFactRows(t, pool); len(got) != 4 {
					t.Fatalf("kept facts of #86 after the failed attempts = %v, want the four reviews still kept", got)
				}
				if decision := reviewerDecision(t, pool); decision != "" {
					t.Fatalf("the round's decision after the failed attempts = %q, want none", decision)
				}
				// The recorder's own retry: the consumer's redelivery, with no review coming in.
				planting.Store(false)
				if _, err := intake.ApplyFact(at, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...); err != nil {
					t.Fatalf("the recorder's retry: %v", err)
				}
			}
			if got := keptFactRows(t, pool); len(got) != 0 {
				t.Fatalf("kept facts of #86 after its recording = %v, want none: every kept review applied", got)
			}
			last := next - 1
			if _, pr := capturePhase(t, pool); pr == nil || pr.ReviewSeen.ID != last {
				t.Fatalf("#86's newest deciding review = %+v, want review %d, the last kept in a window", pr, last)
			}
			if decision := reviewerDecision(t, pool); decision != "approved" {
				t.Fatalf("CAPTURE-1's round decision = %q, want approved", decision)
			}
		})
	}
}

=======
// A review kept while a recorder makes its reads, after it read the kept reviews and before its
// transaction, is one that transaction cannot apply: the transaction rolls back, writing nothing,
// and the recorder reads the kept reviews again. In the run late-once, a review is kept in the
// first attempt's window only, and the second attempt records the pull request with both reviews
// applied. In the run late-every-time, a review is kept in every attempt's window: past the local
// attempts the recorder fails with a retryable error (a RetryLater that is Waiting, which a consumer
// naks and records as no failure), #86 is not recorded and every review stays kept; the recorder's
// retry, with no review coming in its window, records #86 and applies them all, the last one
// deciding the round.
//
// Control: let the recorder commit what it read before its transaction (apply a kept review its
// reads did not resolve as it was kept, or skip it), and late-every-time records #86 on its first
// run: the test finds the recording with no error where it wants none, or a review lost.
//
//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestAReviewKeptAfterARecordersReadsIsIncludedOnItsRetry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		every bool
	}{
		{name: "late-once"},
		{name: "late-every-time", every: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			captureHeadAt(t, pool, captureHead)
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			forgetCapturePullRequest(t, pool)
			var reads, writerReads atomic.Int64
			w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
			if err := keepAt(w, 10, keptReviewOf(101, "commented", 0)); err != nil {
				t.Fatalf("keep the first review: %v", err)
			}
			var planting atomic.Bool
			planting.Store(true)
			var attempts []int
			var plantErrs []error
			next := int64(102)
			restore := intake.UseTestHooks(intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, attempt int) {
				if _, opened := fact.(intake.PullRequestOpened); !opened {
					return
				}
				attempts = append(attempts, attempt)
				if !planting.Load() || (!tc.every && attempt > 1) {
					return
				}
				plantErrs = append(plantErrs, keepAt(w, uint64(next-80), keptReviewOf(next, "approved", int(next-100))))
				next++
			}})
			defer restore()
			at := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 11}, time.Now())
			_, err := intake.ApplyFact(at, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...)
			for i, planted := range plantErrs {
				if planted != nil {
					t.Fatalf("the review planted in window %d was not kept: %v", i+1, planted)
				}
			}
			if !tc.every {
				if err != nil {
					t.Fatalf("the recorder with a review kept in its first window: %v, want it recorded on its second attempt", err)
				}
				if want := []int{1, 2}; !slices.Equal(attempts, want) {
					t.Fatalf("the recorder ran attempts %v, want %v", attempts, want)
				}
			} else {
				var later *intake.RetryLater
				if !errors.As(err, &later) || !later.Waiting {
					t.Fatalf("the recorder with a review kept in every window = %v, want a retryable RetryLater that is Waiting", err)
				}
				if want := []int{1, 2, 3}; !slices.Equal(attempts, want) {
					t.Fatalf("the recorder ran attempts %v, want %v", attempts, want)
				}
				if _, pr := capturePhase(t, pool); pr != nil {
					t.Fatalf("#86 = %+v after the failed attempts, want no row: no partial commit", pr)
				}
				if got := keptFactRows(t, pool); len(got) != 4 {
					t.Fatalf("kept facts of #86 after the failed attempts = %v, want the four reviews still kept", got)
				}
				if decision := reviewerDecision(t, pool); decision != "" {
					t.Fatalf("the round's decision after the failed attempts = %q, want none", decision)
				}
				// The recorder's own retry: the consumer's redelivery, with no review coming in.
				planting.Store(false)
				if _, err := intake.ApplyFact(at, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...); err != nil {
					t.Fatalf("the recorder's retry: %v", err)
				}
			}
			if got := keptFactRows(t, pool); len(got) != 0 {
				t.Fatalf("kept facts of #86 after its recording = %v, want none: every kept review applied", got)
			}
			last := next - 1
			if _, pr := capturePhase(t, pool); pr == nil || pr.ReviewSeen.ID != last {
				t.Fatalf("#86's newest deciding review = %+v, want review %d, the last kept in a window", pr, last)
			}
			if decision := reviewerDecision(t, pool); decision != "approved" {
				t.Fatalf("CAPTURE-1's round decision = %q, want approved", decision)
			}
		})
	}
}

>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
// identityLockWaiters is the count of backends waiting on a pull request's identity lock
// (legion_take_pull_request_keys, namespace 1208005).
func identityLockWaiters(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208005 and not granted
		and database = (select oid from pg_database where datname = current_database())`).Scan(&count); err != nil {
		t.Fatalf("read the identity lock waiters: %v", err)
	}
	return count
}
