package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAPullRequestMergedWhileTheDaemonWasDownSettlesAfterBoot(t *testing.T) {
	t.Parallel()
	testBootPullRequestRecovery(t, false)
}

func TestARateLimitedBootSettlesAClosedPullRequest(t *testing.T) {
	t.Parallel()
	testBootPullRequestRecovery(t, true)
}

func testBootPullRequestRecovery(t *testing.T, rateLimited bool) {
	t.Helper()
	ctx := context.Background()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	bootPool := isolatedOutboxPool(t)
	livePool := isolatedOutboxPool(t)
	cfg.PostgresDSN = bootPool.Config().ConnString()
	at := time.Now().UTC().Truncate(time.Second)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{cfg.Project + "-1", cfg.Project + "-2"}
	seed := func(pool *store.Pool) {
		t.Helper()
		records := record.NewStore()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			for i, key := range keys {
				issue := runningRoot(key, phase.Merging)
				if err := records.PutIssue(ctx, tx, issue); err != nil {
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
	engine := workflow.New(record.NewStore(), engineConfig(cfg, "", nil), quietLogger())
	for i, fact := range []intake.Fact{
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 1, HeadSHA: "merged-head", Base: "main", MergeSHA: "merge", MergedAt: at},
		intake.PullRequestClosed{Repo: "acme/widgets", Number: 2, HeadSHA: "closed-head", UpdatedAt: at, ClosedAt: at.Add(-time.Second)},
	} {
		if _, err := intake.ApplyFact(ctx, livePool, "github", fmt.Sprintf("live-%d", i), fact, engine); err != nil {
			t.Fatalf("apply live fact %d: %v", i, err)
		}
	}
	var refused atomic.Bool
	var batchReads atomic.Int32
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
			node["state"], node["updatedAt"], node["closedAt"] = "CLOSED", at, at.Add(-time.Second)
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
		if rateLimited && number == 2 && !refused.Swap(true) {
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusForbidden)
			return
		}
		head := []string{"merged-head", "closed-head"}[number-1]
		closedAt := at.Add(-time.Second)
		answer := map[string]any{"number": number, "state": "closed", "merged": number == 1,
			"updated_at": at, "closed_at": closedAt,
			"head": map[string]any{"sha": head, "ref": claim.IssueBranch(keys[number-1])},
			"base": map[string]any{"ref": "main", "repo": map[string]string{"full_name": "acme/widgets"}}}
		if number == 1 {
			answer["merged_at"], answer["merge_commit_sha"] = at, "merge"
		}
		_ = json.NewEncoder(w).Encode(answer)
	}})
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.mergeStateRetry = 10 * time.Millisecond
	o.githubAPI = server.URL
	// Compare the immediate effect of the read with the live fact before either outbox runs.
	o.holdOutbox = func(record.OutboxRow) bool { return true }
	startDaemon(t, cfg, o)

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
			pr, err := record.NewStore().PullRequest(ctx, tx, key)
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
	if rateLimited && !refused.Load() {
		t.Fatal("the start read did not encounter the rate limit")
	}
	if rateLimited && batchReads.Load() == 0 {
		t.Fatal("the fallback batch did not read the closed pull request")
	}
	kind := record.OutboxKindPullRequestBranchRead
	wantRows := outboxRowsOfKind(t, livePool, keys[1], kind)
	if wantRows != 1 {
		t.Fatalf("the live close queued %d branch reads, want one", wantRows)
	}
	if got := outboxRowsOfKind(t, bootPool, keys[1], kind); got != wantRows {
		t.Fatalf("the boot close queued %d branch reads; the live close queued %d", got, wantRows)
	}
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
	// The webhook uses the listener's shape: no closed_at. GitHub's updated_at can be at or after
	// the read's, since GitHub stamps it after closed_at.
	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "repo": "acme/widgets", "number": "2", "action": "closed",
		"merged": "false", "head_sha": "closed-head", "head_repo": "acme/widgets", "head_ref": claim.IssueBranch(keys[1]),
		"updated_at": at.Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	eventID := "close-webhook"
	publishDaemonGrantEnvelope(t, workflowJetStream(t, natsURL), "notifications.github.acme.widgets.pr.2", "github", eventID, string(payload))
	if !testwait.Holds(20*time.Second, 20*time.Millisecond, func() bool {
		applied, err := intake.Applied(ctx, bootPool, "github", []string{eventID})
		return err == nil && applied[eventID]
	}) {
		t.Fatal("the duplicate close webhook was not applied")
	}
	if got := outboxRowsOfKind(t, bootPool, keys[1], kind); got != wantRows {
		t.Fatalf("after the duplicate close webhook the boot queued %d branch reads, want %d", got, wantRows)
	}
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
	answer := closedAnswer(t, observedPull(t, cleanPull, "code", closedAt.Add(10*time.Second), false), closedAt)
	rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
	// Apply the close as a link read would: UpdatedAt from the read, ClosedAt from GitHub's
	// closed_at. The fences stay on updated_at, so the later webhook's updated_at is not late.
	applyFact(t, rig.pool, "github", "link-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86,
		HeadSHA: "code", UpdatedAt: closedAt.Add(10 * time.Second), ClosedAt: closedAt}, rig.w.handlers...)
	if at, pr := capturePhase(t, rig.pool); at != phase.Merging || pr.State != record.PullRequestClosed {
		t.Fatalf("after the link-read close: phase %s, state %s; want merging, closed", at, pr.State)
	}
	kind := record.OutboxKindPullRequestBranchRead
	if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", kind); got != 1 {
		t.Fatalf("the link-read close queued %d branch reads, want one", got)
	}
	// Deliver the webhook in the listener's shape: no closed_at, updated_at one second after
	// closed_at (GitHub stamps it after the close). It must be a repeat.
	applyFact(t, rig.pool, "github", "webhook-close", intake.PullRequestClosed{Repo: "acme/widgets", Number: 86,
		HeadSHA: "code", UpdatedAt: closedAt.Add(time.Second)}, rig.w.handlers...)
	if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", kind); got != 1 {
		t.Fatalf("after the duplicate webhook the outbox holds %d branch reads, want one", got)
	}
}

func TestAClosedPullRequestFromBeforeTheRunIsNotAnInRunClose(t *testing.T) {
	t.Parallel()
	for _, reader := range []string{"per-issue", "ladder", "batch"} {
		t.Run(reader, func(t *testing.T) {
			closedAt := captureHeadUpdated.Add(time.Hour)
			startedAt := closedAt.Add(time.Hour)
			updatedAt := startedAt.Add(time.Hour)
			answer := closedAnswer(t, observedPull(t, cleanPull, "code", updatedAt, false), closedAt)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(ctx, tx, "CAPTURE-1", 1, "CAPTURE-1", startedAt, false)
			}); err != nil {
				t.Fatal(err)
			}
			if err := readObservationReader(context.Background(), rig, reader); err != nil {
				t.Fatal(err)
			}
			at, pr := capturePhase(t, rig.pool)
			if pr != nil || at != phase.Merging {
				t.Fatalf("a close before the run, updated after it: phase %s, pull request %+v; want the old row removed and phase unchanged", at, pr)
			}
			if got := outboxRowsOfKind(t, rig.pool, "CAPTURE-1", record.OutboxKindPullRequestBranchRead); got != 0 {
				t.Fatalf("a close before the run queued %d branch reads, want none", got)
			}
		})
	}
}

func TestAFailedFallbackCloseRemainsOwed(t *testing.T) {
	t.Parallel()
	closedAt := captureHeadUpdated.Add(time.Minute)
	answer := closedAnswer(t, observedPull(t, cleanPull, "head-86", closedAt.Add(10*time.Second), false), closedAt)
	rig := newReadRig(t, func(t *testing.T, pool *store.Pool) {
		seedOnMain(t, pool, "CAPTURE-1", 86, phase.Merging, "retro", "U")
	}, func(int32) pullAnswer { return answer })
	rig.w.mergeStateRetry = time.Millisecond
	original := rig.w.handlers
	rig.w.handlers = append(append([]intake.Handler(nil), original...), &outboxFactHandler{err: errors.New("close transaction refused")})
	pr := recordedPull(t, rig.pool, "CAPTURE-1")
	rig.w.readOnceOnBase(*pr)
	key := baseReadKey(ghrepo.MustParse("acme/widgets"), "main")
	rig.w.readBase(context.Background(), key)
	if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != key {
		t.Fatalf("the failed close left its one-read batch %q, want it still owed by %q", held, key)
	}
	rig.w.handlers = original
	if !testwait.Holds(20*time.Second, 20*time.Millisecond, func() bool {
		rig.w.readBase(context.Background(), key)
		return recordedPull(t, rig.pool, "CAPTURE-1").State == record.PullRequestClosed
	}) {
		t.Fatal("the failed close was not retried")
	}
	if held, _ := rig.w.heldUnder(ownWork("CAPTURE-1")); held != "" {
		t.Fatalf("the settled close remains owed by %q", held)
	}
}
