package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAPullRequestMergedWhileTheDaemonWasDownSettlesAfterBoot(t *testing.T) {
	t.Parallel()
	testBootPullRequestRecovery(t, bootReadAnswered)
}

func TestARateLimitedBootSettlesAClosedPullRequest(t *testing.T) {
	t.Parallel()
	testBootPullRequestRecovery(t, bootReadRateLimited)
}

func TestACloseWebhookAppliedDuringTheStartReadQueuesOneBranchRead(t *testing.T) {
	t.Parallel()
	testBootPullRequestRecovery(t, bootReadAfterWebhook)
}

// bootRead is how GitHub answers the start read of the closed pull request.
type bootRead int

const (
	// bootReadAnswered answers at once.
	bootReadAnswered bootRead = iota
	// bootReadRateLimited refuses the first read with a rate limit, so a fallback read settles it.
	bootReadRateLimited
	// bootReadAfterWebhook holds the first read until the close webhook has been applied, then
	// answers an updated_at four seconds after the webhook's, as GitHub does once the branch is
	// deleted: the read looked the record up open and applies a close the record already holds.
	bootReadAfterWebhook
)

func testBootPullRequestRecovery(t *testing.T, mode bootRead) {
	t.Helper()
	ctx := context.Background()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	bootPool := isolatedOutboxPool(t)
	livePool := isolatedOutboxPool(t)
	cfg.PostgresDSN = bootPool.Config().ConnString()
	at := time.Now().UTC().Truncate(time.Second)
	// GitHub closed pull request #2 at closedAt; the webhook carries updated_at at, and a read
	// carries readUpdated.
	closedAt, readUpdated := at.Add(-time.Second), at
	if mode == bootReadAfterWebhook {
		readUpdated = at.Add(4 * time.Second)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{cfg.Project + "-1", cfg.Project + "-2"}
	seed := func(pool *store.Pool) {
		t.Helper()
		records := record.NewStore()
		if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			for i, key := range keys {
				issue := runningRoot(key, phase.Merging)
				if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
					return err
				}
				if _, err := records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				if err := records.MarkRunStarted(ctx, tx, key, 1, key, at.Add(-time.Hour), false); err != nil {
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: "acme/widgets", Number: i + 1,
					Branch: claim.IssueBranch(key), Base: "main", HeadSHA: "head", HeadUpdatedAt: at.Add(-time.Minute),
					State: record.PullRequestOpen, Failing: []string{}}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatalf("seed open pull requests: %v", err)
		}
	}
	seed(bootPool)
	seed(livePool)
	engine := workflow.New(record.NewStore(), engineConfig(cfg, "", nil), quietLogger(), workflowtest.Core)
	// The live daemon meets the same facts in the same order: in bootReadAfterWebhook, the
	// webhook's close (no closed_at) and then the read's.
	readClose := intake.PullRequestClosed{Repo: "acme/widgets", Number: 2, HeadSHA: "closed-head", UpdatedAt: readUpdated, ClosedAt: closedAt}
	live := []intake.Fact{intake.PullRequestMerged{Repo: "acme/widgets", Number: 1, HeadSHA: "merged-head", Base: "main", MergeSHA: "merge", MergedAt: at}}
	if mode == bootReadAfterWebhook {
		live = append(live, intake.PullRequestClosed{Repo: "acme/widgets", Number: 2, HeadSHA: "closed-head", UpdatedAt: at})
	}
	for i, fact := range append(live, readClose) {
		if _, err := intake.ApplyFact(ctx, livePool, "github", fmt.Sprintf("live-%d", i), fact, engine); err != nil {
			t.Fatalf("apply live fact %d: %v", i, err)
		}
	}
	var refused, held atomic.Bool
	var batchReads atomic.Int32
	inFlight, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseRead := func() { releaseOnce.Do(func() { close(release) }) }
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/graphql" {
			var request batchRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode the batch query: %v", err)
				http.Error(w, "bad query", http.StatusBadRequest)
				return
			}
			var asked []int
			for _, match := range askedAlias.FindAllStringSubmatch(request.Query, -1) {
				if match[2] == "2" {
					batchReads.Add(1)
					asked = append(asked, 2)
				}
			}
			node := batchNode(2, "closed-head", "UNKNOWN", "UNKNOWN")
			node["state"], node["updatedAt"] = "CLOSED", readUpdated
			// GitHub answers only the fields a query asks for.
			if strings.Contains(request.Query, "closedAt") {
				node["closedAt"] = closedAt
			} else {
				t.Errorf("the fallback query omitted the close time: %s", request.Query)
			}
			node["headRefName"] = claim.IssueBranch(keys[1])
			node["baseRepository"] = map[string]string{"nameWithOwner": "acme/widgets"}
			_, _ = w.Write([]byte(batchAnswer(t, asked, node)))
			return
		}
		var number int
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/1":
			number = 1
		case "/repos/acme/widgets/pulls/2":
			number = 2
		case "/repos/acme/widgets":
			_, _ = w.Write([]byte(`{"full_name":"acme/widgets","default_branch":"main"}`))
			return
		default:
			http.NotFound(w, r)
			return
		}
		if mode == bootReadRateLimited && number == 2 && !refused.Swap(true) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusForbidden)
			return
		}
		if mode == bootReadAfterWebhook && number == 2 && !held.Swap(true) {
			close(inFlight)
			select {
			case <-release:
			case <-time.After(30 * time.Second):
				t.Errorf("the held read of pull request #2 was never released")
			}
		}
		head, updated := []string{"merged-head", "closed-head"}[number-1], at
		if number == 2 {
			updated = readUpdated
		}
		answer := map[string]any{"number": number, "state": "closed", "merged": number == 1,
			"updated_at": updated, "closed_at": closedAt,
			"head": map[string]any{"sha": head, "ref": claim.IssueBranch(keys[number-1])},
			"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": "acme/widgets"}}}
		if number == 1 {
			answer["merged_at"], answer["merge_commit_sha"] = at, "merge"
		}
		_ = json.NewEncoder(w).Encode(answer)
	}})
	t.Cleanup(releaseRead)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.mergeStateRetry = 10 * time.Millisecond
	o.githubAPI = server.URL
	// Compare the immediate effect of the read with the live fact before either outbox runs.
	o.holdOutbox = func(record.OutboxRow) bool { return true }
	// The webhook has the listener's shape: no closed_at.
	eventID := "close-webhook"
	deliverWebhook := func() {
		t.Helper()
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "repo": "acme/widgets", "number": "2", "action": "closed",
			"merged": "false", "head_sha": "closed-head", "head_repo": "acme/widgets", "head_ref": claim.IssueBranch(keys[1]),
			"updated_at": at.Format(time.RFC3339),
		})
		if err != nil {
			t.Fatal(err)
		}
		publishDaemonGrantEnvelope(t, workflowJetStream(t, natsURL), "notifications.github.acme.widgets.pr.2", "github", eventID, string(payload))
		if !testwait.Holds(20*time.Second, 20*time.Millisecond, func() bool {
			applied, err := intake.Applied(ctx, bootPool, "github", []string{eventID})
			return err == nil && applied[eventID]
		}) {
			t.Fatal("the close webhook was not applied")
		}
	}
	startDaemon(t, cfg, o)
	if mode == bootReadAfterWebhook {
		select {
		case <-inFlight:
		case <-time.After(20 * time.Second):
			t.Fatal("the start read never asked GitHub for pull request #2")
		}
		deliverWebhook()
		releaseRead()
	}

	type observation struct {
		phase phase.Phase
		state record.PullRequestState
		head  string
		clock int64
	}
	read := func(pool *store.Pool, key string) observation {
		t.Helper()
		var result observation
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			pr, err := record.NewStore().PullRequestOnBranch(ctx, tx, key, claim.IssueBranch(key))
			if err != nil {
				return err
			}
			if issue == nil || pr == nil {
				return fmt.Errorf("missing issue or pull request %s", key)
			}
			result = observation{issue.Phase, pr.State, pr.HeadSHA, pr.HeadUpdatedAt.UnixNano()}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return result
	}
	for i, key := range keys {
		want := read(livePool, key)
		expected := []record.PullRequestState{record.PullRequestMerged, record.PullRequestClosed}[i]
		if want.state != expected {
			t.Fatalf("live control for %s: state %s, want %s", key, want.state, expected)
		}
		var got observation
		if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool {
			got = read(bootPool, key)
			return got == want
		}) {
			t.Fatalf("boot pull request #%d: %+v; live fact: %+v", i+1, got, want)
		}
	}
	if mode == bootReadRateLimited && !refused.Load() {
		t.Fatal("the start read did not encounter the rate limit")
	}
	if mode == bootReadRateLimited && batchReads.Load() == 0 {
		t.Fatal("the fallback batch did not read the closed pull request")
	}
	kind := record.OutboxKindPullRequestBranchRead
	branchReads := func(where string) {
		t.Helper()
		if got := outboxRowsOfKind(t, bootPool, keys[1], kind); got != 1 {
			t.Fatalf("%s the boot queued %d branch reads, want one", where, got)
		}
		if got := outboxRowsOfKind(t, livePool, keys[1], kind); got != 1 {
			t.Fatalf("%s the live daemon queued %d branch reads, want one", where, got)
		}
	}
	branchReads("after the close")
	readBranch := func(pool *store.Pool) string {
		t.Helper()
		var payload string
		if err := pool.QueryRow(ctx, "select payload::text from outbox where issue = $1 and kind = $2", keys[1], string(kind)).Scan(&payload); err != nil {
			t.Fatalf("read branch read: %v", err)
		}
		return payload
	}
	wantPayload := readBranch(livePool)
	if got := readBranch(bootPool); got != wantPayload {
		t.Fatalf("boot close queued %s, live close queued %s", got, wantPayload)
	}
	if mode == bootReadAfterWebhook {
		return
	}
	// The close webhook arrives after the read applied the close, with the read's updated_at.
	deliverWebhook()
	branchReads("after the duplicate close webhook")
	if got := readBranch(bootPool); got != wantPayload {
		t.Fatalf("the duplicate webhook changed the branch read: %s", got)
	}
	if got := read(bootPool, keys[1]); got != read(livePool, keys[1]) {
		t.Fatalf("the duplicate webhook changed the close: %+v", got)
	}
}

// closedAnswer makes answer look closed at closedAt, with updated_at left as it was.
func closedAnswer(t *testing.T, answer pullAnswer, closedAt time.Time) pullAnswer {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal([]byte(answer.body), &body); err != nil {
		t.Fatal(err)
	}
	body["state"], body["closed_at"] = "closed", closedAt
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	answer.body = string(encoded)
	return answer
}

func TestALinkReadCloseFollowedByItsWebhookQueuesOneBranchRead(t *testing.T) {
	t.Parallel()
	closedAt := captureHeadUpdated.Add(time.Minute)
	rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return pullAnswer{} })
	seedLinks(t, rig.pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: "acme/widgets", Number: 86}})
	// The issue links its own pull request, so a read of the link applies the close it found
	// through linkReadOf: GitHub's closed_at T, and an updated_at T+10s from after the close.
	applyFact(t, rig.pool, "github", "link-close", intake.PullRequestLinkReadDone{Issue: "CAPTURE-1", PullRequestObservation: intake.PullRequestObservation{
		Repo: "acme/widgets", Number: 86, State: record.PullRequestClosed, HeadSHA: "code", HeadRepo: "acme/widgets", BaseRepo: "acme/widgets",
		Branch: "legion/CAPTURE-1", Base: "main", UpdatedAt: closedAt.Add(10 * time.Second), ClosedAt: closedAt}}, rig.w.handlers...)
	if at, pr := capturePhase(t, rig.pool); at != phase.Merging || pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("after the link read's close: phase %s, pull request %+v; want merging, closed", at, pr)
	}
	kind := record.OutboxKindPullRequestBranchRead
	if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", kind); got != 1 {
		t.Fatalf("the link read's close queued %d branch reads, want one", got)
	}
	// The close webhook arrives later, in the listener's shape: no closed_at, and updated_at T+1s,
	// before the read's T+10s, so LateLifecycle drops it as late.
	applyFact(t, rig.pool, "github", "webhook-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86,
		HeadSHA: "code", UpdatedAt: closedAt.Add(time.Second)}, rig.w.handlers...)
	if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", kind); got != 1 {
		t.Fatalf("after the late webhook the outbox holds %d branch reads, want one", got)
	}
}

// A read looks the record up open, asks GitHub, then applies the close it read. A webhook or
// another read can apply the same close in between, and GitHub's updated_at moves after the close
// (when the branch is deleted), so only closed_at says the read's close is the one applied.
func TestTwoObservationsOfOneCloseQueueOneBranchRead(t *testing.T) {
	t.Parallel()
	closedAt := captureHeadUpdated.Add(time.Minute)
	readAt := func(updated time.Time) githubPullRequest {
		var pull githubPullRequest
		pull.Number, pull.State, pull.UpdatedAt, pull.ClosedAt = 86, "closed", updated, closedAt
		pull.Head.SHA = "code"
		return pull
	}
	for _, tc := range []struct {
		name  string
		first func(rig *readRig, open record.PullRequest) error
	}{
		{"a webhook, then a read", func(rig *readRig, _ record.PullRequest) error {
			_, err := intake.ApplyFact(context.Background(), rig.pool, "github", "webhook-close", intake.PullRequestClosed{
				Repo: "acme/widgets", Number: 86, HeadSHA: "code", UpdatedAt: closedAt.Add(time.Second)}, rig.w.handlers...)
			return err
		}},
		{"two reads", func(rig *readRig, open record.PullRequest) error {
			return rig.w.recordReadClose(context.Background(), open, readAt(closedAt.Add(time.Second)), "closed:first-read")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return pullAnswer{} })
			open := *recordedPull(t, rig.pool, "CAPTURE-1")
			if err := tc.first(rig, open); err != nil {
				t.Fatal(err)
			}
			// This read looked the record up while it was open, before the first close applied.
			if err := rig.w.recordReadClose(context.Background(), open, readAt(closedAt.Add(5*time.Second)), "closed:late-read"); err != nil {
				t.Fatal(err)
			}
			if _, pr := capturePhase(t, rig.pool); pr.State != record.PullRequestClosed {
				t.Fatalf("state %s, want closed", pr.State)
			}
			if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindPullRequestBranchRead); got != 1 {
				t.Fatalf("one close observed twice queued %d branch reads, want one", got)
			}
		})
	}
}

// A read finds the own pull request of the issue's task closed at a time before the run began,
// while the record holds it open (its close event lost). Where the task stands at its merge, the
// earlier run's clear keeps the row: the close is the task's whatever its date, so the row is held
// closed and the close is decided as a close of the run, here by the branch read it queues, whose
// end tells the architect `pr-closed-unmerged`. Where the task stands at any other step, the clear
// takes the row as before: the close records nothing and queues nothing.
func TestAClosedPullRequestFromBeforeTheRunIsTheTasksCloseOnlyAtItsMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		seed   func(*testing.T, *store.Pool)
		at     phase.Phase
		reader string
	}{
		{"at its merge/per-issue", seedObservationMerge, phase.Merging, "per-issue"},
		{"at its merge/ladder", seedObservationMerge, phase.Merging, "ladder"},
		{"at its merge/batch", seedObservationMerge, phase.Merging, "batch"},
		{"control: implementing/per-issue", func(t *testing.T, pool *store.Pool) {
			seedCapture(t, pool, phase.Implementing, "in_progress")
		}, phase.Implementing, "per-issue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closedAt := captureHeadUpdated.Add(time.Hour)
			startedAt := closedAt.Add(time.Hour)
			updatedAt := startedAt.Add(time.Hour)
			answer := closedAnswer(t, observedPull(t, cleanPull, "code", updatedAt, false), closedAt)
			rig := newReadRig(t, tc.seed, func(int32) pullAnswer { return answer })
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(ctx, tx, "CAPTURE-1", 1, "CAPTURE-1", startedAt, false)
			}); err != nil {
				t.Fatal(err)
			}
			if err := readObservationReader(context.Background(), rig, tc.reader); err != nil {
				t.Fatal(err)
			}
			at, pr := capturePhase(t, rig.pool)
			reads := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindPullRequestBranchRead)
			if tc.at != phase.Merging {
				if pr != nil || at != tc.at || reads != 0 {
					t.Fatalf("a close before the run of a task in %s: phase %s, pull request %+v, %d branch reads; want the row removed, the phase unchanged and no read",
						tc.at, at, pr, reads)
				}
				return
			}
			if pr == nil || pr.State != record.PullRequestClosed || at != phase.Merging || reads != 1 {
				t.Fatalf("a close before the run of a task at its merge: phase %s, pull request %+v, %d branch reads; want the row kept closed, merging and one branch read",
					at, pr, reads)
			}
			applyFact(t, rig.pool, "outbox", "branch-read", intake.PullRequestBranchReadDone{Issue: "CAPTURE-1", Generation: 1,
				Repo: "acme/widgets", Number: 86}, rig.w.handlers...)
			if told := noticeReasons(t, rig.pool, "pr-closed-unmerged"); len(told) != 1 || !strings.Contains(told[0], "acme/widgets#86") {
				t.Fatalf("the branch read's end told the architect %q; want one pr-closed-unmerged of acme/widgets#86", told)
			}
		})
	}
}

// A batch read whose merge or close the record did not take keeps its one-read place, so the pull
// request is read again rather than left unread until its next event.
func TestAFailedFallbackApplyRemainsOwed(t *testing.T) {
	t.Parallel()
	at := captureHeadUpdated.Add(time.Minute)
	for _, tc := range []struct {
		name  string
		state record.PullRequestState
		pull  func(t *testing.T) pullAnswer
	}{
		{"close", record.PullRequestClosed, func(t *testing.T) pullAnswer {
			return closedAnswer(t, observedPull(t, cleanPull, "head-86", at.Add(10*time.Second), false), at)
		}},
		{"merge", record.PullRequestMerged, func(t *testing.T) pullAnswer {
			return observedPull(t, cleanPull, "head-86", at, true)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			answer := tc.pull(t)
			rig := newReadRig(t, func(t *testing.T, pool *store.Pool) {
				seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
			}, func(int32) pullAnswer { return answer })
			rig.w.mergeStateRetry = time.Millisecond
			original := rig.w.handlers
			rig.w.handlers = append(append([]intake.Handler(nil), original...), &outboxFactHandler{err: errors.New("transaction refused")})
			pr := recordedPull(t, rig.pool, "CAPTURE-1")
			rig.w.readOnceOnBase(*pr)
			key := baseReadKey(ghrepo.MustParse("acme/widgets"), "main")
			rig.w.readBase(context.Background(), key)
			if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != key {
				t.Fatalf("the failed %s left its one-read batch %q, want it still owed by %q", tc.name, held, key)
			}
			rig.w.handlers = original
			if !testwait.Holds(20*time.Second, 20*time.Millisecond, func() bool {
				rig.w.readBase(context.Background(), key)
				return recordedPull(t, rig.pool, "CAPTURE-1").State == tc.state
			}) {
				t.Fatalf("the failed %s was not retried", tc.name)
			}
			if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != "" {
				t.Fatalf("the settled %s remains owed by %q", tc.name, held)
			}
		})
	}
}
