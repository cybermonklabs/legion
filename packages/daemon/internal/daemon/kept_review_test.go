package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// keptFactsRuntime is reviewReadRuntime with the engine wired for kept facts as the daemon's boot
// wires it (workflowRuntime.keptFactsConfig).
func keptFactsRuntime(pool *store.Pool, api string) *workflowRuntime {
	return keptFactsRuntimeRenamed(pool, api, ghrepo.Renames{})
}

// keptFactsRuntimeRenamed is keptFactsRuntime whose engine and runtime hold the configured rename
// pair renames, as a deployment that renamed a repository holds it.
func keptFactsRuntimeRenamed(pool *store.Pool, api string, renames ghrepo.Renames) *workflowRuntime {
	return keptFactsRuntimeLogging(pool, api, renames, quietLogger())
}

// keptFactsRuntimeLogging is keptFactsRuntimeRenamed whose engine writes its log to log. Its engine,
// admission and handler chain are the daemon's own (composeWorkflow, over engineConfig's engine
// configuration with kept facts wired as the boot wires them), so a fact applies through the
// mirror, the engine and admission as it does in a booted daemon.
func keptFactsRuntimeLogging(pool *store.Pool, api string, renames ghrepo.Renames, log *slog.Logger) *workflowRuntime {
	w := reviewReadRuntime(pool, api)
	w.repositories = newRepositories("CAPTURE", renames)
	cfg := config.Config{Project: "CAPTURE", Gates: config.Gates{Design: config.DesignGateRootIssues.Steps()}, ReviewRoundCap: 10, RepositoryRenames: renames, AdmissionCap: 1,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	engineCfg := engineConfig(cfg, reviewReadApp, nil)
	engineCfg.Repositories = testRepositories
	w.keptFactsConfig(&engineCfg)
	w.engine, w.admission, w.handlers = composeWorkflow(record.NewStore(), cfg, engineCfg, time.Now, log)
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

// keptFactRows is the kind of each fact kept for pull request 86, in stream order.
func keptFactRows(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select kind from kept_pull_request_facts where number = 86 order by stream_created, stream_seq`)
	if err != nil {
		t.Fatalf("read the kept facts of #86: %v", err)
	}
	defer rows.Close()
	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return kinds
}

// keptReviewStandIn is GitHub's REST API for acme/widgets as reviewsStandIn answers it, pull
// request 86 at captureHead, with each list of the pull request's reviews counted in reads and
// each read of a-writer's permission, write, counted in writerReads. A review held answers its
// read-back as held holds it (keepAt).
func keptReviewStandIn(t *testing.T, held *heldGitHub, reviews func() string, reads, writerReads *atomic.Int64) string {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if held.answer(w, r) {
			return
		}
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/86":
			_, _ = w.Write([]byte(`{"number":86,"state":"open","base":{"ref":"main"},"head":{"ref":"legion/CAPTURE-1","sha":"` + captureHead +
				`"},"mergeable":true,"mergeable_state":"clean"}`))
		case "/repos/acme/widgets/pulls/86/reviews":
			reads.Add(1)
			_, _ = w.Write([]byte(reviews()))
		case "/repos/acme/widgets/rules/branches/main":
			_, _ = w.Write([]byte(`[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"pr-checks-result"}]}}]`))
		case "/repos/acme/widgets/branches/main":
			_, _ = w.Write([]byte(`{"name":"main","protected":false}`))
		case "/repos/acme/widgets/collaborators/a-writer/permission":
			writerReads.Add(1)
			_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
		default:
			http.NotFound(w, r)
		}
	}}).URL
}

// captureOpened is GitHub's opened of CAPTURE-1's pull request 86 at captureHead, as the webhook
// carries it.
func captureOpened() intake.PullRequestOpened {
	return intake.PullRequestOpened{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", HeadSHA: captureHead, Base: "main",
		URL: "https://github.com/acme/widgets/pull/86", UpdatedAt: captureHeadUpdated.Add(time.Minute)}
}

// A person's deciding review of a pull request the daemon does not record yet is kept with no read
// of GitHub, and once the opened records the pull request it applies by its own content, with its
// author's permission read then: a writer's approval decides the round, as its webhook would have
// had the pull request been recorded. GitHub's list of the pull request's reviews is never read for
// it.
//
// Control: give the kept review back through the read of the pull request's reviews that the start
// makes (readNumberedPullRequest), as a release before did: the list answers the person's approval
// with GitHub's own commit_id, which decides nothing (workflow's refusesRound), so the round stays
// undecided and the test fails.
func TestAKeptDecidingReviewOfAPersonDecidesOnceItsPullRequestIsRecorded(t *testing.T) {
	t.Parallel()
	const submitted = "2026-10-08T22:17:00Z"
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	captureHeadAt(t, pool, captureHead)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	held := newHeldGitHub()
	api := keptReviewStandIn(t, held, func() string {
		return "[" + listedReview(5463503611, "a-writer", "APPROVED", captureHead, submitted) + "]"
	}, &reads, &writerReads)
	w := keptFactsRuntime(pool, api)
	stream := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	at, _ := time.Parse(time.RFC3339, submitted)

	review := intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: 5463503611, SubmittedAt: at, State: "approved", CommitID: captureHead,
		HeadSHA: captureHead, Author: "a-writer", Body: "approved"}
	keep := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: stream, Seq: 10}, time.Now())
	held.holdFact(review)
	if _, err := intake.ApplyFact(keep, w.pool, "github", "review-5463503611", review, w.handlers...); err != nil {
		t.Fatalf("apply the review of the unrecorded pull request: %v", err)
	}
	if got := keptFactRows(t, pool); strings.Join(got, ",") != "review" {
		t.Fatalf("kept facts of #86 after the review = %v, want [review]", got)
	}
	if got := writerReads.Load() + reads.Load(); got != 0 {
		t.Fatalf("the keep read GitHub %d times, want none", got)
	}

	record := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: stream, Seq: 11}, time.Now())
	if _, err := intake.ApplyFact(record, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...); err != nil {
		t.Fatalf("apply the opened of #86: %v", err)
	}
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "CAPTURE-1's round decided approved by the kept review", func() bool {
		decision, _ := reviewerDecision(t, pool)
		return decision == "approved"
	})
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 after its recording = %v, want none", got)
	}
	if got := writerReads.Load(); got != 1 {
		t.Fatalf("a-writer's permission was read %d times, want once, as the kept review applied", got)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("the pull request's reviews were listed %d times, want none: the kept review applies by its own content", got)
	}
}

// keptReviewOf is a review of CAPTURE-1's pull request 86 by a-writer, of id and state, submitted
// minute minutes after its first.
func keptReviewOf(id int64, state string, minute int) intake.PullRequestReview {
	at := time.Date(2026, 10, 8, 22, 17, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute)
	return intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: id, SubmittedAt: at, State: state, CommitID: captureHead,
		HeadSHA: captureHead, Author: "a-writer", Body: state}
}

// keepAt applies review as the consumer delivers it at stream sequence seq: kept while #86 is not
// recorded, and held as GitHub holds it, which the recording reads it back from.
func keepAt(w *workflowRuntime, held *heldGitHub, seq uint64, review intake.PullRequestReview) error {
	held.holdFact(review)
	ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: seq}, time.Now())
	_, err := intake.ApplyFact(ctx, w.pool, "github", "review-"+strconv.FormatInt(review.ID, 10), review, w.handlers...)
	return err
}

// keptStream is the creation time of the stream every kept fact of these tests is on.
var keptStream = time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)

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
			held := newHeldGitHub()
			w := keptFactsRuntime(pool, keptReviewStandIn(t, held, func() string { return "[]" }, &reads, &writerReads))
			if err := keepAt(w, held, 10, keptReviewOf(101, "commented", 0)); err != nil {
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
				plantErrs = append(plantErrs, keepAt(w, held, uint64(next-80), keptReviewOf(next, "approved", int(next-100))))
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
				if decision, _ := reviewerDecision(t, pool); decision != "" {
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
			if decision, _ := reviewerDecision(t, pool); decision != "approved" {
				t.Fatalf("CAPTURE-1's round decision = %q, want approved", decision)
			}
		})
	}
}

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
