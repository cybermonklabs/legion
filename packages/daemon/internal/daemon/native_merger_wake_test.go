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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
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
	nativeWakeGateLatest   = 4
	nativeWakeGateApproved = 3
	nativeWakeAttempt      = "0f4f0b8e-1b5e-4c55-9d2b-5d0c4a8f7e21"
	nativeWakeUndelivered  = "outbox merge-queue removal finished undelivered"
)

// nativeMergerWake is a task-imported issue whose current merger attempt is pinned to
// one open pull request. A test that needs the tree's design gate closed closes it with closeGate.
type nativeMergerWake struct {
	key      string
	task     string
	oldToken claim.Token
	session  string
	st       *store.Store
	out      *outbox
	tasks    dispatch.TaskWorkflowClient
	view     func(*testing.T) dispatch.WorkflowSnapshot
	workers  *issueRig
	work     *workflowRuntime
	observed *dequeueLaunchClient
	server   http.Handler
	roles    *holderPublisher
	received chan listenerwire.SendRequest
	removal  record.MergeQueueRemoval
}

// newNativeMergerWake builds the issue. With launched, the merger attempt also has a current
// launch whose registered session is f.session.
func newNativeMergerWake(t *testing.T, launched bool) *nativeMergerWake {
	t.Helper()
	ctx := t.Context()
	const number = 654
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
	worker := supervise.Claim{Token: oldToken, Project: workers.project, Tree: key, Issue: key, Role: claim.RoleMerger,
		State: supervise.StateQueued, Generation: 1, ServingGeneration: 1, ServedEntry: 1, GivenEntry: 1,
		Session: earlierSession, SessionFile: "/sessions/merger-before-release.jsonl"}
	branch := claim.IssueBranch(key)
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		if _, err := tx.Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, 'LEGION', 'A merger across a project release', 'merging', 1, 'retro', 'A', 1, true, 'retro', $2, 'main', $2)`,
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
			values ($1, $2, $3, $3, 'merger', 1, $4, $5, $6, 1, 1, 1, 1, $7, $8::jsonb, 0, 0, 0, 0)`,
			worker.Token, worker.Project, key, worker.Session, worker.SessionFile, worker.State, worker.PluginContract, worker.Locator); err != nil {
			return err
		}
		pr := openPullRequest(dequeueIssue{key: key, number: number, head: head})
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
			key, oldToken, branch, startedAgainRepo, number, head, nativeWakeAttempt)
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
	engine := workflow.New(records, nativeWakeEngineConfig(workers.project), quietLogger(), workflowtest.Core)
	observed := &dequeueLaunchClient{HTTPClient: client}
	work := &workflowRuntime{pool: pool, records: records, engine: engine, bootStore: st, dispatch: observed, outbox: out,
		projectID: workers.project, dispatchProject: "LEGION", log: quietLogger()}
	if err := work.prepareTaskWorkflow(ctx, key); err != nil {
		t.Fatal(err)
	}
	view := readTypedPlan(t, client, key)
	a, found := taskAttemptOf(view, nativeWakeAttempt)
	if !found || !a.Current || a.Definition.Role != string(claim.RoleMerger) ||
		a.Definition.Repository != startedAgainRepo || a.Definition.PullRequest != number {
		t.Fatalf("Dispatch imported merger %+v, found %t, want the current attempt pinned to %s#%d", a, found, startedAgainRepo, number)
	}
	if slot := typedPlanSlot(t, view, a.Task); slot.Attempt != nativeWakeAttempt || !slot.LaunchReady {
		t.Fatalf("selected merge task = %+v, want the imported attempt to be launch-ready", slot)
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: workers.sup, BootTokens: api.NewBootTokens(st),
		Project: workers.project, DispatchProject: "LEGION", Pool: pool, Record: records, Trees: st, Dispatch: client,
		Pause: retroLaunchPause{store: st}, Log: quietLogger()}).Handler
	f := &nativeMergerWake{key: key, task: a.Task, oldToken: oldToken, st: st, out: out, tasks: tasks,
		view:    func(t *testing.T) dispatch.WorkflowSnapshot { return readTypedPlan(t, client, key) },
		workers: workers, work: work, observed: observed, server: server, roles: roles, received: received,
		removal: record.MergeQueueRemoval{Repo: startedAgainRepo, Number: number, Head: head}}
	if launched {
		f.session = f.currentSession(t, "ses-merger-after-boot")
		if spawn := workers.rt.CallsOf("Spawn"); len(spawn) != 1 || spawn[0].Spec.Claim == oldToken {
			t.Fatalf("native reconciliation started %+v, want one new merger process", spawn)
		}
	}
	return f
}

func nativeWakeEngineConfig(project string) workflow.Config {
	return workflow.Config{Project: project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester}
}

func (f *nativeMergerWake) slot(t *testing.T) dispatch.WorkflowTaskSlot {
	t.Helper()
	return typedPlanSlot(t, f.view(t), f.task)
}

// currentSession runs native reconciliation for the merge task's current attempt. When it starts a
// merger process, that process registers as session and readies. It returns the session of the
// attempt's latest launch.
func (f *nativeMergerWake) currentSession(t *testing.T, session string) string {
	t.Helper()
	ctx := t.Context()
	before := len(f.workers.rt.CallsOf("Spawn"))
	// A reopened task first takes its next attempt (workflowstore OpenTask clears the slot's
	// attempt), then launches it: a pass or two of reconciliation.
	for range 3 {
		if err := f.work.launchSelectedTask(ctx, f.view(t), f.slot(t)); err != nil {
			t.Fatal(err)
		}
		if spawn := f.workers.rt.CallsOf("Spawn"); len(spawn) > before {
			f.register(t, spawn[len(spawn)-1].Spec, session)
			break
		}
		if f.slot(t).Attempt == nativeWakeAttempt {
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

func (f *nativeMergerWake) register(t *testing.T, spec runtime.SpawnSpec, session string) {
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
	if err := f.work.launchSelectedTask(ctx, f.view(t), slot); err != nil {
		t.Fatal(err)
	}
	if f.observed.session != session || f.observed.err != nil {
		t.Fatalf("native reconciliation confirmed session %q (want %q), response %v", f.observed.session, session, f.observed.err)
	}
}

// latestLaunch reads the latest launch of the attempt the merge task names now.
func (f *nativeMergerWake) latestLaunch(t *testing.T) store.SavedTaskLaunch {
	t.Helper()
	slot := f.slot(t)
	launch, saved, err := f.st.LatestTaskLaunch(t.Context(), f.key, slot.Key, slot.Attempt)
	if err != nil || !saved {
		t.Fatalf("read the merger's latest launch: %+v, found %t, %v", launch, saved, err)
	}
	return launch
}

// bootedOutbox is the outbox executor a restarted daemon builds over the same records.
func (f *nativeMergerWake) bootedOutbox() *outbox {
	o := f.out
	return &outbox{pool: o.pool, records: o.records, dispatch: o.dispatch, supervisor: o.supervisor, notices: o.notices,
		reportSender: o.reportSender, log: o.log, now: o.now, project: o.project, dispatchProject: o.dispatchProject,
		gatedSteps: o.gatedSteps}
}

func (f *nativeMergerWake) exec(t *testing.T, statement string) {
	t.Helper()
	if _, err := f.out.pool.Exec(t.Context(), statement, f.key); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// requireNothingSent fails unless no notice reached any session and none went to the legacy role topic.
func (f *nativeMergerWake) requireNothingSent(t *testing.T, when string) {
	t.Helper()
	if attempts, _ := f.roles.snapshot(); len(f.received) != 0 || attempts != 0 {
		t.Fatalf("%s: %d session notices and %d role-topic publishes, want none", when, len(f.received), attempts)
	}
}

// requireToldOnce fails unless exactly one live-only notice of the removal reached session.
func (f *nativeMergerWake) requireToldOnce(t *testing.T, session string) {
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
}

// requireClosedNotCurrent fails unless Dispatch's own snapshot shows the merge task closed while it
// still names the imported merger attempt, and that attempt not current: Dispatch derives an
// attempt current only while its slot is open (workflowstore deriveAttempts), so the outbox reads
// the closed task through a merger that is not current.
func (f *nativeMergerWake) requireClosedNotCurrent(t *testing.T, when string) {
	t.Helper()
	view := f.view(t)
	closed := typedPlanSlot(t, view, f.task)
	a, found := taskAttemptOf(view, nativeWakeAttempt)
	if closed.ClosedAt == nil || closed.Attempt != nativeWakeAttempt || !found || a.Current {
		t.Fatalf("%s: Dispatch shows the merge task %+v and attempt %+v (found %t), want the task closed on that attempt and the attempt not current",
			when, closed, a, found)
	}
}

// closeGate closes the tree's design gate: the spec's latest version is newer than its approved
// one. A closed gate holds an unstarted merger's launch (taskMergerGate, outbox
// mergerWaitsForTheDesignGate), so the gate closes after the merger launched, as in #14262's rig;
// the wake of that assigned merger must not wait for it.
func (f *nativeMergerWake) closeGate(t *testing.T) {
	t.Helper()
	approved := nativeWakeGateApproved
	putOutboxGate(t, f.out.pool, f.out.records, record.DesignGate{Issue: f.key, Step: record.DesignStepSpec, ArtifactID: "spec-" + f.key,
		LatestVersion: nativeWakeGateLatest, ApprovedVersion: &approved, EverOpened: true})
	f.requireTreeGateClosed(t)
}

// requireTreeGateClosed fails unless the tree's spec gate row is read and that gate is closed.
func (f *nativeMergerWake) requireTreeGateClosed(t *testing.T) {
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
	if !registered || row.LatestVersion != nativeWakeGateLatest || row.ApprovedVersion == nil ||
		*row.ApprovedVersion != nativeWakeGateApproved || gate.Open() {
		t.Fatalf("the design gate of tree %s is %+v (registered %t, open %t), want the spec gate read and closed at approved %d of %d",
			f.key, row, registered, gate.Open(), nativeWakeGateApproved, nativeWakeGateLatest)
	}
}

func TestANativeMergerIsToldOfItsDequeueOnceAfterAProjectReleaseAndBoot(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	f.closeGate(t)
	row := mustOutboxRow(t, f.key, f.removal, time.Now())

	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if running, found, err := f.st.ReadProjectRelease(ctx, f.out.project); err != nil || !found ||
		running.ID != release.ID || !running.EndedAt.IsZero() {
		t.Fatalf("the project release reads %+v, found %t, %v, want release %d running", running, found, err, release.ID)
	}
	err = f.out.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its project to resume") {
		t.Fatalf("the dequeue notice during the project release = %v, want it held for the project to resume", err)
	}
	f.requireNothingSent(t, "during the project release")

	ended, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now())
	if err != nil || ended != 1 {
		t.Fatalf("the boot ended %d project releases, %v, want release %d ended", ended, err, release.ID)
	}
	if err := f.bootedOutbox().mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice after the boot = %v, want it delivered", err)
	}
	f.requireToldOnce(t, f.session)
	f.requireTreeGateClosed(t)
}

// A project release that closes the merger's task holds the notice, and the boot delivers it once
// after it reopens the task. The boot ends the release (EndProjectReleasesAtBoot) before attach;
// attach builds the outbox and gives it the record of the releases the boot ended, and only a
// reconcile after attach reopens the task (resumeProjectTaskReleases). So the running outbox can
// run the notice after attach and before the reopen pass, and it must hold it there.
func TestANativeMergersDequeueWhileAProjectReleaseHoldsItsTaskClosedIsDeliveredOnceAfterTheReleaseEnds(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	row := mustOutboxRow(t, f.key, f.removal, time.Now())
	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	slot := f.slot(t)
	if _, err := f.tasks.CloseTaskRelease(ctx, f.key, slot.Key, dispatch.TaskReleaseClose{
		ReleaseID: taskReleaseID("project", release.ID, f.key, f.key, slot), TeamRun: slot.TeamRun, Attempt: slot.Attempt,
	}); err != nil {
		t.Fatal(err)
	}
	f.requireClosedNotCurrent(t, "the project release closed the merge task")
	err = f.out.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "project release that closed its merger's task") {
		t.Fatalf("the dequeue notice while the project release holds the task closed = %v, want it held for that release", err)
	}
	f.requireNothingSent(t, "while the project release holds the task closed")

	if _, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil {
		t.Fatal(err)
	}
	booted := f.bootedOutbox()
	// The running daemon builds its outbox in attach, so this check covers only the executor built
	// without the release record. The check after attach covers the window the running outbox sees.
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for the boot to reopen") {
		t.Fatalf("the dequeue notice after the boot ended the release and before attach = %v, want it held for the boot's reopen", err)
	}
	stopped, err := readReleaseStoppedClaims(ctx, f.st, f.out.project, nil, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	f.work.releaseStopped, booted.releaseStopped = stopped, stopped
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for the boot to reopen") {
		t.Fatalf("the dequeue notice after attach and before the boot's reopen pass = %v, want it held for that pass", err)
	}
	f.requireNothingSent(t, "before the boot's reopen pass")
	snapshot, err := f.tasks.WorkflowSnapshot(ctx, f.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.work.resumeProjectTaskReleases(ctx, f.tasks, snapshot); err != nil {
		t.Fatal(err)
	}
	if reopened := f.slot(t); reopened.ClosedAt != nil || reopened.Attempt == nativeWakeAttempt {
		t.Fatalf("the boot left the project release's task %+v, want it open and no longer naming attempt %s", reopened, nativeWakeAttempt)
	}
	err = booted.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the held dequeue notice before the reopened task's merger launched = %v, want it held for that launch", err)
	}
	f.requireNothingSent(t, "before the reopened task's merger launched")
	// One pass of reconciliation takes the reopened task's next attempt, and the next pass launches
	// it. Between the two, the merge run's claim, which was the imported attempt's merger, fails.
	// That failure is not the next merger's, so the notice still waits for the next launch.
	if err := f.work.launchSelectedTask(ctx, f.view(t), f.slot(t)); err != nil {
		t.Fatal(err)
	}
	next := f.slot(t)
	if next.Attempt == "" || next.Attempt == nativeWakeAttempt {
		t.Fatalf("the reopened task after one pass of reconciliation is %+v, want its next attempt taken", next)
	}
	if a, found := taskAttemptOf(f.view(t), next.Attempt); !found || len(a.Launches) != 0 {
		t.Fatalf("the next merger attempt reads %+v (found %t), want it taken and not launched", a, found)
	}
	if failed, err := f.out.pool.Exec(ctx, `update claims set state = 'failed' where token = $1`, string(f.oldToken)); err != nil || failed.RowsAffected() != 1 {
		t.Fatalf("fail the merge run's claim %s: %d rows, %v", f.oldToken, failed.RowsAffected(), err)
	}
	err = booted.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the held dequeue notice while the next merger is taken but not launched, after the merge run's claim failed = %v, want it held for that launch", err)
	}
	f.requireNothingSent(t, "while the next merger is taken but not launched")
	session := f.currentSession(t, "ses-merger-after-release")
	if launch := f.latestLaunch(t); launch.Attempt == nativeWakeAttempt || launch.Session != session {
		t.Fatalf("the merger's launch after the release is %+v, want the next attempt's launch at %s", launch, session)
	}
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice after the release ended = %v, want it delivered", err)
	}
	f.requireToldOnce(t, session)
}

func TestANativeMergersDequeueOnATaskClosedForAnotherReasonIsNotDelivered(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	if _, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute); err != nil {
		t.Fatal(err)
	}
	slot := f.slot(t)
	if _, err := f.tasks.CloseTaskRelease(ctx, f.key, slot.Key, dispatch.TaskReleaseClose{
		ReleaseID: outsideTeamTaskReleaseID(f.key, f.key, slot), TeamRun: slot.TeamRun, Attempt: slot.Attempt,
	}); err != nil {
		t.Fatal(err)
	}
	logs := captureOutboxLogs(f.out)
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a task another stop closed = %v, want it finished undelivered", err)
	}
	requireOutboxLogged(t, logs, nativeWakeUndelivered, "the merger's task is closed by a stop that is not a project release")
	f.requireNothingSent(t, "after another stop closed the task")
}

func TestANativeMergerWhoseClaimFailedBeforeItsLaunchIsNotTold(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, false)
	ctx := t.Context()
	err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the dequeue notice of a queued merger = %v, want it held for the merger's launch", err)
	}
	f.exec(t, `update claims set state = 'failed' where issue = $1 and role = 'merger'`)
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a failed merger = %v, want it finished undelivered", err)
	}
	f.requireNothingSent(t, "after the merger's claim failed")
}

func TestOnlyThePullRequestsActiveNativeMergerOfTheCurrentGenerationIsTold(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	for _, tc := range []struct{ name, change, restore string }{
		{name: "an ended merger run",
			change:  `update step_starts set run = 'ended' where issue = $1`,
			restore: `update step_starts set run = 'open' where issue = $1`},
		{name: "another task's merger run",
			change:  `update step_starts set task = 'another' where issue = $1`,
			restore: `update step_starts set task = 'default' where issue = $1`},
		{name: "a merger run of an earlier generation",
			change:  `update issues set generation = 2 where key = $1`,
			restore: `update issues set generation = 1 where key = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.exec(t, tc.change)
			at, err := f.out.mergingAt(ctx, f.key, f.removal.RepoOf, f.removal.Number, f.removal.Head)
			if err != nil || at.NoticeLeft() == "" {
				t.Fatalf("the merging read = %+v, %v, want no merger to tell", at, err)
			}
			if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
				t.Fatalf("the dequeue notice = %v, want it finished undelivered", err)
			}
			f.requireNothingSent(t, tc.name)
			f.exec(t, tc.restore)
		})
	}
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice to the active merger = %v, want it delivered", err)
	}
	f.requireToldOnce(t, f.session)
}

func TestAMergeReasonDequeueOfANativeMergersPullRequestReadsNothingAndAppliesAReportedMerge(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	recordOutboxWrites(t, f.out.pool)
	engine := workflow.New(f.out.records, nativeWakeEngineConfig(f.out.project), quietLogger(), workflowtest.Core)
	engine.UseTaskSynchronize()
	dequeued := func(id, reason string, merge *intake.PullRequestMerged) {
		t.Helper()
		applyFact(t, f.out.pool, "github", id+"-"+f.key, intake.PullRequestDequeued{Repo: startedAgainRepo,
			Number: f.removal.Number, HeadSHA: f.removal.Head, Reason: reason, Merge: merge}, engine)
	}
	reads := func() int {
		t.Helper()
		return outboxWrites(t, f.out.pool, f.key, record.OutboxKindMergeQueueRead)
	}

	dequeued("dequeued-by-merge", intake.DequeuedByMerge, nil)
	if written := reads(); written != 0 {
		t.Fatalf("%d merge-queue reads were queued for a removal by the merge, want none", written)
	}
	if removals := outboxWrites(t, f.out.pool, f.key, record.OutboxKindMergeQueueRemoval); removals != 0 {
		t.Fatalf("%d merger notices were queued for a removal by the merge, want none", removals)
	}
	f.requireNothingSent(t, "after a removal by the merge")

	dequeued("dequeued-ci", "CI_FAILURE", nil)
	if written := reads(); written != 1 {
		t.Fatalf("%d merge-queue reads were queued for a CI removal, want one", written)
	}

	merge := dequeueHead(7000 + f.removal.Number)
	dequeued("dequeued-merge-reported", intake.DequeuedByMerge, &intake.PullRequestMerged{Repo: startedAgainRepo,
		Number: f.removal.Number, MergeSHA: merge, HeadSHA: f.removal.Head, Base: "main", MergedAt: time.Now().UTC()})
	if written := reads(); written != 1 {
		t.Fatalf("%d merge-queue reads after a removal that reports its merge, want the one from the CI removal", written)
	}
	var pr *record.PullRequest
	if err := store.Transact(t.Context(), f.out.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = f.out.records.PullRequestOnBranch(ctx, tx, f.key, claim.IssueBranch(f.key))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != merge {
		t.Fatalf("the pull request is recorded %+v after a removal that reports its merge, want merged at %s", pr, merge)
	}
	f.requireNothingSent(t, "after a removal that reports its merge")
}

// captureOutboxLogs sends the outbox's log lines to a buffer the test reads.
func captureOutboxLogs(o *outbox) *bytes.Buffer {
	logs := &bytes.Buffer{}
	o.log = slog.New(slog.NewJSONHandler(logs, nil))
	return logs
}

// requireOutboxLogged fails unless the outbox logged msg, with why when why is not empty.
func requireOutboxLogged(t *testing.T, logs *bytes.Buffer, msg, why string) {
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

func TestANativeMergersHeldDequeueEndsWithItsReasonWhenTheReleaseEndsWithoutReopeningItsTask(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	row := mustOutboxRow(t, f.key, f.removal, time.Now())
	release, _, err := f.st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	slot := f.slot(t)
	if _, err := f.tasks.CloseTaskRelease(ctx, f.key, slot.Key, dispatch.TaskReleaseClose{
		ReleaseID: taskReleaseID("project", release.ID, f.key, f.key, slot), TeamRun: slot.TeamRun, Attempt: slot.Attempt,
	}); err != nil {
		t.Fatal(err)
	}
	f.requireClosedNotCurrent(t, "the project release closed the merge task")
	if err := f.out.mergeQueueRemoval(ctx, row, f.removal); !errors.Is(err, wait.ErrWaiting) ||
		!strings.Contains(err.Error(), "waits for the project release that closed its merger's task to end") {
		t.Fatalf("the dequeue notice while the project release runs = %v, want it held for that release", err)
	}
	if _, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil {
		t.Fatal(err)
	}
	if still := f.slot(t); still.ClosedAt == nil {
		t.Fatalf("the merge task reopened without the boot's resume: %+v", still)
	}
	booted := f.bootedOutbox()
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for the boot to reopen") {
		t.Fatalf("the dequeue notice before the boot attached its release record = %v, want it held for the boot's reopen", err)
	}
	stopped, err := readReleaseStoppedClaims(ctx, f.st, f.out.project, nil, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	booted.releaseStopped = stopped
	// Another task team holds the issue's custody, so the boot's reopen pass skips this task. The
	// team's launches and take requests reference its custody row, so the row is replaced, not
	// updated, and they go with it.
	closed := f.slot(t)
	var team string
	if err := store.Transact(ctx, f.out.pool, func(ctx context.Context, tx pgx.Tx) error {
		gone, err := tx.Exec(ctx, `delete from task_issue_custody where issue = $1`, f.key)
		if err != nil {
			return err
		}
		if gone.RowsAffected() != 1 {
			return fmt.Errorf("removed %d custody rows of %s, want its one", gone.RowsAffected(), f.key)
		}
		return tx.QueryRow(ctx, `insert into task_issue_custody (issue) values ($1) returning team_run::text`, f.key).Scan(&team)
	}); err != nil || team == "" || team == closed.TeamRun {
		t.Fatalf("give the custody of %s to another task team: team %q, the closed slot's team %q, %v", f.key, team, closed.TeamRun, err)
	}
	logs := captureOutboxLogs(booted)
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice of a task the boot's reopen pass skips = %v, want it ended with its reason", err)
	}
	requireOutboxLogged(t, logs, nativeWakeUndelivered, "the project release that closed the merger's task ended without reopening it")
	f.requireNothingSent(t, "after the release ended without reopening the task")
}

func TestANativeMergerWhoseClaimFailedAfterItsLaunchIsNotTold(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	launch := f.latestLaunch(t)
	failed, found, err := f.st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || failed.State == supervise.StateFailed {
		t.Fatalf("the launched merger's claim reads %+v, found %t, %v, want a live claim", failed, found, err)
	}
	// The fields persistFailedClaim sets, written by the store call it makes.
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
	logs := captureOutboxLogs(booted)
	if err := booted.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger whose claim failed after its launch = %v, want it finished undelivered", err)
	}
	requireOutboxLogged(t, logs, nativeWakeUndelivered+": the merger's claim has failed", "")
	f.requireNothingSent(t, "after the merger's claim failed after its launch")
}

// The merger's process died: the store recorded its launch's end, as saveTaskClaimProcess and
// RecordTaskProcessExit do, and then its claim failed. The removal ends with nobody told; it does
// not wait for a registered session that cannot come (#14262's rule, 12ab2746
// merge_queue_removal.go:334-343). Before the claim fails, the recorded end holds the removal for a
// registered session, which is the wait the failed claim now ends.
func TestANativeMergerWhoseProcessEndedAndWhoseClaimFailedIsNotTold(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	launch := f.latestLaunch(t)
	worker, found, err := f.st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || worker.Locator == nil || worker.State == supervise.StateFailed {
		t.Fatalf("the launched merger's claim reads %+v, found %t, %v, want a live claim with its process", worker, found, err)
	}
	ended := time.Now().UTC()
	worker.ProcessEnded = supervise.EndedProcess{At: ended, ObservedAt: ended, Generation: worker.Generation, Incarnation: worker.Locator.Incarnation}
	if _, err := f.workers.sup.deps.Store.PutClaim(ctx, supervise.StoredClaim(worker)); err != nil {
		t.Fatal(err)
	}
	if err := f.st.RecordTaskProcessExit(ctx, launch); err != nil {
		t.Fatalf("record the end of the merger's launch after its process ended: %v", err)
	}
	if recorded := f.latestLaunch(t); recorded.EndedAt == nil {
		t.Fatalf("the merger's launch after its process ended reads %+v, want its end recorded", recorded)
	}
	row := mustOutboxRow(t, f.key, f.removal, time.Now())
	booted := f.bootedOutbox()
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); !errors.Is(err, wait.ErrWaiting) ||
		!strings.Contains(err.Error(), "waits for its current merger's registered session") {
		t.Fatalf("the dequeue notice of a merger whose process ended and whose claim is live = %v, want it held for a registered session", err)
	}
	worker, found, err = f.st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("the merger's claim after its process ended reads found %t, %v", found, err)
	}
	worker.State, worker.Failure = supervise.StateFailed, "the merger's process died"
	worker.FailureCause, worker.FailedAt = supervise.CauseDied, time.Now().UTC()
	if _, err := f.workers.sup.deps.Store.PutClaim(ctx, supervise.StoredClaim(worker)); err != nil {
		t.Fatal(err)
	}
	logs := captureOutboxLogs(booted)
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger whose process ended and whose claim failed = %v, want it finished undelivered", err)
	}
	requireOutboxLogged(t, logs, nativeWakeUndelivered+": the merger's claim has failed", "")
	f.requireNothingSent(t, "after the merger's process ended and its claim failed")
}

// ineligibleLaunchClient is scratch Dispatch whose answer to the merger launch's eligibility is no.
// Dispatch's own handler answers only yes (envoy api workflow_tasks.go getTaskLaunch,
// taskLaunchEligibility{Eligible: true}) and refuses any other launch with an error, which the
// executor holds as a wait when it is a custody refusal. The wire still carries no, and this client
// gives it.
type ineligibleLaunchClient struct {
	*dispatch.HTTPClient
}

func (ineligibleLaunchClient) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	return false, nil
}

// Dispatch answers that the merger's launch is no longer eligible: the removal ends with nobody
// told, and the outbox logs why (#14262's rule, 12ab2746 merge_queue_removal.go:376-379). The answer
// is injected (ineligibleLaunchClient). The same rig with Dispatch's own answer then delivers the
// notice once.
func TestANativeMergerWhoseLaunchDispatchNoLongerHoldsEligibleIsNotTold(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	client, ok := f.out.dispatch.(*dispatch.HTTPClient)
	if !ok {
		t.Fatalf("the rig's Dispatch client is %T, want *dispatch.HTTPClient", f.out.dispatch)
	}
	refused := f.bootedOutbox()
	refused.dispatch = ineligibleLaunchClient{client}
	logs := captureOutboxLogs(refused)
	if err := refused.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger whose launch Dispatch no longer holds eligible = %v, want it finished undelivered", err)
	}
	requireOutboxLogged(t, logs, nativeWakeUndelivered, "Dispatch no longer holds the merger's launch eligible")
	f.requireNothingSent(t, "after Dispatch refused the merger's launch")
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice with Dispatch's own answer = %v, want it delivered", err)
	}
	f.requireToldOnce(t, f.session)
}

func TestANativeMergersDequeueWhoseMergeRunNamesNoDispatchMergerEndsWithItsReason(t *testing.T) {
	t.Parallel()
	f := newNativeMergerWake(t, true)
	ctx := t.Context()
	f.exec(t, `update step_starts set record = jsonb_set(record, '{id}', '"5d1f3a52-0000-4000-8000-000000000000"') where issue = $1`)
	logs := captureOutboxLogs(f.out)
	if err := f.out.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger run whose attempt Dispatch does not hold = %v, want it finished undelivered", err)
	}
	requireOutboxLogged(t, logs, nativeWakeUndelivered, "Dispatch holds no merger attempt for the issue's merge run")
	f.requireNothingSent(t, "with a merge run Dispatch holds no merger attempt for")
}

// taskMergeRemovalTargetOf chooses the merger from Dispatch's view alone (#14262's rule, 12ab2746
// merge_queue_removal.go:141-204). Each row is one branch: the removal reaches a merger, is owed to
// nobody (left), waits, or fails with closedBy's error. Rows the base line lacked: a closed slot's
// attempt is not current, and the slot decides; a reopened task waits for its next merger, which
// it then reaches; the pull request's head is read before a release's hold.
func TestANativeMergersDequeueReachesTheMergerDispatchsViewAssigns(t *testing.T) {
	t.Parallel()
	const issue, repo, number, head, moved = "LEGION-9", "acme/widgets", 655, "head-655", "head-656"
	closedAt := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	payload := record.MergeQueueRemoval{Repo: repo, Number: number, Head: head}
	placed := func(revision string) []dispatch.WorkflowLaunch {
		return []dispatch.WorkflowLaunch{{Number: 1, Session: "ses-merger",
			Placement: &report.Placement{Repository: "ACME/widgets", PullRequest: number, Revision: revision}}}
	}
	merger := func(id string, current bool) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, TaskKey: "merge", TeamRun: "team-1", Current: current,
			Definition: dispatch.WorkflowTask{Role: string(claim.RoleMerger), Repository: repo, PullRequest: number},
			Launches:   placed(head)}
	}
	view := func(edit func(*dispatch.WorkflowSnapshot)) dispatch.WorkflowSnapshot {
		v := dispatch.WorkflowSnapshot{Issue: issue, Open: true,
			PullRequests: []dispatch.WorkflowPull{{Repository: repo, Number: number, State: "open", Head: head}},
			Tasks:        []dispatch.WorkflowTaskSlot{{Key: "merge", Attempt: "a1", TeamRun: "team-1"}},
			Attempts:     []dispatch.WorkflowAttempt{merger("a1", true)}}
		if edit != nil {
			edit(&v)
		}
		return v
	}
	closedTask := func(v *dispatch.WorkflowSnapshot) {
		v.Tasks[0].ClosedAt, v.Tasks[0].ReleaseID, v.Attempts[0].Current = &closedAt, "release-1", false
	}
	const noMerger = "no current merger is assigned to the pull request"
	const notOpen = "Dispatch does not hold the pull request open at that head"
	const unselected = "the merger's task is no longer selected"
	for _, row := range []struct {
		name                string
		view                dispatch.WorkflowSnapshot
		held, ended         bool
		closedErr           error
		left, waits, failed string
		attempt             string
		launch              uint64
	}{
		{name: "the current merger at its launch", view: view(nil), attempt: "a1", launch: 1},
		{name: "a superseded attempt listed before the current one", attempt: "a1", launch: 1,
			view: view(func(v *dispatch.WorkflowSnapshot) {
				v.Attempts = append([]dispatch.WorkflowAttempt{merger("a0", false)}, v.Attempts...)
			})},
		{name: "a merger that has not launched", attempt: "a1",
			view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts[0].Launches = nil })},
		{name: "a closed issue", left: "the issue is closed", view: view(func(v *dispatch.WorkflowSnapshot) { v.Open = false })},
		{name: "another issue's view", left: "the issue is closed", view: view(func(v *dispatch.WorkflowSnapshot) { v.Issue = "LEGION-10" })},
		{name: "no pull request in the view", left: notOpen, view: view(func(v *dispatch.WorkflowSnapshot) { v.PullRequests = nil })},
		{name: "a merged pull request", left: notOpen, view: view(func(v *dispatch.WorkflowSnapshot) { v.PullRequests[0].State = "merged" })},
		{name: "a head that moved", left: notOpen, view: view(func(v *dispatch.WorkflowSnapshot) { v.PullRequests[0].Head = moved })},
		{name: "a head that moved while a release holds the task closed", held: true, left: notOpen,
			view: view(func(v *dispatch.WorkflowSnapshot) { closedTask(v); v.PullRequests[0].Head = moved })},
		{name: "no merger attempt", left: noMerger, view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts = nil })},
		{name: "a reported merger attempt", left: noMerger,
			view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts[0].Report = &report.Receipt{ID: "receipt-1"} })},
		{name: "an attempt of another role", left: noMerger,
			view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts[0].Definition.Role = string(claim.RoleTester) })},
		{name: "an attempt of another team", left: noMerger,
			view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts[0].TeamIssue = "LEGION-77" })},
		{name: "an attempt at another pull request", left: noMerger, view: view(func(v *dispatch.WorkflowSnapshot) {
			v.Attempts[0].Definition.PullRequest, v.Attempts[0].Launches = number+1, nil
		})},
		{name: "a task the plan no longer selects", left: unselected, view: view(func(v *dispatch.WorkflowSnapshot) { v.Tasks = nil })},
		{name: "a cancelled task", left: unselected, view: view(func(v *dispatch.WorkflowSnapshot) { v.Tasks[0].Cancelled = true })},
		{name: "a task another stop closed", left: "the merger's task is closed by a stop that is not a project release", view: view(closedTask)},
		{name: "a task an ended release left closed", held: true, ended: true,
			left: "the project release that closed the merger's task ended without reopening it", view: view(closedTask)},
		{name: "a task a running release holds closed", held: true,
			waits: "waits for the project release that closed its merger's task to end", view: view(closedTask)},
		{name: "a closed task whose boot reopen is still due", view: view(closedTask), waits: "waits for the boot to reopen",
			closedErr: wait.Errorf("the merge-queue removal of %s waits for the boot to reopen the task its project release closed", issue)},
		{name: "a closed task whose release cannot be read", closedErr: errors.New("the release read failed"),
			failed: "the release read failed", view: view(closedTask)},
		{name: "a latest launch at another head", left: "the merger's latest launch works at another pull request or head",
			view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts[0].Launches = placed(moved) })},
		{name: "a reopened task whose next merger has not started", waits: "waits for its current merger to launch",
			view: view(func(v *dispatch.WorkflowSnapshot) {
				v.Tasks[0].Attempt, v.Tasks[0].TeamRun, v.Attempts[0].Current = "", "", false
			})},
		{name: "a reopened task's next merger at its launch", attempt: "a2", launch: 1,
			view: view(func(v *dispatch.WorkflowSnapshot) {
				v.Tasks[0].Attempt, v.Attempts[0].Current = "a2", false
				v.Attempts = append(v.Attempts, merger("a2", true))
			})},
		{name: "a task whose next attempt is not this merger's", left: noMerger, view: view(func(v *dispatch.WorkflowSnapshot) {
			v.Tasks[0].Attempt, v.Attempts[0].Current = "a2", false
		})},
	} {
		t.Run(row.name, func(t *testing.T) {
			target, left, err := taskMergeRemovalTargetOf(row.view, issue, payload,
				func(dispatch.WorkflowAttempt, dispatch.WorkflowTaskSlot) (bool, bool, error) {
					return row.held, row.ended, row.closedErr
				})
			switch {
			case row.failed != "":
				if err == nil || errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), row.failed) {
					t.Fatalf("the removal = %v, left %q, want the error %q", err, left, row.failed)
				}
			case row.waits != "":
				if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), row.waits) || left != "" {
					t.Fatalf("the removal = %v, left %q, want it to wait: %q", err, left, row.waits)
				}
			case err != nil || left != row.left || target.attempt.ID != row.attempt || target.launch.Number != row.launch:
				t.Fatalf("the removal reaches attempt %q launch %d, left %q, %v; want attempt %q launch %d, left %q",
					target.attempt.ID, target.launch.Number, left, err, row.attempt, row.launch, row.left)
			}
		})
	}
}
