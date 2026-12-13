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
// mirror, the engine and admission as it does in a booted daemon
// (TestTheRuntimeRigRunsTheDaemonsOwnHandlers).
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

// handlerKinds is the type of each handler of a chain, in its order.
func handlerKinds(handlers []intake.Handler) []string {
	kinds := make([]string, 0, len(handlers))
	for _, handler := range handlers {
		kinds = append(kinds, fmt.Sprintf("%T", handler))
	}
	return kinds
}

// The runtime rig of the kept-facts tests (keptFactsRuntime) applies facts through the chain a
// booted daemon applies them through: the handlers openWorkflow composes, the Dispatch mirror, the
// workflow engine and admission, in that order (admit.Handlers), compared by type and order with a
// runtime openWorkflow opened (copyRuntime, the boot's own constructor).
//
// Control: drop one handler from the rig (the mirror), and the two chains differ.
func TestTheRuntimeRigRunsTheDaemonsOwnHandlers(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	booted := handlerKinds(copyRuntime(t, pool, &copyBoard{}, 1).handlers)
	rig := handlerKinds(keptFactsRuntime(pool, "http://127.0.0.1:1").handlers)
	if len(booted) == 0 || !slices.Equal(rig, booted) {
		t.Fatalf("the rig's handlers = %v, want the booted daemon's %v", rig, booted)
	}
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
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_locks where locktype = 'advisory' and classid = 1208005 and not granted
		and database = (select oid from pg_database where datname = current_database())`).Scan(&count); err != nil {
		t.Fatalf("read the identity lock waiters: %v", err)
	}
	return count
}

// serializeRecorder is the fact each recorder of TestAKeptFactAndARecorderSerializeOnThePullRequest
// applies to record CAPTURE-1's pull request 86 at the stream's position 11, with the context and
// the source it applies under: the read of a linked pull request, the opened from the stream, the
// opened of the handoff route's read (intake.OpenedRead, api/handoff.go), the read of a task's
// branches, the opened of the start read (readIssuesAtStart, through intake.OpenedOn) and the boot's
// read of links (DaemonBooted.Links).
func serializeRecorder(t *testing.T, pool *store.Pool, recorder string) (context.Context, string, string, intake.Fact) {
	t.Helper()
	at := intake.StreamPoint{Created: keptStream, Seq: 11}
	linkRead := intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86, State: record.PullRequestOpen, HeadSHA: captureHead,
		HeadRepo: "acme/widgets", BaseRepo: "acme/widgets", Branch: "legion/CAPTURE-1", Base: "main", URL: "https://github.com/acme/widgets/pull/86", StreamAt: at}
	linkCapture := func() {
		if _, err := pool.Exec(context.Background(), `insert into pull_request_links (issue, repo, number) values ('CAPTURE-1', 'acme/widgets', 86)
			on conflict do nothing`); err != nil {
			t.Fatalf("link #86 from CAPTURE-1: %v", err)
		}
	}
	opened := captureOpened()
	switch recorder {
	case "link read", "recorder first":
		linkCapture()
		return context.Background(), "outbox", "link-read:CAPTURE-1:86:serialize", linkRead
	case "opened":
		return intake.WithStreamPositionForTests(context.Background(), "CAPTURE", at, time.Now()), "github", "pr-86-opened", opened
	case "handoff opened", "renamed":
		opened.ForCompletion, opened.StreamAt = true, at
		return context.Background(), "github", "opened-read:CAPTURE:handoff:86", opened
	case "branch read":
		return context.Background(), "outbox", "branch-read:CAPTURE-1:1", intake.PullRequestBranchReadDone{Issue: "CAPTURE-1", Generation: 1,
			Repo: "acme/widgets", Number: 85, Open: []intake.PullRequestOpened{opened}, StreamAt: at}
	case "start read":
		opened.StreamAt = at
		return context.Background(), "github", "opened-read:CAPTURE:start:86", opened
	case "boot links":
		linkCapture()
		return context.Background(), "daemon", "booted:serialize", intake.DaemonBooted{Links: &intake.BootLinks{
			Issues: map[string]intake.IssueLinks{"CAPTURE-1": {Seq: 1, Links: []intake.PullRequestLink{{Repo: "acme/widgets", Number: 86}}}},
			Reads:  []intake.PullRequestLinkReadDone{linkRead}}}
	}
	t.Fatalf("no recorder %q", recorder)
	return nil, "", "", nil
}

// captureRecorded says whether the record holds #86, read by its repository and number.
func captureRecorded(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	var found bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from pull_requests where lower(repo) = 'acme/widgets' and number = 86)`).Scan(&found); err != nil {
		t.Fatalf("read whether #86 is recorded: %v", err)
	}
	return found
}

// A dequeue of CAPTURE-1's pull request 86, which the daemon does not record, newer than the
// recording, is held by a hook after its read finds #86 unrecorded and before it writes its kept
// fact; a recorder of #86 then runs, once for each recorder (serializeRecorder). The issue stands
// in merging at #86's head, so the dequeue writes the merge-queue read. The fact lock and the pool's
// turn are taken away (intake.TestHooks.Unserialized), so only the serialization on the pull
// request's identity can put the two in series. The test waits until pg_locks shows the recorder
// waiting, or until it commits, and releases the dequeue: the recorder waits, the dequeue keeps its
// fact, and the recorder then records #86 and applies the dequeue. The run renamed names the
// dequeue's repository by the other name of a configured rename pair, in another letter case than
// the recorder's, and the recorder still waits on it. The run recorder first holds the recorder
// (the link read) after it took its keys and before it commits; the dequeue's read waits on it, and
// after the recorder commits it reads #86 recorded and applies. Each run ends with one merge-queue
// read and nothing kept.
//
// One more run keeps a person's review of #86 and holds the link read that records #86 after it took
// its keys; the daemon's own read then follows a newer head (followHead) and applies its
// synchronize, which has no stream position and so is neither kept nor judged older: it still waits
// on #86's identity behind the recorder, which applies the kept review first, so the review is not
// overtaken (the architect's review of spec v18, dispatch://INFRA-9065/comment/f1c9c3b7-b65f-4bc2-84be-054a8d1b163c).
//
// Control: take legion_take_pull_request_keys out of ApplyFact, and each recorder commits while the
// dequeue is held after its read; the dequeue then writes its kept fact after the recording, no path
// applies it, and the run ends with no merge-queue read and a kept fact left. Key the lock on the
// repository as the fact spells it, and the run renamed fails the same way. Let a fact with no
// stream position take no pull-request key, and the followHead synchronize applies to no row before
// the recording, so #86 stays at the recorded head.
func TestAKeptFactAndARecorderSerializeOnThePullRequest(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	for _, recorder := range []string{"link read", "opened", "handoff opened", "branch read", "start read", "boot links", "renamed", "recorder first"} {
		t.Run(recorder, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedCapture(t, pool, phase.Merging, "merging", completedReviewer("review-1"))
			forgetCapturePullRequest(t, pool)
			var reads, writerReads atomic.Int64
			spelling, renames := "acme/widgets", ghrepo.Renames{}
			if recorder == "renamed" {
				spelling, renames = "ACME/Gadgets", ghrepo.MustRenames(ghrepo.MustRename("acme/widgets", "acme/gadgets"))
			}
			w := keptFactsRuntimeRenamed(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads), renames)
			recorderCtx, source, recorderID, fact := serializeRecorder(t, pool, recorder)
			held, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			hold := func() { once.Do(func() { close(held); <-release }) }
			hooks := intake.TestHooks{Unserialized: true}
			if recorder == "recorder first" {
				hooks.AfterPullRequestKeys = func(_ context.Context, _, eventID string, _ intake.Fact) {
					if eventID == recorderID {
						hold()
					}
				}
			} else {
				hooks.AfterKeptRead = func(_ context.Context, _, eventID string, _ intake.Fact, found bool) {
					if eventID == "dequeued-86" && !found {
						hold()
					}
				}
			}
			restore := intake.UseTestHooks(hooks)
			defer restore()
			dequeue := func(done chan<- error) {
				ctx := intake.WithStreamPositionForTests(context.Background(), "CAPTURE", intake.StreamPoint{Created: keptStream, Seq: 20}, time.Now(), renames)
				_, err := intake.ApplyFact(ctx, w.pool, "github", "dequeued-86", intake.PullRequestDequeued{Repo: spelling, Number: 86, HeadSHA: captureHead}, w.handlers...)
				done <- err
			}
			recordPR := func(done chan<- error) {
				_, err := intake.ApplyFact(recorderCtx, w.pool, source, recorderID, fact, w.handlers...)
				done <- err
			}
			first, second := dequeue, recordPR
			firstName, secondName := "the dequeue", "the recorder"
			if recorder == "recorder first" {
				first, second, firstName, secondName = recordPR, dequeue, "the recorder", "the dequeue"
			}
			firstDone, secondDone := make(chan error, 1), make(chan error, 1)
			go first(firstDone)
			select {
			case <-held:
			case err := <-firstDone:
				t.Fatalf("%s ended before its hold: %v", firstName, err)
			case <-time.After(10 * time.Second):
				t.Fatalf("%s never reached its hold", firstName)
			}
			go second(secondDone)
			if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
				select {
				case err := <-secondDone:
					secondDone <- err
					return true
				default:
					return identityLockWaiters(t, pool) > 0
				}
			}) {
				t.Fatalf("%s neither waited on the identity lock nor committed", secondName)
			}
			close(release)
			for name, done := range map[string]chan error{firstName: firstDone, secondName: secondDone} {
				select {
				case err := <-done:
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
				case <-time.After(20 * time.Second):
					t.Fatalf("%s did not end", name)
				}
			}
			if !captureRecorded(t, pool) {
				t.Fatal("#86 is not recorded")
			}
			if got := outboxRowsOfKind(t, pool, "CAPTURE-1", record.OutboxKindMergeQueueRead); got != 1 {
				t.Fatalf("CAPTURE-1's merge-queue reads = %d, want the dequeue's one", got)
			}
			if got := keptFactRows(t, pool); len(got) != 0 {
				t.Fatalf("kept facts of #86 = %v, want none: the recorder applied the kept dequeue", got)
			}
		})
	}
	t.Run("followHead behind a kept review", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		seedCapture(t, pool, phase.Reviewing, "needs_review", completedReviewer("review-1"))
		seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
		forgetCapturePullRequest(t, pool)
		var reads, writerReads atomic.Int64
		w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
		order := &replayRig{t: t, pool: pool}
		w.handlers = append(w.handlers, replayApplies{order})
		if err := keepAt(w, 5, keptReviewOf(801, "approved", 0)); err != nil {
			t.Fatalf("keep the review: %v", err)
		}
		recorderCtx, source, recorderID, fact := serializeRecorder(t, pool, "link read")
		held, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		restore := intake.UseTestHooks(intake.TestHooks{Unserialized: true, AfterPullRequestKeys: func(_ context.Context, _, eventID string, _ intake.Fact) {
			if eventID == recorderID {
				once.Do(func() { close(held); <-release })
			}
		}})
		defer restore()
		recorded, followed := make(chan error, 1), make(chan error, 1)
		go func() {
			_, err := intake.ApplyFact(recorderCtx, w.pool, source, recorderID, fact, w.handlers...)
			recorded <- err
		}()
		select {
		case <-held:
		case err := <-recorded:
			t.Fatalf("the recorder ended before its hold: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("the recorder never reached its hold")
		}
		go func() {
			head := intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Before: captureHead, Sender: "author",
				HeadSHA: replayMovedHead}
			_, err := intake.ApplyFact(context.Background(), w.pool, "github", "head-read:86", head, w.handlers...)
			followed <- err
		}()
		if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
			select {
			case err := <-followed:
				followed <- err
				return true
			default:
				return identityLockWaiters(t, pool) > 0
			}
		}) {
			t.Fatal("the followHead synchronize neither waited on #86's identity nor committed")
		}
		close(release)
		for name, done := range map[string]chan error{"the recorder": recorded, "the followHead synchronize": followed} {
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("%s did not end", name)
			}
		}
		if want, got := []string{"link read", "review", "synchronize to " + replayMovedHead[:7]}, order.applies(); !slices.Equal(got, want) {
			t.Fatalf("the facts applied in order %q, want %q: the kept review before the followHead synchronize", got, want)
		}
		if _, pr := capturePhase(t, pool); pr == nil || pr.HeadSHA != replayMovedHead {
			t.Fatalf("#86 = %+v, want it at the followed head %s", pr, replayMovedHead)
		}
		if decision, _ := reviewerDecision(t, pool); decision != "approved" {
			t.Fatalf("the round's decision = %q, want approved", decision)
		}
	})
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

// publishCaptureReview publishes a-writer's approval of CAPTURE-1's pull request 86 at captureHead,
// a person's review, under event id eventID, as Envoy relays GitHub's review event.
func publishCaptureReview(t *testing.T, js jetstream.JetStream, eventID string) {
	t.Helper()
	payload, err := json.Marshal(map[string]string{"kind": "review", "action": "submitted", "repo": "acme/widgets", "number": "86", "parent_kind": "pr",
		"author": "a-writer", "url": "https://github.com/acme/widgets/pull/86#review", "state": "approved", "review_id": "901",
		"submitted_at": "2026-10-08T22:17:00Z", "commit_id": captureHead, "head_sha": captureHead, "body": "approved", "body_truncated": "false"})
	if err != nil {
		t.Fatal(err)
	}
	publishCaptureEnvelope(t, js, "notifications.github.acme.widgets.pr.86.review", eventID, string(payload))
}

// The nak path, through the consumer with no hold in any transaction: the opened of CAPTURE-1's
// pull request 86 fails its first apply, so the consumer naks it with its delay and handles the next
// message, a dequeue of the same pull request stored after it (then a close, then a person's
// review), which finds #86 unrecorded and is kept. On its redelivery the opened records #86 and
// applies the kept fact after it, so the final record is the two applied in stream order: the issue,
// in merging at #86's head, holds the dequeue's merge-queue read; #86 ends closed; the review
// decides the round. On main the fact was lost.
//
// Control: let a fact of a pull request the daemon does not record write nothing, as main does, or
// keep it and never apply it, and each run ends with the fact lost: no merge-queue read, #86 open,
// the round undecided.
func TestAFactNakedBehindItsOpenedIsKeptAndApplied(t *testing.T) {
	// Not parallel: intake.UseTestHooks sets the process's hooks.
	for _, kind := range []string{"dequeue", "close", "review"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			pool := isolatedOutboxPool(t)
			from, status := phase.Reviewing, "needs_review"
			if kind == "dequeue" {
				from, status = phase.Merging, "merging"
			}
			seedCapture(t, pool, from, status, completedReviewer("review-1"))
			seedReviewerSession(t, pool, "CAPTURE", "CAPTURE-1", "ses-reviewer")
			forgetCapturePullRequest(t, pool)
			conn := testnats.Connect(t, workflowNATS(t))
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open JetStream: %v", err)
			}
			var reads, writerReads atomic.Int64
			w := keptFactsRuntime(pool, keptReviewStandIn(t, func() string { return "[]" }, &reads, &writerReads))
			var consumerLog syncBuffer
			consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{
				Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")}, AckWait: 10 * time.Second, NakDelay: 2 * time.Second,
				Logger:           slog.New(slog.NewTextHandler(&consumerLog, nil)),
				ReviewPermission: w.reviewerCanWrite, ReviewBody: w.reviewBody,
				ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the nak path's consumers"),
				ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the nak path's consumers"),
			})
			if err != nil {
				t.Fatalf("OpenConsumers: %v", err)
			}
			factID := "pr-86-" + kind
			var failed, kept atomic.Bool
			restore := intake.UseTestHooks(intake.TestHooks{
				BeforeTransaction: func(_ context.Context, _, eventID string, _ intake.Fact) error {
					if eventID == "pr-86-opened" && failed.CompareAndSwap(false, true) {
						return errors.New("the opened's first apply fails")
					}
					return nil
				},
				AfterKeptRead: func(_ context.Context, _, eventID string, _ intake.Fact, found bool) {
					if eventID == factID && !found {
						kept.Store(true)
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
			switch kind {
			case "dequeue":
				publishCapturePull(t, js, "dequeued", factID, captureHeadUpdated.Add(2*time.Minute))
			case "close":
				publishCapturePull(t, js, "closed", factID, captureHeadUpdated.Add(2*time.Minute))
			case "review":
				publishCaptureReview(t, js, factID)
			}
			t.Cleanup(func() {
				if t.Failed() {
					_, pr := capturePhase(t, pool)
					t.Logf("#86: %+v\nkept facts: %v\nthe %s kept: %v\nthe consumers' log:\n%s\nintake's log:\n%s", pr, keptFactRows(t, pool), kind, kept.Load(),
						consumerLog.String(), intakeLog.String())
				}
			})
			applied := func() bool {
				_, pr := capturePhase(t, pool)
				switch kind {
				case "dequeue":
					return outboxRowsOfKind(t, pool, "CAPTURE-1", record.OutboxKindMergeQueueRead) == 1
				case "close":
					return pr != nil && pr.State == record.PullRequestClosed
				}
				decision, _ := reviewerDecision(t, pool)
				return decision == "approved"
			}
			testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "the "+kind+" applied after the opened", applied)
			cancel()
			<-done
			if !failed.Load() || !kept.Load() {
				t.Fatalf("the opened failed first: %v; the %s found #86 unrecorded and was kept: %v; want both, the order this test is of", failed.Load(), kind, kept.Load())
			}
			if _, pr := capturePhase(t, pool); pr == nil {
				t.Fatal("#86 is not recorded")
			}
			if got := keptFactRows(t, pool); len(got) != 0 {
				t.Fatalf("kept facts of #86 = %v, want none: the opened's redelivery applied the kept %s", got, kind)
			}
		})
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
