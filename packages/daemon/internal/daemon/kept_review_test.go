package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// keptFactsRuntime is reviewReadRuntime with the engine wired for kept facts as the daemon's boot
// wires it (workflowRuntime.keptFactsConfig).
func keptFactsRuntime(pool *store.Pool, api string) *workflowRuntime {
	return keptFactsRuntimeRenamed(pool, api, ghrepo.Renames{})
}

// keptFactsRuntimeRenamed is keptFactsRuntime whose engine and runtime hold the configured rename
// pair renames, as a deployment that renamed a repository holds it.
func keptFactsRuntimeRenamed(pool *store.Pool, api string, renames ghrepo.Renames) *workflowRuntime {
	w := reviewReadRuntime(pool, api)
	w.repositories = newRepositories("CAPTURE", renames)
	cfg := workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), ReviewRoundCap: 10,
		ReviewAppLogin: reviewReadApp, RepositoryRenames: renames}
	w.keptFactsConfig(&cfg)
	w.engine = workflow.New(record.NewStore(), cfg, quietLogger())
	w.handlers = []intake.Handler{w.engine}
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

	review := intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: 5463503611, SubmittedAt: at, State: "approved", CommitID: captureHead,
		HeadSHA: captureHead, Author: "a-writer", Body: "approved"}
	keep := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: stream, Seq: 10}, time.Now())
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
// recorded.
func keepAt(w *workflowRuntime, seq uint64, review intake.PullRequestReview) error {
	ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: seq}, time.Now())
	_, err := intake.ApplyFact(ctx, w.pool, "github", "review-"+strconv.FormatInt(review.ID, 10), review, w.handlers...)
	return err
}

// keptStream is the creation time of the stream every kept fact of these tests is on.
var keptStream = time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)

// waitingForRecording says whether err is a fact's wait for its pull request's recording: a
// RetryLater that is Waiting, which a consumer naks with no failure recorded.
func waitingForRecording(err error) bool {
	var later *intake.RetryLater
	return errors.As(err, &later) && later.Waiting && strings.Contains(err.Error(), "being recorded")
}

// A review kept while a recorder makes its reads, after it read the kept reviews and before its
// transaction, is one that transaction cannot apply: the recorder runs again, and each review kept
// in the windows of its first attempts still applies. Its last attempt first records its intent, so
// a review that comes in that window waits for the recording (a RetryLater that is Waiting, which a
// consumer naks and records as no failure, so it counts toward no give-up) rather than be kept, and
// the attempt commits; that review applies on its next delivery, its pull request recorded. The
// recorder's transaction deletes its intent.
//
// Control: take the intent away from the last attempt (intake.TestHooks.NoRecordingIntent): the
// review planted in its window is kept, the attempt fails past the bound, and the test fails.
func TestAReviewKeptWhileARecorderReadsStillDecidesAndTheLastAttemptCommits(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	captureHeadAt(t, pool, captureHead)
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	if err := keepAt(w, 10, keptReviewOf(101, "approved", 0)); err != nil {
		t.Fatalf("keep the first review: %v", err)
	}
	planted := map[int]intake.PullRequestReview{1: keptReviewOf(102, "approved", 1), 2: keptReviewOf(103, "approved", 2), 3: keptReviewOf(104, "commented", 3)}
	var attempts []int
	plantErrs := map[int]error{}
	restore := intake.UseTestHooks(intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, attempt int) {
		if _, opened := fact.(intake.PullRequestOpened); !opened {
			return
		}
		attempts = append(attempts, attempt)
		plantErrs[attempt] = keepAt(w, uint64(20+attempt), planted[attempt])
	}})
	defer restore()

	at := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 11}, time.Now())
	if _, err := intake.ApplyFact(at, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...); err != nil {
		t.Fatalf("the recorder failed past the bound: %v (attempts %v, keeps planted in their windows %v)", err, attempts, plantErrs)
	}
	restore()
	if want := []int{1, 2, 3}; !slices.Equal(attempts, want) {
		t.Fatalf("the recorder ran attempts %v, want %v", attempts, want)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := plantErrs[attempt]; err != nil {
			t.Fatalf("the review planted in attempt %d's window was not kept: %v", attempt, err)
		}
	}
	if err := plantErrs[3]; !waitingForRecording(err) {
		t.Fatalf("the review planted in the last attempt's window = %v, want a wait for the recording", err)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 after its recording = %v, want none: every kept review applied", got)
	}
	if _, pr := capturePhase(t, pool); pr == nil || !pr.ReviewSeen.SubmittedAt.Equal(planted[2].SubmittedAt) || pr.ReviewSeen.ID != planted[2].ID {
		t.Fatalf("#86's newest deciding review = %+v, want review %d, kept in attempt 2's window", pr, planted[2].ID)
	}
	if decision, _ := reviewerDecision(t, pool); decision != "approved" {
		t.Fatalf("CAPTURE-1's round decision = %q, want approved", decision)
	}
	if got := recordingIntents(t, pool); got != 0 {
		t.Fatalf("recording intents left after the recorder committed = %d, want none", got)
	}
	if err := keepAt(w, 30, planted[3]); err != nil {
		t.Fatalf("the review that waited for the recording, delivered again after it: %v", err)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 after the redelivery = %v, want none: the pull request is recorded", got)
	}
}

// recordingIntents is the count of recorders' intents to record a pull request.
func recordingIntents(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pull_request_recording_intents`).Scan(&count); err != nil {
		t.Fatalf("count the recording intents: %v", err)
	}
	return count
}

// A recorder whose last attempt fails after it recorded its intent deletes the intent in a cleanup
// of its own, so keepers of its pull request keep again at once. A keeper waits for an intent
// younger than intake's recordingIntentLife (its defaultHandlerLimit, 10 minutes, the bound of one
// message's handling) and keeps past an older one, the leftover of a recorder whose cleanup was lost.
func TestARecordingIntentIsClearedOnFailureAndStaleAfterItsLife(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	failing := errors.New("the database is restarting")
	var attempt int
	restore := intake.UseTestHooks(intake.TestHooks{AfterKeptReviewsResolved: func(_ context.Context, _, _ string, fact intake.Fact, n int) {
		if _, opened := fact.(intake.PullRequestOpened); !opened {
			return
		}
		attempt = n
		if n < 3 {
			_ = keepAt(w, uint64(20+n), keptReviewOf(int64(200+n), "commented", n))
		}
	}})
	defer restore()
	handlers := append(append([]intake.Handler{}, w.handlers...), applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
		if attempt == 3 {
			return intake.Result{}, failing
		}
		return intake.Result{}, nil
	}))
	at := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 11}, time.Now())
	if _, err := intake.ApplyFact(at, w.pool, "github", "pr-86-opened", captureOpened(), handlers...); !errors.Is(err, failing) {
		t.Fatalf("the recorder whose last attempt fails = %v, want its failure", err)
	}
	restore()
	if got := recordingIntents(t, pool); got != 0 {
		t.Fatalf("recording intents left after the last attempt failed = %d, want none: its cleanup deletes them", got)
	}
	if err := keepAt(w, 40, keptReviewOf(300, "commented", 10)); err != nil {
		t.Fatalf("a review after the failed recorder's cleanup: %v, want it kept", err)
	}

	for _, tc := range []struct {
		name string
		age  time.Duration
		wait bool
	}{
		{name: "a live intent, a minute old", age: time.Minute, wait: true},
		{name: "a stale intent, eleven minutes old", age: 11 * time.Minute, wait: false},
	} {
		if _, err := pool.Exec(context.Background(), `delete from pull_request_recording_intents`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(context.Background(), `insert into pull_request_recording_intents (number, intended_at) values (86, now() - $1::interval)`, tc.age); err != nil {
			t.Fatalf("%s: plant the intent: %v", tc.name, err)
		}
		err := keepAt(w, 50+uint64(tc.age/time.Minute), keptReviewOf(400+int64(tc.age/time.Minute), "commented", 20))
		if tc.wait != waitingForRecording(err) || (!tc.wait && err != nil) {
			t.Fatalf("%s: the keep = %v, want a wait %v", tc.name, err, tc.wait)
		}
	}
}

// identityLockWaiters is the count of backends waiting on a pull request's identity lock
// (legion_take_pull_request_keys, namespace 1208005).
func identityLockWaiters(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208005 and not granted`).Scan(&count); err != nil {
		t.Fatalf("read the identity lock waiters: %v", err)
	}
	return count
}

// A close of a pull request the daemon does not record, newer than its recording, is held after
// its read finds the pull request unrecorded and before it writes its kept fact; a recorder of the
// pull request then runs: the opened, and in another run the read of a pull request an issue links.
// The fact lock is taken away (intake.TestHooks.Unserialized), so only the pull request's identity
// lock can put the two in series. The recorder waits on that lock (pg_locks), the close keeps its
// fact once released, and the recorder then records the pull request and applies the close: the
// pull request ends closed and nothing stays kept.
//
// Control: take legion_take_pull_request_keys out of ApplyFact. The recorder does not wait and
// commits while the close is held after its read; the close then writes its kept fact after the
// recording, which no path applies, the pull request ends open with a kept fact left, and the test
// fails.
func TestAKeptFactAndARecorderSerializeOnThePullRequest(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	for _, recorder := range []string{"opened", "link read", "handoff opened", "renamed"} {
		t.Run(recorder, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
			forgetCapturePullRequest(t, pool)
			var reads, writerReads atomic.Int64
			// The renamed run spells the close's repository as the other name of a configured pair
			// and in another letter case, so only the identity, the number, puts it in series with
			// the recorder, which names the repository the record keeps (acme/widgets).
			spelling, renames := "acme/widgets", ghrepo.Renames{}
			if recorder == "renamed" {
				spelling, renames = "ACME/Gadgets", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gadgets"))
			}
			w := keptFactsRuntimeRenamed(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads), renames)
			held, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			restore := intake.UseTestHooks(intake.TestHooks{Unserialized: true, AfterKeptRead: func(_ context.Context, _, eventID string, _ intake.Fact, found bool) {
				if eventID == "closed-86" && !found {
					once.Do(func() { close(held); <-release })
				}
			}})
			defer restore()
			closed := intake.PullRequestClosed{Repo: spelling, Number: 86, HeadSHA: captureHead, UpdatedAt: captureHeadUpdated.Add(2 * time.Minute)}
			keeper := make(chan error, 1)
			go func() {
				ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 20}, time.Now())
				_, err := intake.ApplyFact(ctx, w.pool, "github", "closed-86", closed, w.handlers...)
				keeper <- err
			}()
			select {
			case <-held:
			case <-time.After(10 * time.Second):
				t.Fatal("the close never reached its read of whether #86 is recorded")
			}
			recorded := make(chan error, 1)
			go func() {
				switch recorder {
				case "opened":
					ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 11}, time.Now())
					_, err := intake.ApplyFact(ctx, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...)
					recorded <- err
				case "handoff opened", "renamed":
					// The opened the handoff's read of a task's pull request applies
					// (intake.OpenedRead, api/handoff.go), whose point its read of the stream gave
					// it before it listed GitHub.
					opened := captureOpened()
					opened.ForCompletion, opened.StreamAt = true, intake.StreamPoint{Created: keptStream, Seq: 11}
					_, err := intake.ApplyFact(context.Background(), w.pool, "api", "opened-read:CAPTURE:86", opened, w.handlers...)
					recorded <- err
				default:
					recorded <- linkReadOfCapture(w, "serialize")
				}
			}()
			waited := testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
				select {
				case err := <-recorded:
					recorded <- err
					return true
				default:
					return identityLockWaiters(t, pool) > 0
				}
			})
			if !waited {
				t.Fatal("the recorder neither waited on the identity lock nor committed")
			}
			close(release)
			for name, done := range map[string]chan error{"the close": keeper, "the recorder": recorded} {
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
				case <-time.After(20 * time.Second):
					t.Fatalf("%s did not end", name)
				}
			}
			if _, pr := capturePhase(t, pool); pr == nil || pr.State != record.PullRequestClosed {
				t.Fatalf("#86 after the close and the recorder = %+v, want it recorded closed, as the close newer than the recording applies", pr)
			}
			if got := keptFactRows(t, pool); len(got) != 0 {
				t.Fatalf("kept facts of #86 = %v, want none: the recorder applied the kept close", got)
			}
		})
	}
}

// linkReadOfCapture links #86 from CAPTURE-1 and applies the read of that link as the outbox's link
// read does, a PullRequestLinkReadDone of #86 open at captureHead, read at the stream's position 11,
// under the event id read: each read of the link applies a fact of its own, as each row's read does.
func linkReadOfCapture(w *workflowRuntime, read string) error {
	if _, err := w.pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)
		on conflict do nothing`); err != nil {
		return err
	}
	fact := intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: captureHead,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: "legion/CAPTURE-1", Base: "main", URL: "https://github.com/acme/widgets/pull/86",
		UpdatedAt: captureHeadUpdated.Add(time.Minute), StreamAt: intake.StreamPoint{Created: keptStream, Seq: 11}}
	_, err := intake.ApplyFact(context.Background(), w.pool, "outbox", "link-read:CAPTURE-1:86:"+read, fact, w.handlers...)
	return err
}

// publishCapturePull publishes GitHub's pull_request event action of CAPTURE-1's pull request 86 at
// captureHead, updated at updated, on the subject Envoy relays it on, under event id eventID.
func publishCapturePull(t *testing.T, js jetstream.JetStream, action, eventID string, updated time.Time) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"action": action, "author": "author", "base_ref": "main", "body": "", "head_ref": "legion/CAPTURE-1",
		"head_repo": "acme/widgets", "head_sha": captureHead, "kind": "pr", "merged": "false", "number": "86", "repo": "acme/widgets",
		"sender": "author", "title": "a pull request", "updated_at": updated.UTC().Format(time.RFC3339), "url": "https://github.com/acme/widgets/pull/86"})
	if err != nil {
		t.Fatal(err)
	}
	publishCaptureEnvelope(t, js, "notifications.github.acme.widgets.pr.86", eventID, string(payload))
}

// publishCaptureEnvelope publishes payload on subject as Envoy's envelope of GitHub event eventID.
func publishCaptureEnvelope(t *testing.T, js jetstream.JetStream, subject, eventID, payload string) {
	t.Helper()
	data, err := json.Marshal(map[string]any{"event_id": eventID, "source": "github", "source_event_id": eventID, "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": "kept facts test event", "payload": payload, "trace_id": eventID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(context.Background(), subject, data, jetstream.WithMsgID(eventID)); err != nil {
		t.Fatalf("publish %s: %v", eventID, err)
	}
}

// The nak path, through the consumer with no hold in any transaction: the opened of CAPTURE-1's
// pull request 86 fails its first apply, so the consumer naks it with its delay and handles the next
// message, a close of the same pull request stored after it, which finds #86 unrecorded and is
// kept. On its redelivery the opened records #86 and applies the kept close after it, so #86 ends
// closed, as the two applied in stream order would leave it; on main the close was lost and #86
// stayed open.
func TestAFactNakedBehindItsOpenedIsKeptAndApplied(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	forgetCapturePullRequest(t, pool)
	conn := testnats.Connect(t, workflowNATS(t))
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	var consumerLog syncBuffer
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: 10 * time.Second, NakDelay: 2 * time.Second,
		Logger:                   slog.New(slog.NewTextHandler(&consumerLog, nil)),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the nak path's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the nak path's consumers"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	var failed atomic.Bool
	var keptClose atomic.Bool
	restore := intake.UseTestHooks(intake.TestHooks{
		BeforeTransaction: func(_ context.Context, _, eventID string, _ intake.Fact) error {
			if eventID == "pr-86-opened" && failed.CompareAndSwap(false, true) {
				return errors.New("the opened's first apply fails")
			}
			return nil
		},
		AfterKeptRead: func(_ context.Context, _, eventID string, _ intake.Fact, found bool) {
			if eventID == "pr-86-closed" && !found {
				keptClose.Store(true)
			}
		},
	})
	defer restore()
	done := make(chan error, 1)
	var intakeLog syncBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&intakeLog, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	go func() { done <- consumers.Run(ctx, w.handlers...) }()
	publishCapturePull(t, js, "opened", "pr-86-opened", captureHeadUpdated.Add(time.Minute))
	publishCapturePull(t, js, "closed", "pr-86-closed", captureHeadUpdated.Add(2*time.Minute))
	t.Cleanup(func() {
		if t.Failed() {
			_, pr := capturePhase(t, pool)
			t.Logf("#86: state %s\nkept facts: %v\nclose kept: %v\nthe consumers' log:\n%s\nintake's log:\n%s", pr.State, keptFactRows(t, pool), keptClose.Load(),
				consumerLog.String(), intakeLog.String())
		}
	})
	testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "#86 recorded closed", func() bool {
		_, pr := capturePhase(t, pool)
		return pr != nil && pr.State == record.PullRequestClosed
	})
	cancel()
	<-done
	if !failed.Load() || !keptClose.Load() {
		t.Fatalf("the opened failed first: %v; the close found #86 unrecorded and was kept: %v; want both, the order this test is of", failed.Load(), keptClose.Load())
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 = %v, want none: the opened's redelivery applied the kept close", got)
	}
}

// recordCaptureBy records CAPTURE-1's pull request 86 by recorder, at stream position 10: the opened
// a consumer delivers, the opened of the per-issue read or the handoff's read (intake.OpenedOn, its
// point read before its GitHub read), the read of the issue's branches, or the read of a link.
func recordCaptureBy(t *testing.T, w *workflowRuntime, recorder string) {
	t.Helper()
	at := intake.StreamPoint{Created: keptStream, Seq: 10}
	var err error
	switch recorder {
	case "opened":
		ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", at, time.Now())
		_, err = intake.ApplyFact(ctx, w.pool, "github", "pr-86-opened", captureOpened(), w.handlers...)
	case "read opened":
		opened := captureOpened()
		opened.StreamAt = at
		_, err = intake.ApplyFact(context.Background(), w.pool, "github", "opened-read:86", opened, w.handlers...)
	case "branch read":
		opened := captureOpened()
		_, err = intake.ApplyFact(context.Background(), w.pool, "outbox", "branch-read:CAPTURE-1:1", intake.PullRequestBranchReadDone{Issue: "CAPTURE-1",
			Generation: 1, Repo: "acme/widgets", Number: 85, Open: []intake.PullRequestOpened{opened}, StreamAt: at}, w.handlers...)
	case "link read":
		err = linkReadOfCapture(w, "record")
	}
	if err != nil {
		t.Fatalf("record #86 by the %s: %v", recorder, err)
	}
}

// A close and a review of CAPTURE-1's pull request 86, which the daemon does not record, each with
// each path that records it (the opened from the stream, the opened of a read, the branch read, the
// link read), the fact stored before the recording point (5) and after it (15), and the fact's
// transaction committing before the recorder's (kept, then applied by the recorder) and after it
// (applied, or judged older, on its own). The final record follows R6's rule whatever the commit
// order: a close older than the recording does nothing and a newer one closes the pull request; a
// review decides the round whether older or newer.
//
// Control: let a close older than its recording apply (drop the judgement of stateKinds), and the
// older close closes the pull request in both commit orders; take the replay away, and every run in
// which the fact commits first ends with the fact lost.
func TestAnUnrecordedPullRequestsFactsApplyInStreamOrder(t *testing.T) {
	t.Parallel()
	closedFact := intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: captureHead, UpdatedAt: captureHeadUpdated.Add(2 * time.Minute)}
	for _, kind := range []string{"close", "review"} {
		for _, recorder := range []string{"opened", "read opened", "branch read", "link read"} {
			for _, seq := range []uint64{5, 15} {
				for _, factFirst := range []bool{true, false} {
					name := fmt.Sprintf("%s/%s/stored-at-%d/fact-commits-first-%v", kind, recorder, seq, factFirst)
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						pool := isolatedOutboxPool(t)
						seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
						seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
						forgetCapturePullRequest(t, pool)
						var reads, writerReads atomic.Int64
						w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
						apply := func(resolved bool) {
							ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: seq}, time.Now())
							var fact intake.Fact = closedFact
							if kind == "review" {
								review := keptReviewOf(501, "approved", 0)
								// The consumer resolves a recorded pull request's review before
								// its transaction, and an unrecorded one's not (handleMessage).
								review.AuthorCanWrite = resolved
								fact = review
							}
							if _, err := intake.ApplyFact(ctx, w.pool, "github", "fact-86", fact, w.handlers...); err != nil {
								t.Fatalf("apply the %s: %v", kind, err)
							}
						}
						if factFirst {
							apply(false)
							recordCaptureBy(t, w, recorder)
						} else {
							recordCaptureBy(t, w, recorder)
							apply(true)
						}
						_, pr := capturePhase(t, pool)
						if pr == nil {
							t.Fatal("#86 is not recorded")
						}
						if got := keptFactRows(t, pool); len(got) != 0 {
							t.Fatalf("kept facts of #86 = %v, want none", got)
						}
						switch kind {
						case "close":
							want := record.PullRequestOpen
							if seq > 10 {
								want = record.PullRequestClosed
							}
							if pr.State != want {
								t.Fatalf("#86 ends %s, want %s: a close stored at %d against a recording at 10", pr.State, want, seq)
							}
						case "review":
							if decision, _ := reviewerDecision(t, pool); decision != "approved" {
								t.Fatalf("the round's decision = %q, want approved: a review applies whether older or newer than the recording", decision)
							}
						}
					})
				}
			}
		}
	}
}

// A kept fact carries the stream's epoch, its creation time, and a fact of an earlier epoch is
// older than a recording of a later one whatever their sequences: a synchronize kept at sequence
// 900 of the stream before it was made again does not move the head of a pull request a recording
// at sequence 1 of the new stream recorded.
//
// Control: order the two by their sequences alone, and the old epoch's synchronize is "newer", so
// the head moves back to the one it names.
func TestAKeptFactOfAnEarlierEpochIsOlderThanALaterEpochsRecording(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	moved := strings.Repeat("e", 40)
	old := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 900}, time.Now())
	sync := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
		HeadSHA: moved, Base: "main", UpdatedAt: captureHeadUpdated.Add(2 * time.Minute)}
	if _, err := intake.ApplyFact(old, w.pool, "github", "sync-86", sync, w.handlers...); err != nil {
		t.Fatalf("keep the synchronize of the earlier epoch: %v", err)
	}
	// The stream was made again: a later creation time, and its sequences start again at 1.
	remade := intake.StreamPoint{Created: keptStream.Add(time.Hour), Seq: 1}
	opened := captureOpened()
	opened.StreamAt = remade
	if _, err := intake.ApplyFact(context.Background(), w.pool, "github", "opened-read:86", opened, w.handlers...); err != nil {
		t.Fatalf("record #86 at the new epoch: %v", err)
	}
	_, pr := capturePhase(t, pool)
	if pr == nil || pr.HeadSHA != captureHead {
		t.Fatalf("#86 is at head %v, want the recording's %s: a kept fact of the earlier epoch is older than it", pr, captureHead)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 = %v, want none: the recording removes what it passes over", got)
	}
}

// A recording removes every kept fact of its pull request, the ones it passes over as older
// included: a dequeue kept before a recording queues one merge-queue read, and when the pull
// request's row goes with its link and a later read records it again, no second read is queued.
//
// Control: let a recording take only the kept facts it applies; the second recording finds the
// dequeue again and queues a second merge-queue read.
func TestARecordingRemovesTheKeptFactsItPassesOver(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Merging, "merging", completedReviewer("review-1"))
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	// The dequeue is older than the recording, so it is passed over and removed with the rest.
	old := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 5}, time.Now())
	closed := intake.PullRequestClosed{Repo: "acme/widgets", Number: 86, HeadSHA: captureHead, UpdatedAt: captureHeadUpdated.Add(time.Minute)}
	if _, err := intake.ApplyFact(old, w.pool, "github", "closed-86", closed, w.handlers...); err != nil {
		t.Fatalf("keep the close: %v", err)
	}
	if err := linkReadOfCapture(w, "first"); err != nil {
		t.Fatalf("the first link read: %v", err)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 after the first recording = %v, want none", got)
	}
	if _, err := pool.Exec(context.Background(), `delete from pull_requests where lower(repo) = 'acme/widgets' and number = 86;
		delete from pull_request_links where lower(repo) = 'acme/widgets' and number = 86`); err != nil {
		t.Fatalf("remove the link and its row: %v", err)
	}
	if err := linkReadOfCapture(w, "second"); err != nil {
		t.Fatalf("the second link read: %v", err)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 after the second recording = %v, want none: the first removed them", got)
	}
	_, pr := capturePhase(t, pool)
	if pr == nil || pr.State != record.PullRequestOpen {
		t.Fatalf("#86 = %v, want it open: the kept close was older than the first recording", pr)
	}
}

// A kept review whose read of GitHub fails when its pull request is recorded stays kept, and the
// recording writes nothing: the recorder's attempt ends with its failure and runs again, so no
// later fact of the pull request applies before the review. Once the read succeeds, the next
// recording applies the review and the round is decided.
//
// Control: apply the kept review as it was kept where its read fails, and the round is decided by a
// review whose author's permission nobody read.
func TestAKeptReviewWhoseReadFailsStaysKeptAndIsNotOvertaken(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
	forgetCapturePullRequest(t, pool)
	var reads, writerReads atomic.Int64
	var fails atomic.Bool
	fails.Store(true)
	api := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/widgets/collaborators/a-writer/permission" {
			writerReads.Add(1)
			if fails.Load() {
				http.Error(w, "GitHub is unwell", http.StatusBadGateway)
				return
			}
			_, _ = w.Write([]byte(`{"permission":"write","user":{"login":"a-writer"}}`))
			return
		}
		http.NotFound(w, r)
	}}).URL
	w := keptFactsRuntime(pool, api)
	if err := keepAt(w, 5, keptReviewOf(601, "approved", 0)); err != nil {
		t.Fatalf("keep the review: %v", err)
	}

	opened := captureOpened()
	opened.StreamAt = intake.StreamPoint{Created: keptStream, Seq: 10}
	if _, err := intake.ApplyFact(context.Background(), w.pool, "github", "opened-read:86", opened, w.handlers...); err == nil {
		t.Fatal("the recording committed while the kept review's read failed, want its failure")
	}
	if _, pr := capturePhase(t, pool); pr != nil {
		t.Fatalf("#86 = %v, want no row: the recording wrote nothing", pr)
	}
	if got := keptFactRows(t, pool); strings.Join(got, ",") != "review" {
		t.Fatalf("kept facts of #86 = %v, want the review still kept", got)
	}
	if decision, _ := reviewerDecision(t, pool); decision != "" {
		t.Fatalf("the round's decision = %q, want none while the review's read fails", decision)
	}

	fails.Store(false)
	if _, err := intake.ApplyFact(context.Background(), w.pool, "github", "opened-read:86:again", opened, w.handlers...); err != nil {
		t.Fatalf("the recording once the read succeeds: %v", err)
	}
	if decision, _ := reviewerDecision(t, pool); decision != "approved" {
		t.Fatalf("the round's decision = %q, want approved once the kept review's read succeeded", decision)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 = %v, want none", got)
	}
	if got := reads.Load(); got != 0 {
		t.Fatalf("the pull request's reviews were listed %d times, want none", got)
	}
}

// A fact the daemon's own read of GitHub makes carries no stream position (followHead's
// synchronize, the reads that record a close or a merge, OpenedRead at a handoff with no
// consumers): it is neither kept nor judged older, and applies as on main, whatever the recording
// point of its pull request.
//
// Control: keep a fact with no stream position, and the synchronize below is kept rather than
// applied, so the head does not move.
func TestAFactOfAReadWithNoStreamPositionAppliesAsOnMain(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
	var reads, writerReads atomic.Int64
	w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
	moved := strings.Repeat("f", 40)
	sync := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: "code", Sender: "author",
		HeadSHA: moved, Base: "main", UpdatedAt: captureHeadUpdated.Add(time.Minute)}
	if _, err := intake.ApplyFact(context.Background(), w.pool, "github", "head-read:86", sync, w.handlers...); err != nil {
		t.Fatalf("apply the read's synchronize: %v", err)
	}
	if _, pr := capturePhase(t, pool); pr == nil || pr.HeadSHA != moved {
		t.Fatalf("#86 is at head %v, want the read's %s", pr, moved)
	}
	if got := keptFactRows(t, pool); len(got) != 0 {
		t.Fatalf("kept facts of #86 = %v, want none: a fact with no stream position is never kept", got)
	}
}
