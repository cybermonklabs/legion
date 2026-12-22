package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const heldReadTestKind record.OutboxKind = "pull_request_handoff_read"

func TestRestartRestoresHeldPullRequestReadsAfterAnOutage(t *testing.T) {
	t.Parallel()
	const (
		issue  = "CAPTURE-1"
		task   = "default"
		commit = "2222222222222222222222222222222222222222"
		kind   = "pull_request_handoff_read"
	)
	for _, tc := range []struct {
		name       string
		unrecorded bool
	}{
		{name: "unrecorded_pull_request", unrecorded: true},
		{name: "numbered_head_follow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			captureOnMain(phase.Implementing, "in_progress")(t, pool)
			if tc.unrecorded {
				if _, err := pool.Exec(ctx, "delete from pull_requests where issue = $1", issue); err != nil {
					t.Fatal(err)
				}
			}
			token := captureClaim(t, issue, claim.RoleImplementer)
			answer := currentAnswer
			answer.head = commit
			body := answer.json(86, issue, captureHeadUpdated.Add(time.Second))
			var available atomic.Bool
			var failed, recovered atomic.Int32
			github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/pulls":
					if !tc.unrecorded || r.URL.Query().Get("head") != "acme:legion/CAPTURE-1" {
						githubtest.Unexpected(t, w, r)
						return
					}
					if !available.Load() {
						failed.Add(1)
						http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
						return
					}
					recovered.Add(1)
					fmt.Fprint(w, "["+body+"]")
				case "/repos/acme/widgets/pulls/86":
					fmt.Fprint(w, body)
				case "/repos/acme/widgets/activity":
					if !available.Load() {
						failed.Add(1)
						w.Header().Set("Retry-After", "1")
						http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusTooManyRequests)
						return
					}
					recovered.Add(1)
					fmt.Fprint(w, "[]")
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			prior := readRuntime(pool, github.URL, quietLogger())
			result, err := complete(t, ctx, pool, "held-before-restart", intake.HandoffComplete{
				Issue: issue, Task: task, Generation: 1, Role: claim.RoleImplementer, Claim: token,
				Commit: commit, Summary: "implemented", HandoffRecord: "implement-before-restart", HandoffVersion: 1, RequireRecordedHead: true,
				Received: time.Now().UTC(),
			}, prior.handlers...)
			if err != nil || result.Refusal != nil || result.Duplicate {
				t.Fatalf("complete before restart = %+v, %v; want the report accepted and held", result, err)
			}
			// Model a report held by the previous release, before this kind of row existed.
			removed, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind = $2", issue, kind)
			if err != nil {
				t.Fatal(err)
			}
			read := func() (id int64, attempts int, nextAt time.Time) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select id, attempts, next_at from outbox
					where issue = $1 and kind = $2`, issue, kind).Scan(&id, &attempts, &nextAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				return id, attempts, nextAt
			}
			assertHeld := func() {
				t.Helper()
				if at, pr := capturePhase(t, pool); at != phase.Implementing ||
					(tc.unrecorded && pr != nil) || (!tc.unrecorded && (pr == nil || pr.HeadSHA != "code")) {
					t.Fatalf("during outage, got %s at %+v; want the pre-restart hold", at, pr)
				}
			}
			assertHeld()
			w := readRuntime(pool, github.URL, quietLogger())
			w.readIssuesAtStart(ctx)
			assertHeld()
			id, _, nextAt := read()
			if id == 0 {
				t.Fatalf("restart during the GitHub outage left the report held with no durable read (failed inline reads: %d)", failed.Load())
			}
			if got := failed.Load(); got != 0 {
				t.Fatalf("startup tried %d inline GitHub reads; want its first read to run from the outbox", got)
			}
			now := nextAt
			run := func(w *workflowRuntime) {
				t.Helper()
				runner := w.newOutbox(nil, nil, nil, nil, false)
				runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneDocuments }
				runner.now = func() time.Time { return now }
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			run(w)
			assertHeld()
			gotID, attempts, due := read()
			if gotID != id || attempts != 1 || !due.After(now) || failed.Load() != 1 {
				t.Fatalf("failed read left id=%d attempts=%d due=%s reads=%d; want the same row backing off after one failure", gotID, attempts, due, failed.Load())
			}
			w = readRuntime(pool, github.URL, quietLogger())
			w.readIssuesAtStart(ctx)
			if got, count, next := read(); got != id || count != attempts || !next.Equal(due) || failed.Load() != 1 {
				t.Fatalf("second restart changed the pending read: id=%d attempts=%d due=%s failures=%d", got, count, next, failed.Load())
			}
			available.Store(true)
			run(w)
			assertHeld()
			now = due
			run(w)
			if at, pr := capturePhase(t, pool); at != phase.Testing || pr == nil || pr.HeadSHA != commit {
				t.Fatalf("retry left the issue at %s with %+v; want testing at %s", at, pr, commit)
			}
			if got, _, _ := read(); got != 0 || recovered.Load() != 1 || removed.RowsAffected() != 1 {
				t.Fatalf("after recovery: queued read=%d, recovery calls=%d, original live enqueue=%d; want 0, 1, 1", got, recovered.Load(), removed.RowsAffected())
			}
		})
	}
}

func TestTheReadAfterAHandoffRebuildsALostPushToItsRecordedHead(t *testing.T) {
	t.Parallel()
	testHandoffPushRecovery(t, false)
}

func TestTheReadAfterAHandoffReplaysEachPushOccurrence(t *testing.T) {
	t.Parallel()
	testHandoffPushRecovery(t, true)
}

func testHandoffPushRecovery(t *testing.T, repeated bool) {
	t.Helper()
	ctx := t.Context()
	rig := newIdleRig(t)
	issue := rig.issue.Key
	branch := "legion/" + issue
	const parent = "1111111111111111111111111111111111111111"
	const head = "2222222222222222222222222222222222222222"
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.issues.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: issue, Repo: rig.issue.GitHubRepo, Number: 86, Branch: branch, Base: "main",
			State: record.PullRequestOpen, HeadSHA: parent, HeadUpdatedAt: captureHeadUpdated,
		})
	}); err != nil {
		t.Fatal(err)
	}
	answer := currentAnswer
	answer.head = head
	updated := captureHeadUpdated.Add(time.Second)
	pull := answer.json(86, issue, updated)
	activityOf := func(id int, kind, before, after string, at time.Time) string {
		return fmt.Sprintf(`{"id":%d,"activity_type":%q,"ref":%q,"before":%q,"after":%q,"timestamp":%q,"actor":{"login":%q,"type":"User"}}`,
			id, kind, "refs/heads/"+branch, before, after, at.Format(time.RFC3339), implementerLogin)
	}
	const firstID, returnID, secondID = 101, 102, 103
	first := activityOf(firstID, "push", parent, head, updated)
	activity := first
	var responseMu sync.Mutex
	var activityReads atomic.Int32
	github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		responseMu.Lock()
		defer responseMu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls":
			if r.URL.Query().Get("head") != "acme:"+branch || r.URL.Query().Get("state") != "open" {
				githubtest.Unexpected(t, w, r)
				return
			}
			fmt.Fprint(w, "["+pull+"]")
		case "/repos/acme/widgets/pulls/86":
			fmt.Fprint(w, pull)
		case "/repos/acme/widgets/activity":
			if r.URL.Query().Get("ref") != "refs/heads/"+branch {
				githubtest.Unexpected(t, w, r)
				return
			}
			activityReads.Add(1)
			fmt.Fprint(w, "["+activity+"]")
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	w := rig.w
	w.githubAPI, w.tokens, w.etags = github.URL, outboxTokens{}, githubrest.NewETags(etagBytes)
	w.engine = workflow.New(w.records, workflow.Config{Project: w.projectID, Repositories: testRepositories}, w.log, w.workflowCore)
	w.handlers = []intake.Handler{w.engine}
	w.handedOff = newWakeSetBy(compareTaskReads)

	var firstFact string
	pushEvents := "push-read:" + w.dispatchProject + ":%"
	backAt := updated.Add(time.Second)
	if repeated {
		// The first occurrence arrived only through the reader. A genuine push and
		// synchronize then turn the branch back to A before the next handoff.
		if _, err := w.readIssuePullRequest(ctx, issue, ""); err != nil {
			t.Fatal(err)
		}
		if err := rig.pool.QueryRow(ctx, `select event_id from processed_events where source = 'github' and event_id like $1`, pushEvents).Scan(&firstFact); err != nil {
			t.Fatalf("read the first recovered push: %v", err)
		}
		ref := pullReadOf(rig.issue.GitHubRepo, 86)
		firstHead, err := w.pullRequestRow(ctx, ref)
		if err != nil || firstHead == nil || firstHead.HeadSHA != head || firstHead.Run != nil {
			t.Fatalf("first push recovery = %+v, %v; want a completed history at B", firstHead, err)
		}
		returnPush := intake.Push{Repo: rig.issue.GitHubRepo, Branch: branch, Before: head, After: parent, Pusher: implementerLogin, Sender: implementerLogin}
		applyFact(t, rig.pool, "github", "real-return-push", returnPush, w.handlers...)
		applyFact(t, rig.pool, "github", "real-return-synchronize", intake.PullRequestSynchronized{
			Repo: rig.issue.GitHubRepo, Number: 86, Branch: branch, Before: head, HeadSHA: parent, Sender: implementerLogin, UpdatedAt: backAt,
		}, w.handlers...)
		returned, err := w.pullRequestRow(ctx, ref)
		if err != nil || returned == nil || returned.HeadSHA != parent || returned.Run != nil {
			t.Fatalf("return = %+v, %v; want a completed history back at A", returned, err)
		}
		// Same actor, same before/after pair, but a different GitHub activity ID.
		// The push and synchronize for this new occurrence never reach the daemon.
		responseMu.Lock()
		pull = answer.json(86, issue, backAt)
		activity = strings.Join([]string{activityOf(secondID, "push", parent, head, backAt),
			activityOf(returnID, "force_push", head, parent, backAt), first}, ",")
		responseMu.Unlock()
	}
	beforeHandoff := activityReads.Load()

	grants := credential.New(nil)
	worker := rig.machine.Claim()
	if err := rig.machine.Handle(ctx, supervise.RequestRegister{
		Claim: worker.Token, Generation: worker.Generation, Session: worker.Session, SessionFile: worker.SessionFile,
		CapabilityHash: []byte("implementer-capability"), PluginContract: worker.PluginContract,
	}); err != nil {
		t.Fatalf("authenticate the implementer's existing session: %v", err)
	}
	worker = rig.machine.Claim()
	grant, err := grants.Mint(worker)
	if err != nil {
		t.Fatal(err)
	}
	handoffs := &fleetHandoffs{handoffs: make(map[string]dispatch.Handoff)}
	handler := api.NewServer("127.0.0.1", 0, api.Options{
		Steps: config.DesignGateRootIssues.Steps(), Supervisor: rig.sup, Project: w.projectID, DispatchProject: w.dispatchProject,
		Pool: rig.pool, Record: w.records, Controller: rig.st, Grants: grants, Dispatch: handoffs,
		Handlers: w.handlers, Completions: completionRunner(rig.pool, w.engine),
		Tokens: outboxTokens{}, GitHubAPI: github.URL, HandoffCompleted: w.handoffCompleted, Log: w.log,
	}).Handler
	request, err := json.Marshal(api.HandoffCompleteRequest{
		GrantID: grant.ID, Commit: head, Summary: "implemented", Report: handoffs.report("implement", worker.Session),
	})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(request)))
	if response.Code != http.StatusOK {
		t.Fatalf("the implementation completed with HTTP %d: %s", response.Code, response.Body)
	}
	ref := pullReadOf(rig.issue.GitHubRepo, 86)
	recorded, err := w.pullRequestRow(ctx, ref)
	if err != nil || recorded == nil || recorded.HeadSHA != head || recorded.Run == nil || recorded.Run.Anchor.HeadSHA != parent || activityReads.Load() != beforeHandoff {
		t.Fatalf("before the queued read, pull request = %+v, error %v, activity reads %d; want the API's head with its push still missing",
			recorded, err, activityReads.Load())
	}
	unresolved := *recorded
	readCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	reads, ok := w.handedOff.take(readCtx)
	if !ok || len(reads) != 1 || reads[0].issue != issue {
		t.Fatalf("the completion queued %v, open=%t; want one read of %s", reads, ok, issue)
	}
	read := reads[0]
	if _, err := w.readIssuePullRequest(ctx, read.issue, read.task); err != nil {
		t.Fatal(err)
	}
	recorded, err = w.pullRequestRow(ctx, ref)
	if err != nil || recorded == nil || recorded.HeadSHA != head || recorded.Run != nil ||
		!slices.ContainsFunc(recorded.Moves, func(move record.Move) bool { return move.Before == parent && move.SHA == head && move.Pushed }) ||
		activityReads.Load() != beforeHandoff+1 {
		t.Fatalf("after the queued read, pull request = %+v, error %v, activity reads %d; want the lost push recorded and its head run closed",
			recorded, err, activityReads.Load())
	}
	if _, err := w.readIssuePullRequest(ctx, read.issue, read.task); err != nil {
		t.Fatal(err)
	}
	if got := activityReads.Load(); got != beforeHandoff+1 {
		t.Fatalf("a later read with no move left waiting read activity %d times; want %d", got, beforeHandoff+1)
	}
	if repeated {
		// Re-read the same GitHub activity from the earlier snapshot where B was
		// still unresolved. The persisted activity receipt, not the now-closed run,
		// must suppress the second fact.
		client, detail, err := w.readPullRequest(ctx, unresolved)
		if err != nil {
			t.Fatal(err)
		}
		if again, err := w.headPushes(ctx, client, unresolved, head, detail.baseRepository()); err != nil || len(again) != 0 || activityReads.Load() != beforeHandoff+2 {
			t.Fatalf("repeated activity returned %v, %v after %d activity reads; want another read without another fact", again, err, activityReads.Load())
		}
		var secondFact string
		if err := rig.pool.QueryRow(ctx, `select event_id from processed_events
			where source = 'github' and event_id like $1 and event_id <> $2`, pushEvents, firstFact).Scan(&secondFact); err != nil {
			t.Fatalf("read the second recovered occurrence of the same push: %v", err)
		}
		duplicate, err := intake.ApplyFact(ctx, rig.pool, "github", secondFact, intake.Push{
			Repo: rig.issue.GitHubRepo, Branch: branch, Before: parent, After: head, Pusher: implementerLogin, Sender: implementerLogin,
			ActivityID: secondID, ActivityAt: backAt,
		}, w.handlers...)
		if err != nil || !duplicate.Duplicate {
			t.Fatalf("the same activity again = %+v, %v; want a duplicate", duplicate, err)
		}
		var count int
		if err := rig.pool.QueryRow(ctx, `select count(*) from processed_events where source = 'github' and event_id like $1`, pushEvents).Scan(&count); err != nil || count != 2 {
			t.Fatalf("after the activity replay: %d recovered push facts, %v; want exactly two distinct occurrences", count, err)
		}
	}
}

func TestAHeldPullRequestReadCanStartTheTesterAfterIdleRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newIdleRig(t)
	issue := rig.issue.Key
	const head = "2222222222222222222222222222222222222222"
	if _, err := rig.pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatalf("seed the issue's admission slot: %v", err)
	}

	answer := currentAnswer
	answer.head = head
	body := answer.json(86, issue, captureHeadUpdated.Add(time.Second))
	var available atomic.Bool
	var failed, recovered atomic.Int32
	github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls":
			if r.Method != http.MethodGet || r.URL.Query().Get("head") != "acme:legion/"+issue || r.URL.Query().Get("state") != "open" {
				githubtest.Unexpected(t, w, r)
				return
			}
			if !available.Load() {
				failed.Add(1)
				http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
				return
			}
			recovered.Add(1)
			fmt.Fprint(w, "["+body+"]")
		case "/repos/acme/widgets/pulls/86":
			fmt.Fprint(w, body)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	w := rig.w
	w.githubAPI, w.tokens, w.etags = github.URL, outboxTokens{}, githubrest.NewETags(etagBytes)
	w.engine = workflow.New(w.records, workflow.Config{Project: w.projectID, Repositories: testRepositories}, w.log, w.workflowCore)
	w.handlers = []intake.Handler{w.engine}
	result, err := complete(t, ctx, rig.pool, "held-before-release", intake.HandoffComplete{
		Issue: issue, Task: "default", Generation: rig.issue.Generation, Role: claim.RoleImplementer, Claim: rig.token,
		Commit: head, Summary: "implemented", HandoffRecord: "implement-before-release", HandoffVersion: 1, RequireRecordedHead: true,
		Received: time.Now().UTC(),
	}, w.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate {
		t.Fatalf("complete before release = %+v, %v; want the report accepted and held", result, err)
	}

	runner := w.newOutbox(nil, rig.sup, rig.st, nil, false)
	runner.engine = w.engine
	now := time.Now().UTC()
	runner.now = func() time.Time { return now }
	rows, err := runner.listDue(ctx, issue, []record.OutboxKind{heldReadTestKind}, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the held report queued %d due reads, %v; want one", len(rows), err)
	}
	read := rows[0]
	// First establish a real backoff under either lane assignment. Recovery below runs Documents.
	if err := runner.runRow(ctx, read); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var retryAt time.Time
	if err := rig.pool.QueryRow(ctx, `select attempts, next_at from outbox where id = $1`, read.ID).Scan(&attempts, &retryAt); err != nil {
		t.Fatalf("read the held report's retry: %v", err)
	}
	if attempts != 1 || !retryAt.After(now) || failed.Load() != 1 {
		t.Fatalf("failed read left attempts=%d due=%s failed calls=%d; want one failure and a future retry", attempts, retryAt, failed.Load())
	}

	rig.rt.ScriptIssuePod(issue, releasedPodUID)
	// The release runtime reports that it took the old pod; reflect that in its pod lookup.
	rig.runner.podEnded = func(_ context.Context, issues []string) {
		for _, key := range issues {
			rig.rt.ScriptIssuePod(key, "")
		}
	}
	rig.runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle }
	w.releaseIdlePod(ctx, issue)
	rig.drain(t)
	_, teardowns := rig.rt.reads()
	releases, marked := len(rig.records(t).Releases), rig.marked(t)
	if got := rig.machine.Claim(); !got.Released() || teardowns != 1 || releases != 1 || marked {
		t.Fatalf("with the read backed off, claim=%s by %s, teardowns=%d, releases=%d, marked=%t; want a completed, recorded idle release",
			got.State, got.SuspendedBy, teardowns, releases, marked)
	}
	if pod, known := rig.rt.IssuePod(issue); !known || pod != "" {
		t.Fatalf("pod after release = %q (known=%t); want no pod", pod, known)
	}

	testerStart := func() (count int, id int64, task string) {
		t.Helper()
		if err := rig.pool.QueryRow(ctx, `select count(*), coalesce(max(id), 0), coalesce(max(payload->>'task'), '')
			from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
				and payload->>'role' = 'tester' and payload->>'phase' = 'testing'`, issue).Scan(&count, &id, &task); err != nil {
			t.Fatalf("read the queued tester start: %v", err)
		}
		return count, id, task
	}
	run := func(lane record.OutboxLane) {
		t.Helper()
		runner.runs = func(candidate record.OutboxLane) bool { return lane == candidate }
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if count, _, _ := testerStart(); count != 0 {
		t.Fatalf("before GitHub recovered, queued %d tester starts; want none", count)
	}
	available.Store(true)
	now = retryAt
	run(record.LaneDocuments)
	count, startID, task := testerStart()
	if count != 1 || !strings.Contains(task, "Handoff commit: "+head+".") || recovered.Load() != 1 {
		t.Fatalf("Documents recovery queued %d tester starts with task %q and %d successful list reads; want one start at %s after one read",
			count, task, recovered.Load(), head)
	}
	if got := outboxRowsOfKind(t, rig.pool, issue, heldReadTestKind); got != 0 {
		t.Fatalf("after recovery, %d held reads remain; want none", got)
	}

	const nextPod = "pod-for-the-tester"
	tester := mustClaimToken(t, issue, claim.RoleTester)
	rig.rt.InPod = true
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(tester, issue, nextPod)})
	now = time.Now().UTC().Add(time.Minute)
	run(record.LaneLifecycle)
	machine, found := rig.sup.Machine(tester)
	if !found {
		t.Fatal("the recovered start did not create the tester's claim")
	}
	got := machine.Claim()
	if got.State != supervise.StateLaunching || got.LastStartRow != startID || got.Pending == nil ||
		got.Pending.Phase != phase.Testing || got.Pending.Task != task ||
		got.Locator == nil || got.Locator.Sandbox == nil || got.Locator.Sandbox.PodUID != nextPod {
		t.Fatalf("tester after start row %d = %+v; want it launching in %s with the queued testing task", startID, got, nextPod)
	}
	if count, _, _ := testerStart(); count != 0 {
		t.Fatalf("after the tester launched, %d tester starts remain; want none", count)
	}

	// Replay the original payload through PostgreSQL and Documents after its first row settled.
	payload, err := record.DecodeOutboxPayload(read)
	if err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, rig.pool, w.records, mustOutboxRow(t, issue, payload, now))
	run(record.LaneDocuments)
	if count, _, _ := testerStart(); count != 0 {
		t.Fatalf("replaying the held read queued %d more tester starts; want none", count)
	}
	run(record.LaneLifecycle)
	spawns := 0
	for _, call := range rig.rt.CallsOf("Spawn") {
		if call.Spec.Claim == tester {
			spawns++
		}
	}
	remaining := outboxRowsOfKind(t, rig.pool, issue, heldReadTestKind)
	if got := machine.Claim(); spawns != 1 || got.LastStartRow != startID || remaining != 0 {
		t.Fatalf("after replay, tester spawns=%d last start=%d held reads=%d; want one spawn from row %d and no held read",
			spawns, got.LastStartRow, remaining, startID)
	}
}

func runHeldPullRequestReads(t *testing.T, w *workflowRuntime) {
	t.Helper()
	runner := w.newOutbox(nil, nil, nil, nil, false)
	rows, err := runner.listDue(t.Context(), "", []record.OutboxKind{heldReadTestKind}, runner.now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := runner.runRow(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
}
