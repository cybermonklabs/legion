package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	mergeWakeGateLatest   = 4
	mergeWakeGateApproved = 3
	mergeWakeAttempt      = "3b0c6d1e-7a2f-4e8b-9c41-2f5e8d7a6b10"
	mergeWakeUndelivered  = "outbox merge-queue removal finished undelivered"
	mergeWakeEvent        = 41
	mergeWakeRevision     = 7
)

// mergeWake is a task-imported issue whose current merger attempt is pinned to one open pull
// request, and the merge-queue removal Dispatch's
// pull_request.dequeued event (mergeWakeEvent) owes its merger. It is the shape of the base line's
// nativeMergerWake (native_merger_wake_test.go), so the two branches assert the same wake.
type mergeWake struct {
	key      string
	task     string
	session  string
	st       *store.Store
	out      *outbox
	tasks    dispatch.TaskWorkflowClient
	client   *dispatch.HTTPClient
	workers  *issueRig
	work     *workflowRuntime
	observed *dequeueLaunchClient
	server   http.Handler
	roles    *holderPublisher
	received chan listenerwire.SendRequest
	removal  record.MergeQueueRemoval
}

// newMergeWake builds the issue. With launched, the merger attempt also has a current launch whose
// registered session is f.session.
func newMergeWake(t *testing.T, launched bool) *mergeWake {
	t.Helper()
	ctx := t.Context()
	const number = 655
	const earlierSession = "ses-merger-before-release"
	head := dequeueHead(number)
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	key := createScratchDispatchIssue(t, board.base, "legion")
	dispatchCallAs(t, board.base, http.MethodPut, "/api/v1/projects/LEGION/default-repository",
		map[string]any{"repo": startedAgainRepo}, nil, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+key,
		map[string]any{"status": "in_progress"}, nil, asPerson)
	client := typedPlanDispatchClient(t, config.Config{Project: "LEGION", DispatchURL: board.base})
	provider, err := pgxpool.New(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(provider.Close)
	if _, err := provider.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_complete,
		 title, url, event_at, checked_at, verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
		values ($1, $2, $3, $4, 'main', 'open', $5, 'title_body', true,
		 $5, $6, now(), now(), $1, $3, now())`, startedAgainRepo, number, head, claim.IssueBranch(key), key,
		fmt.Sprintf("https://github.com/%s/pull/%d", startedAgainRepo, number)); err != nil {
		t.Fatal(err)
	}

	st, _ := storeBefore(t, migrationsFrom(t, "_task_workflow_imports.up.sql")...)
	pool, records := st.Pool(), record.NewStore()
	workers := newIssueRig(t)
	workers.sup.store, workers.sup.deps.Store = st, st
	workers.sup.deps.TaskClaim, workers.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	workers.sup.deps.Specs = dequeuePlacementSpecs{}
	oldToken := mustClaimToken(t, key, claim.RoleMerger)
	branch := claim.IssueBranch(key)
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		if _, err := tx.Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, 'LEGION', 'A merger whose pull request leaves the merge queue', 'merging', 1, 'retro', 'A', 1, true, 'retro', $2, 'main', $2)`,
			key, startedAgainRepo); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`,
			workers.project, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, key); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into claims
			(token, project, tree, issue, role, generation, session, session_file, state, serving_generation, served_entry, given_entry,
			tree_epoch, plugin_contract, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $3, 'merger', 1, $4, '/sessions/merger-before-release.jsonl', 'queued', 1, 1, 1, 1, 0, null, 0, 0, 0, 0)`,
			oldToken, workers.project, key, earlierSession); err != nil {
			return err
		}
		pr := mergeWakePullRequest(key, number, head)
		pr.Generation, pr.HeadUpdatedAt = 1, time.Now().UTC()
		if err := putLegacyOpenPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into step_starts
			(issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, given_task, branch, role,
			 pr_repo, pr_number, start_commit, record)
			values ($1, 1, 'default', 'merge', 0, 1, $2, now(), 'open', 1, 'Merge the assigned pull request.',
			 'Merge the assigned pull request.', $3, 'merger', $4, $5, $6,
			 jsonb_build_object('id', $7::text, 'role', 'merger', 'generation', 1, 'startCommit', $6::text))`,
			key, oldToken, branch, startedAgainRepo, number, head, mergeWakeAttempt)
		return err
	})
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	received := make(chan listenerwire.SendRequest, 4)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg listenerwire.SendRequest
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" || json.NewDecoder(r.Body).Decode(&msg) != nil {
			t.Errorf("unexpected Envoy request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		received <- msg
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(listener.Close)
	roles := &holderPublisher{}
	roles.holdBy(func() string { return earlierSession })
	out := &outbox{pool: pool, records: records, dispatch: client, supervisor: workers.sup, notices: roles,
		reportSender: notify.New(listener.URL, "").Send, log: quietLogger(), now: time.Now,
		project: workers.project, dispatchProject: "LEGION", gatedSteps: config.DesignGateRootIssues.Steps()}
	tasks, ok := out.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		t.Fatal("the scratch Dispatch client holds no task custody")
	}
	engine := workflow.New(records, workflow.Config{Project: workers.project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester}, quietLogger(), workflowtest.Core)
	observed := &dequeueLaunchClient{HTTPClient: client}
	work := &workflowRuntime{pool: pool, records: records, engine: engine, bootStore: st, dispatch: observed, outbox: out,
		projectID: workers.project, dispatchProject: "LEGION", log: quietLogger()}
	if err := work.prepareTaskWorkflow(ctx, key); err != nil {
		t.Fatal(err)
	}
	view := readTypedPlan(t, client, key)
	a, found := taskAttemptOf(view, mergeWakeAttempt)
	if !found || !a.Current || a.Definition.Role != string(claim.RoleMerger) ||
		a.Definition.Repository != startedAgainRepo || a.Definition.PullRequest != number {
		t.Fatalf("Dispatch imported merger %+v, found %t, want the current attempt pinned to %s#%d", a, found, startedAgainRepo, number)
	}
	if slot := typedPlanSlot(t, view, a.Task); slot.Attempt != mergeWakeAttempt || !slot.LaunchReady {
		t.Fatalf("selected merge task = %+v, want the imported attempt to be launch-ready", slot)
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: workers.sup, BootTokens: api.NewBootTokens(st),
		Project: workers.project, DispatchProject: "LEGION", Pool: pool, Record: records, Trees: st, Dispatch: client,
		Pause: retroLaunchPause{store: st}, Log: quietLogger()}).Handler
	f := &mergeWake{key: key, task: a.Task, st: st, out: out, tasks: tasks, client: client,
		workers: workers, work: work, observed: observed, server: server, roles: roles, received: received,
		removal: record.MergeQueueRemoval{Event: mergeWakeEvent, Repo: startedAgainRepo, Number: number, Head: head, Reason: "CI_FAILURE"}}
	if launched {
		f.session = f.currentSession(t, "ses-merger-after-boot")
		if spawn := workers.rt.CallsOf("Spawn"); len(spawn) != 1 || spawn[0].Spec.Claim == oldToken {
			t.Fatalf("native reconciliation started %+v, want one new merger process", spawn)
		}
	}
	return f
}

func mergeWakePullRequest(key string, number int, head string) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: startedAgainRepo,
		Number: number, Branch: claim.IssueBranch(key), Base: "main", HeadSHA: head, Failing: []string{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
}

func (f *mergeWake) slot(t *testing.T) dispatch.WorkflowTaskSlot {
	t.Helper()
	return typedPlanSlot(t, readTypedPlan(t, f.client, f.key), f.task)
}

// currentSession runs native reconciliation for the merge task's current attempt. When it starts a
// merger process, that process registers as session and readies. It returns the session of the
// attempt's latest launch.
func (f *mergeWake) currentSession(t *testing.T, session string) string {
	t.Helper()
	ctx := t.Context()
	before := len(f.workers.rt.CallsOf("Spawn"))
	// A reopened task first takes its next attempt, then launches it: a pass or two of reconciliation.
	for pass := 0; pass < 3; pass++ {
		if err := f.work.launchSelectedTask(ctx, readTypedPlan(t, f.client, f.key), f.slot(t)); err != nil {
			t.Fatal(err)
		}
		if spawn := f.workers.rt.CallsOf("Spawn"); len(spawn) > before {
			f.register(t, spawn[len(spawn)-1].Spec, session)
			break
		}
		if f.slot(t).Attempt == mergeWakeAttempt {
			break
		}
	}
	// A next attempt can reuse the task's claim: the runtime resumes the claim's agent session in a
	// new generation, without a Spawn, and that generation registers as the same session.
	if launch := f.latestLaunch(t); launch.Session == "" && launch.ProcessGeneration != 0 {
		worker, found, err := f.st.ReadClaim(ctx, launch.Claim)
		if err != nil || !found || worker.Session == "" {
			t.Fatalf("the resumed merger claim reads %+v, found %t, %v, want its agent session", worker, found, err)
		}
		calls := f.workers.rt.CallsOf("Resume")
		for i := len(calls) - 1; i >= 0; i-- {
			if spec := calls[i].Spec; spec.Claim == launch.Claim && spec.Generation == launch.ProcessGeneration && spec.BootToken != "" {
				f.register(t, spec, worker.Session)
				break
			}
		}
	}
	launch := f.latestLaunch(t)
	if launch.Session == "" || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		t.Fatalf("saved merger launch = %+v, want a registered process and session", launch)
	}
	return launch.Session
}

func (f *mergeWake) register(t *testing.T, spec runtime.SpawnSpec, session string) {
	t.Helper()
	ctx := t.Context()
	f.workers.conns.Register(spec.Claim, fake.NewConn())
	postDequeueRegistration(t, f.server, spec, session)
	machine, ok := f.workers.sup.Machine(spec.Claim)
	if !ok {
		t.Fatal("the registered merger has no machine")
	}
	if err := machine.Handle(ctx, supervise.RequestReady{Claim: spec.Claim, Generation: spec.Generation, Session: session}); err != nil {
		t.Fatal(err)
	}
	slot := f.slot(t)
	if !slot.LaunchReady || slot.Attempt == "" {
		t.Fatalf("the confirmed launch lost its ready slot after registration: %+v", slot)
	}
	if err := f.work.launchSelectedTask(ctx, readTypedPlan(t, f.client, f.key), slot); err != nil {
		t.Fatal(err)
	}
	if f.observed.session != session || f.observed.err != nil {
		t.Fatalf("native reconciliation confirmed session %q (want %q), response %v", f.observed.session, session, f.observed.err)
	}
}

func (f *mergeWake) latestLaunch(t *testing.T) store.SavedTaskLaunch {
	t.Helper()
	slot := f.slot(t)
	launch, saved, err := f.st.LatestTaskLaunch(t.Context(), f.key, slot.Key, slot.Attempt)
	if err != nil || !saved {
		t.Fatalf("read the merger's latest launch: %+v, found %t, %v", launch, saved, err)
	}
	return launch
}

// bootedOutbox is the outbox executor a restarted daemon builds over the same records.
func (f *mergeWake) bootedOutbox() *outbox {
	o := f.out
	return &outbox{pool: o.pool, records: o.records, dispatch: o.dispatch, supervisor: o.supervisor, notices: o.notices,
		reportSender: o.reportSender, log: o.log, now: o.now, project: o.project, dispatchProject: o.dispatchProject,
		gatedSteps: o.gatedSteps}
}

func (f *mergeWake) closeTask(t *testing.T, releaseID func(dispatch.WorkflowTaskSlot) string) {
	t.Helper()
	slot := f.slot(t)
	if _, err := f.tasks.CloseTaskRelease(t.Context(), f.key, slot.Key, dispatch.TaskReleaseClose{
		ReleaseID: releaseID(slot), TeamRun: slot.TeamRun, Attempt: slot.Attempt,
	}); err != nil {
		t.Fatal(err)
	}
	if closed := f.slot(t); closed.ClosedAt == nil {
		t.Fatalf("the release left the merge task open: %+v", closed)
	}
}

// requireNothingSent fails unless no notice reached any session and none went to the legacy role topic.
func (f *mergeWake) requireNothingSent(t *testing.T, when string) {
	t.Helper()
	if attempts, _ := f.roles.snapshot(); len(f.received) != 0 || attempts != 0 {
		t.Fatalf("%s: %d session notices and %d role-topic publishes, want none", when, len(f.received), attempts)
	}
}

// requireToldOnce fails unless exactly one live-only notice of the removal reached session, with
// the base text, the key the outbox row names, and nothing on the legacy role topic: the fields the
// base line's requireToldOnce asserts.
func (f *mergeWake) requireToldOnce(t *testing.T, session string) listenerwire.SendRequest {
	t.Helper()
	if len(f.received) != 1 {
		t.Fatalf("the merger's current session received %d notices, want exactly one", len(f.received))
	}
	msg := <-f.received
	if msg.TargetSession != session || msg.Message != f.removal.Message(f.key, startedAgainRepo) ||
		msg.IdempotencyKey == "" || msg.Handoff == nil || *msg.Handoff {
		t.Fatalf("the dequeue notice was %+v, want one live-only notice to %s", msg, session)
	}
	f.requireNothingSent(t, "after the one notice")
	return msg
}

// closeGate closes the tree's design gate: the spec's latest version is newer than its approved one.
// This line holds an unstarted merger's launch for a closed gate (mergerWaitsForTheDesignGate), so
// the gate closes after the merger launched; the wake of that assigned merger must not wait for it.
func (f *mergeWake) closeGate(t *testing.T) {
	t.Helper()
	approved := mergeWakeGateApproved
	putOutboxGate(t, f.out.pool, f.out.records, record.DesignGate{Issue: f.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + f.key,
		LatestVersion: mergeWakeGateLatest, ApprovedVersion: &approved, EverOpened: true})
	f.requireTreeGateClosed(t)
}

// requireTreeGateClosed fails unless the tree's spec gate row is read and that gate is closed.
func (f *mergeWake) requireTreeGateClosed(t *testing.T) {
	t.Helper()
	var gate record.TreeGate
	if err := store.Transact(t.Context(), f.out.pool, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := record.ReadTreeGates(ctx, tx, f.out.records, []record.Issue{{Key: f.key, Tree: f.key}}, f.out.gatedSteps)
		gate = gates[f.key]
		return err
	}); err != nil {
		t.Fatal(err)
	}
	row, registered := gate.Rows[record.DesignStepSpec]
	if !registered || row.LatestVersion != mergeWakeGateLatest || row.ApprovedVersion == nil ||
		*row.ApprovedVersion != mergeWakeGateApproved || gate.Open() {
		t.Fatalf("the design gate of tree %s is %+v (registered %t, open %t), want the spec gate read and closed", f.key, row, registered, gate.Open())
	}
}

func mergeWakeLogs(o *outbox) *bytes.Buffer {
	logs := &bytes.Buffer{}
	o.log = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// requireMergeWakeLogged fails unless the outbox logged msg, with why when why is not empty.
func requireMergeWakeLogged(t *testing.T, logs *bytes.Buffer, msg, why string) {
	t.Helper()
	var seen []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) != nil {
			continue
		}
		if entry["msg"] == msg && (why == "" || entry["why"] == why) {
			return
		}
		seen = append(seen, entry)
	}
	t.Fatalf("the outbox logged %v, want %q with why %q", seen, msg, why)
}

// A running project release holds the removal: the merger is told nothing. Once the boot ends the
// release, the removal reaches the merger's current launch session once, and a closed design gate
// does not hold it.
func TestADispatchDequeueReachesTheCurrentMergerOnceAfterAProjectReleaseAndBoot(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	ctx := t.Context()
	f.closeGate(t)
	row := mustOutboxRow(t, f.key, f.removal, time.Now())
	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	err = f.out.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its project to resume") {
		t.Fatalf("the dequeue notice during project release %d = %v, want it held for the project to resume", release.ID, err)
	}
	f.requireNothingSent(t, "during the project release")
	if ended, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil || ended != 1 {
		t.Fatalf("the boot ended %d project releases, %v, want release %d ended", ended, err, release.ID)
	}
	if err := f.bootedOutbox().mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice after the boot = %v, want it delivered", err)
	}
	f.requireToldOnce(t, f.session)
	f.requireTreeGateClosed(t)
}

// A project release that closes the merger's task holds the removal; it is not dropped (the base
// line dropped it at merge_queue_removal.go:137). When the release ends and the boot reopens the
// task, the removal reaches the session of the merger's launch after the release, once.
func TestADispatchDequeueWhileAProjectReleaseHoldsTheMergersTaskClosedIsDeliveredOnceAfterTheReleaseEnds(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	ctx := t.Context()
	row := mustOutboxRow(t, f.key, f.removal, time.Now())
	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	f.closeTask(t, func(slot dispatch.WorkflowTaskSlot) string {
		return taskReleaseID("project", release.ID, f.key, f.key, slot)
	})
	err = f.out.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "project release that closed its merger's task") {
		t.Fatalf("the dequeue notice while the project release holds the task closed = %v, want it held for that release", err)
	}
	f.requireNothingSent(t, "while the project release holds the task closed")
	if _, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil {
		t.Fatal(err)
	}
	stopped, err := readReleaseStoppedClaims(ctx, f.st, f.out.project, nil, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	f.work.releaseStopped = stopped
	snapshot, err := f.tasks.WorkflowSnapshot(ctx, f.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.work.resumeProjectTaskReleases(ctx, f.tasks, snapshot); err != nil {
		t.Fatal(err)
	}
	if reopened := f.slot(t); reopened.ClosedAt != nil {
		t.Fatalf("the boot left the project release's task closed: %+v", reopened)
	}
	if reopened := f.slot(t); reopened.Attempt == mergeWakeAttempt {
		t.Fatalf("the reopened merge task still names attempt %s, want a next attempt", reopened.Attempt)
	}
	err = f.bootedOutbox().mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the held dequeue notice before the reopened task's merger launched = %v, want it held for that launch", err)
	}
	f.requireNothingSent(t, "before the reopened task's merger launched")
	session := f.currentSession(t, "ses-merger-after-release")
	if launch := f.latestLaunch(t); launch.Attempt == mergeWakeAttempt || launch.Session != session {
		t.Fatalf("the merger's launch after the release is %+v, want the next attempt's launch at %s", launch, session)
	}
	if err := f.bootedOutbox().mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice after the release ended = %v, want it delivered", err)
	}
	f.requireToldOnce(t, session)
}

// A held removal whose release ended without reopening the merger's task ends with its reason: it
// is not held forever.
func TestADispatchDequeueHeldByAReleaseThatEndsWithoutReopeningTheTaskEndsWithItsReason(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	ctx := t.Context()
	row := mustOutboxRow(t, f.key, f.removal, time.Now())
	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	f.closeTask(t, func(slot dispatch.WorkflowTaskSlot) string {
		return taskReleaseID("project", release.ID, f.key, f.key, slot)
	})
	if err := f.out.mergeQueueRemoval(ctx, row, f.removal); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the dequeue notice while the project release runs = %v, want it held", err)
	}
	if _, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil {
		t.Fatal(err)
	}
	if still := f.slot(t); still.ClosedAt == nil {
		t.Fatalf("the merge task reopened without the boot's resume: %+v", still)
	}
	booted := f.bootedOutbox()
	logs := mergeWakeLogs(booted)
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice of a task the ended release left closed = %v, want it ended with its reason", err)
	}
	requireMergeWakeLogged(t, logs, mergeWakeUndelivered, "the project release that closed the merger's task ended without reopening it")
	f.requireNothingSent(t, "after the release ended without reopening the task")
}

// A task closed by a stop that is not a project release does not reopen by itself, so its removal
// is not held: it ends with its reason.
func TestADispatchDequeueOnATaskAnotherStopClosedIsNotDelivered(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	ctx := t.Context()
	f.closeTask(t, func(slot dispatch.WorkflowTaskSlot) string { return outsideTeamTaskReleaseID(f.key, f.key, slot) })
	logs := mergeWakeLogs(f.out)
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a task another stop closed = %v, want it finished undelivered", err)
	}
	requireMergeWakeLogged(t, logs, mergeWakeUndelivered, "the merger's task is closed by a stop that is not a project release")
	f.requireNothingSent(t, "after another stop closed the task")
}

// The merger's imported claim failed before the merger attempt launched: the removal waits for the
// launch while the claim is queued, and once the claim has failed it ends with nobody told.
func TestADispatchDequeueOfAMergerWhoseClaimFailedBeforeItsLaunchIsNotTold(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, false)
	ctx := t.Context()
	err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the dequeue notice of a queued merger = %v, want it held for the merger's launch", err)
	}
	if _, err := f.out.pool.Exec(ctx, `update claims set state = 'failed' where issue = $1 and role = 'merger'`, f.key); err != nil {
		t.Fatal(err)
	}
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a failed merger = %v, want it finished undelivered", err)
	}
	f.requireNothingSent(t, "after the merger's claim failed")
}

// The merger's claim failed after its launch: the removal ends with nobody told; a failed claim is
// not woken.
func TestADispatchDequeueOfAMergerWhoseClaimFailedAfterItsLaunchIsNotTold(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	ctx := t.Context()
	launch := f.latestLaunch(t)
	failed, found, err := f.st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || failed.State == supervise.StateFailed {
		t.Fatalf("the launched merger's claim reads %+v, found %t, %v, want a live claim", failed, found, err)
	}
	failed.State, failed.Failure = supervise.StateFailed, "the merger's process died after its launch"
	failed.FailureCause, failed.FailedAt = supervise.CauseDied, time.Now().UTC()
	if _, err := f.workers.sup.deps.Store.PutClaim(ctx, supervise.StoredClaim(failed)); err != nil {
		t.Fatal(err)
	}
	stored, found, err := f.st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || stored.State != supervise.StateFailed {
		t.Fatalf("the merger's claim reads %+v, found %t, %v after its failure, want it failed", stored, found, err)
	}
	restarted := newIssueRig(t)
	restarted.sup.store, restarted.sup.deps.Store = f.st, f.st
	restarted.sup.deps.TaskClaim, restarted.sup.deps.TaskProcessHeld = f.st.HasTaskClaim, f.st.TaskProcessHeld
	restarted.sup.deps.Specs = dequeuePlacementSpecs{}
	if _, err := restarted.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatal(err)
	}
	booted := f.bootedOutbox()
	booted.supervisor = restarted.sup
	logs := mergeWakeLogs(booted)
	if err := booted.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger whose claim failed after its launch = %v, want it finished undelivered", err)
	}
	requireMergeWakeLogged(t, logs, mergeWakeUndelivered+": the merger's claim has failed", "")
	f.requireNothingSent(t, "after the merger's claim failed after its launch")
}

// dequeueEventClient answers the daemon's read of Dispatch event mergeWakeEvent with one stored
// pull_request.dequeued event; every other call goes to scratch Dispatch.
type dequeueEventClient struct {
	*dequeueLaunchClient
	event json.RawMessage
	reads int
}

func (c *dequeueEventClient) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if id != mergeWakeEvent {
		return c.dequeueLaunchClient.IssueEvent(ctx, key, id)
	}
	c.reads++
	return c.event, true, nil
}

// The same Dispatch event delivered twice queues one removal row: processed_events keeps the
// second delivery from queueing, and the outbox_merge_queue_removal_once index refuses a second row
// for the same event even past that mark. The one row wakes the merger's current session once, at
// the key the row names.
func TestTheSameDispatchDequeueDeliveredTwiceQueuesOneRemovalAndWakesTheMergerOnce(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	ctx := t.Context()
	event, err := json.Marshal(map[string]any{"id": mergeWakeEvent, "issue_key": f.key, "seq": mergeWakeRevision,
		"type": intake.PullRequestDequeuedEvent, "actor": map[string]string{"kind": "system", "id": "pull-request-dequeued"},
		"created_at": time.Now().UTC(), "payload": map[string]any{"repository": startedAgainRepo, "number": f.removal.Number,
			"head": f.removal.Head, "reason": f.removal.Reason}})
	if err != nil {
		t.Fatal(err)
	}
	reader := &dequeueEventClient{dequeueLaunchClient: f.observed, event: event}
	f.work.dispatch = reader
	hint := intake.IssueHint{Issue: f.key, Revision: mergeWakeRevision, Event: mergeWakeEvent, Kind: intake.PullRequestDequeuedEvent}
	for delivery := 1; delivery <= 2; delivery++ {
		if err := f.work.queueMergeQueueRemoval(ctx, f.key, hint); err != nil {
			t.Fatalf("delivery %d of Dispatch event %d = %v, want it settled", delivery, mergeWakeEvent, err)
		}
	}
	type queued struct {
		id      int64
		created time.Time
		payload record.MergeQueueRemoval
	}
	var rows []queued
	found, err := f.out.pool.Query(ctx, `select id, created_at, payload from outbox where issue = $1 and kind = $2 order by id`,
		f.key, string(record.OutboxKindMergeQueueRemoval))
	if err != nil {
		t.Fatal(err)
	}
	for found.Next() {
		var row queued
		var payload []byte
		if err := found.Scan(&row.id, &row.created, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &row.payload); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	if err := found.Err(); err != nil {
		t.Fatal(err)
	}
	if reader.reads == 0 || len(rows) != 1 || rows[0].payload != f.removal {
		t.Fatalf("two deliveries of Dispatch event %d (read %d times) queued %+v, want one row %+v",
			mergeWakeEvent, reader.reads, rows, f.removal)
	}
	if err := store.Transact(ctx, f.out.pool, func(ctx context.Context, tx pgx.Tx) error {
		return f.out.records.Enqueue(ctx, tx, mustOutboxRow(t, f.key, f.removal, time.Now()))
	}); err == nil {
		t.Fatalf("a second row for Dispatch event %d was stored past processed_events, want the once index to refuse it", mergeWakeEvent)
	}
	row := mustOutboxRow(t, f.key, rows[0].payload, rows[0].created)
	row.ID, row.CreatedAt = rows[0].id, rows[0].created
	if err := f.out.execute(ctx, row); err != nil {
		t.Fatalf("the queued removal = %v, want it delivered", err)
	}
	if msg := f.requireToldOnce(t, f.session); msg.IdempotencyKey != record.OutboxPublishKey(row.ID, row.CreatedAt) {
		t.Fatalf("the notice's key is %q, want the queued row's %q", msg.IdempotencyKey, record.OutboxPublishKey(row.ID, row.CreatedAt))
	}
}

// positionalDequeueDispatch answers a positional issue's Dispatch workflow: no typed plan.
type positionalDequeueDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	project string
}

func (d positionalDequeueDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{Issue: issue, Project: d.project, Open: true}, nil
}

// A positional issue in merging gets the removal through its open merge run's merger
// (workflow.MergingAt), on that merger's role topic, exactly once.
func TestAPositionalMergersDispatchDequeueReachesItsRoleOnce(t *testing.T) {
	t.Parallel()
	const key, repo, number, head, session = "LEGION-208", "acme/widgets", 86, "sha-1", "ses-positional-merger"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := pullRequestDeliveryRunnerAt(t, publisher, phase.Merging, workflow.PhaseStatus(phase.Merging))
	runner.dispatch = positionalDequeueDispatch{Client: runner.dispatch, project: "LEGION"}
	run := seedEntryRun(t, pool, key, claim.RoleMerger, record.RunEntry{Entry: 1}, time.Time{})
	if run.Mark != record.RunOpen || !run.PullRequest.Names(repo, number) {
		t.Fatalf("fixture merge run %+v, want an open run on #%d", run, number)
	}
	token := mustClaimToken(t, key, claim.RoleMerger)
	launchedClaimAs(t, sup, key, key, claim.RoleMerger, session, token)
	publisher.holdBy(func() string { return session })
	removal := record.MergeQueueRemoval{Event: mergeWakeEvent, Repo: repo, Number: number, Head: head}
	row := mustOutboxRow(t, key, removal, time.Now())
	message := removal.Message(key, repo)
	row.FirstPublish = &record.FirstPublish{Message: message, Payload: strconv.Quote(message), DedupeKey: "positional-queue-removal"}
	if err := runner.mergeQueueRemoval(t.Context(), row, removal); err != nil {
		t.Fatalf("deliver the positional merger's removal: %v", err)
	}
	moved := removal
	moved.Head = "sha-moved"
	if err := runner.mergeQueueRemoval(t.Context(), mustOutboxRow(t, key, moved, time.Now()), moved); err != nil {
		t.Fatalf("a removal at a head the issue does not merge = %v, want it finished undelivered", err)
	}
	if attempts, sent := publisher.snapshot(); attempts != 1 || len(sent) != 1 ||
		sent[0].topic != notify.RoleTopicPrefix+string(token) || sent[0].holder != session || sent[0].message != message {
		t.Fatalf("the positional removal published %d times: %+v; want one notice %q to %s", attempts, sent, message, token)
	}
}

type dequeuePlacementSpecs struct{}

func (dequeuePlacementSpecs) SpawnSpec(ctx context.Context, _ supervise.Claim) (runtime.SpawnSpec, error) {
	launch, found := taskLaunchFrom(ctx)
	if !found {
		return runtime.SpawnSpec{}, errors.New("the fixture runner received no native task placement")
	}
	repository, err := ghrepo.Parse("task placement repository", launch.Placement.Repository)
	return runtime.SpawnSpec{Repository: repository, ReviewHead: launch.Placement.Revision}, err
}

type dequeueLaunchClient struct {
	*dispatch.HTTPClient
	session string
	err     error
}

func (c *dequeueLaunchClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, launch uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := c.HTTPClient.ConfirmTaskLaunch(ctx, issue, attempt, launch, binding)
	if binding.Session != "" {
		c.session, c.err = binding.Session, err
	}
	return confirmed, err
}

func postDequeueRegistration(t *testing.T, handler http.Handler, spec runtime.SpawnSpec, session string) {
	t.Helper()
	body, err := json.Marshal(claim.RegisterRequest{BootToken: spec.BootToken, SessionID: session, AgentID: session,
		OmpSessionFile: "/sessions/replacement-merger.jsonl", PluginContract: api.DaemonAPIVersion()})
	if err != nil {
		t.Fatal(err)
	}
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/register", strings.NewReader(string(body))))
	if reply.Code != http.StatusOK {
		t.Fatalf("register the replacement merger = %d %s", reply.Code, reply.Body)
	}
}

func dequeueHead(number int) string {
	return fmt.Sprintf("%040x", 0xc0ffee0000+number)
}
