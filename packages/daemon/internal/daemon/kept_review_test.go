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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planpkg "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
	cfg := config.Config{Project: "CAPTURE", Gates: config.Gates{Design: config.DesignGateRootIssues.Steps()}, RepositoryRenames: renames, AdmissionCap: 1,
		Projects: map[string]config.Project{"CAPTURE": {}}}
	engineCfg := engineConfig(cfg, reviewReadApp, nil)
	engineCfg.Repositories = testRepositories
	w.keptFactsConfig(&engineCfg)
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
// each read of a-writer's permission, write, counted in writerReads.
func keptReviewStandIn(t *testing.T, reviews func() string, reads, writerReads *atomic.Int64) string {
	t.Helper()
	return githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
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

// seedKeptRoundStart puts the fixture's historical GitHub submissions in CAPTURE-1's round.
// seedCapture otherwise opens the reviewer's run relative to the test process's clock.
func seedKeptRoundStart(t *testing.T, pool *store.Pool, start time.Time) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetReviewRoundStart(ctx, tx, "CAPTURE-1", 1, planpkg.DefaultTask, start, record.HeldReviewApproval{})
	}); err != nil {
		t.Fatalf("set CAPTURE-1's review round start: %v", err)
	}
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
	api := keptReviewStandIn(t, func() string {
		return "[" + listedReview(5463503611, "a-writer", "APPROVED", captureHead, submitted) + "]"
	}, &reads, &writerReads)
	w := keptFactsRuntime(pool, api)
	stream := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	at, _ := time.Parse(time.RFC3339, submitted)
	seedKeptRoundStart(t, pool, at.Add(-time.Minute))

	review := intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: 5463503611, SubmittedAt: at, State: "approved", CommitID: captureHead,
		HeadSHA: captureHead, Author: "a-writer", Body: "approved"}
	received := time.Now().UTC().Truncate(time.Microsecond)
	keep := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: stream, Seq: 10}, received)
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
		state, id := reviewerDecisionOf(t, pool, "CAPTURE-1")
		return state == "approved" && id == review.ID
	})
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 after its recording = %v, want none", got)
	}
	facts := storedReviewFacts(t, pool, review.Repo, review.Number)
	if len(facts) != 1 || facts[0].ReviewID != review.ID || facts[0].Author != "a-writer" || facts[0].State != "approved" ||
		facts[0].Head != captureHead || !facts[0].CanWrite || facts[0].Dismissed ||
		!facts[0].SubmittedAt.Equal(at) || !facts[0].RecordedAt.Equal(received) {
		t.Fatalf("stored reviews of #86 = %+v, want the writer's approval %d submitted at %s and kept at %s", facts, review.ID, at, received)
	}
	if got := writerReads.Load(); got != 1 {
		t.Fatalf("a-writer's permission was read %d times, want once, as the kept review applied", got)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("the pull request's reviews were listed %d times, want none: the kept review applies by its own content", got)
	}
}

// A replay can record an approval from an ended round without making it a current vote.
// The submission is inside the clock-skew allowance; only the original receipt excludes it.
func TestAKeptReviewReceivedBeforeTheRoundDoesNotDecideOnReplay(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	captureHeadAt(t, pool, captureHead)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	start := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	received := start.Add(-time.Second)
	review := keptReviewOf(901, "approved", 0)
	review.SubmittedAt = received
	ctx := intake.WithStreamPositionForTests(t.Context(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 10}, received)
	if _, err := intake.ApplyFact(ctx, w.pool, "github", "review-901", review, w.handlers...); err != nil {
		t.Fatalf("keep review %d: %v", review.ID, err)
	}
	seedKeptRoundStart(t, pool, start)
	opened := intake.WithStreamPositionForTests(t.Context(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 11}, time.Now())
	if _, err := intake.ApplyFact(opened, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...); err != nil {
		t.Fatalf("record #86 and replay its review: %v", err)
	}
	facts := storedReviewFacts(t, pool, review.Repo, review.Number)
	if len(facts) != 1 || facts[0].ReviewID != review.ID || facts[0].State != "approved" ||
		!facts[0].CanWrite || facts[0].Dismissed || !facts[0].SubmittedAt.Equal(received) ||
		!facts[0].RecordedAt.Equal(received) {
		t.Fatalf("stored reviews of #86 = %+v, want approval %d with its original receipt %s", facts, review.ID, received)
	}
	if state, id := reviewerDecisionOf(t, pool, "CAPTURE-1"); state != "" || id != 0 {
		t.Fatalf("CAPTURE-1's round decision = %s/%d, want none: the review was kept at %s, before the round began at %s", state, id, received, start)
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
// recorded.
func keepAt(w *workflowRuntime, seq uint64, review intake.PullRequestReview) error {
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
// retry, with no review coming in its window, records #86 and applies them all. The approval
// submitted most recently decides, even when another approval was kept and applied after it.
//
// Control: let the recorder commit what it read before its transaction (apply a kept review its
// reads did not resolve as it was kept, or skip it), and late-every-time records #86 on its first
// run: the test finds the recording with no error where it wants none, or a review lost.
//
//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestAReviewKeptAfterARecordersReadsIsIncludedOnItsRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		every  bool
		winner int64
	}{
		{name: "late-once", winner: 102},
		{name: "late-every-time", every: true, winner: 103},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			seedKeptRoundStart(t, pool, captureHeadUpdated)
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
			submissionMinutes := []int{2, 4, 3}
			restore := intake.UseTestHooks(intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, attempt int) {
				if _, opened := fact.(intake.PullRequestOpened); !opened {
					return
				}
				attempts = append(attempts, attempt)
				if !planting.Load() || (!tc.every && attempt > 1) {
					return
				}
				if next-102 >= int64(len(submissionMinutes)) {
					t.Errorf("unexpected recorder attempt %d while planting review %d", attempt, next)
					return
				}
				plantErrs = append(plantErrs, keepAt(w, uint64(next-80), keptReviewOf(next, "approved", submissionMinutes[next-102])))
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
				if got := storedReviewFacts(t, pool, "acme/widgets", 86); len(got) != 0 {
					t.Fatalf("stored reviews of #86 after failed attempts = %+v, want none", got)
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
			facts := storedReviewFacts(t, pool, "acme/widgets", 86)
			if len(facts) != int(next-102) {
				t.Fatalf("stored reviews of #86 = %+v, want all %d approvals and no comment", facts, next-102)
			}
			for id := int64(102); id < next; id++ {
				if !slices.ContainsFunc(facts, func(f record.ReviewFact) bool {
					return f.ReviewID == id && f.State == "approved" && f.Author == "a-writer" &&
						f.Head == captureHead && f.CanWrite && !f.Dismissed &&
						f.SubmittedAt.Equal(keptReviewOf(id, "approved", submissionMinutes[id-102]).SubmittedAt)
				}) {
					t.Errorf("stored reviews of #86 = %+v, want approval %d from the writer at %s", facts, id, captureHead)
				}
			}
			if state, id := reviewerDecisionOf(t, pool, "CAPTURE-1"); state != "approved" || id != tc.winner {
				t.Fatalf("CAPTURE-1's round decision = %s/%d, want approved/%d", state, id, tc.winner)
			}
		})
	}
}
