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
	provider *pgxpool.Pool
}

// newMergeWake builds the issue. With launched, the merger attempt also has a current launch whose
// registered session is f.session.
func newMergeWake(t *testing.T, launched bool) *mergeWake {
	t.Helper()
	return newMergeWakeOn(t, launched, scratchDispatchOptions{})
}

// newMergeWakeOn builds the issue on a scratch Dispatch started with options: with a NATS server
// and a GitHub stand-in, that Dispatch hears GitHub's deliveries on the bus and publishes its own
// events there. f.provider reads that Dispatch's database.
func newMergeWakeOn(t *testing.T, launched bool, options scratchDispatchOptions) *mergeWake {
	t.Helper()
	ctx := t.Context()
	const number = 655
	const earlierSession = "ses-merger-before-release"
	head := dequeueHead(number)
	board := startScratchDispatchOn(t, options)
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
		removal:  record.MergeQueueRemoval{Event: mergeWakeEvent, Repo: startedAgainRepo, Number: number, Head: head, Reason: "CI_FAILURE"},
		provider: provider}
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

// attachReleaseRecord gives the booted daemon's workflow and outbox the record of the project
// releases its boot ended, as the boot's attach does (workflow_supervision_attach.go). Before it,
// the boot's reopen pass (resumeProjectTaskReleases) reopens nothing.
func (f *mergeWake) attachReleaseRecord(t *testing.T, booted *outbox) {
	t.Helper()
	stopped, err := readReleaseStoppedClaims(t.Context(), f.st, f.out.project, nil, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	f.work.releaseStopped, booted.releaseStopped = stopped, stopped
}

// requireHeldForTheBootsReopen fails unless err, the outbox's run of the removal after the boot
// ended the project release that closed the merger's task, holds the removal for that task's
// reopen, the task is still closed, and nobody was told.
func (f *mergeWake) requireHeldForTheBootsReopen(t *testing.T, err error, when string) {
	t.Helper()
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "project release that closed its merger's task") {
		t.Fatalf("%s: the dequeue notice = %v, want it held for the boot's reopen of the merger's task", when, err)
	}
	if still := f.slot(t); still.ClosedAt == nil {
		t.Fatalf("%s: the merge task is open before the boot's reopen pass: %+v", when, still)
	}
	f.requireNothingSent(t, when)
}

// queuedRemoval is a merge-queue removal row the outbox holds for the issue: the row as the
// outbox runs it, with its stored id and queue time, and the removal its payload names.
type queuedRemoval struct {
	row     record.OutboxRow
	removal record.MergeQueueRemoval
}

// queuedRemovals reads the merge-queue removal rows the outbox holds for the issue, oldest first.
func (f *mergeWake) queuedRemovals(t *testing.T) []queuedRemoval {
	t.Helper()
	found, err := f.out.pool.Query(t.Context(), `select id, created_at, payload from outbox where issue = $1 and kind = $2 order by id`,
		f.key, string(record.OutboxKindMergeQueueRemoval))
	if err != nil {
		t.Fatal(err)
	}
	defer found.Close()
	var queued []queuedRemoval
	for found.Next() {
		var id int64
		var created time.Time
		var payload []byte
		if err := found.Scan(&id, &created, &payload); err != nil {
			t.Fatal(err)
		}
		var removal record.MergeQueueRemoval
		if err := json.Unmarshal(payload, &removal); err != nil {
			t.Fatal(err)
		}
		row := mustOutboxRow(t, f.key, removal, created)
		row.ID, row.CreatedAt = id, created
		queued = append(queued, queuedRemoval{row: row, removal: removal})
	}
	if err := found.Err(); err != nil {
		t.Fatal(err)
	}
	return queued
}

// runRemoval runs row on o and settles it as the outbox's sweep does (outbox.settle): a row the
// executor delivered or ended finishes, which deletes it, and a row that waits stays queued.
func runRemoval(t *testing.T, o *outbox, row record.OutboxRow) error {
	t.Helper()
	err := o.execute(t.Context(), row)
	if err == nil {
		if err := o.finish(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	return err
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
// line dropped it at merge_queue_removal.go:137). The boot ends the release (EndProjectReleasesAtBoot)
// before attach, attach builds the outbox with the record of the releases the boot ended, and only
// a reconcile after attach reopens the task (resumeProjectTaskReleases). So the running outbox can
// run the removal after attach and before the reopen pass, and it holds it there; the executor
// built without the record (before attach) holds it too. When the boot reopens the task, the
// removal reaches the session of the merger's launch after the release, once.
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
	if ended, err := f.st.EndProjectReleasesAtBoot(ctx, f.out.project, time.Now()); err != nil || ended != 1 {
		t.Fatalf("the boot ended %d project releases, %v, want release %d ended", ended, err, release.ID)
	}
	booted := f.bootedOutbox()
	f.requireHeldForTheBootsReopen(t, booted.mergeQueueRemoval(ctx, row, f.removal),
		"after the boot ended the release and before attach")
	f.attachReleaseRecord(t, booted)
	f.requireHeldForTheBootsReopen(t, booted.mergeQueueRemoval(ctx, row, f.removal),
		"after attach and before the boot's reopen pass")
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
	err = booted.mergeQueueRemoval(ctx, row, f.removal)
	if !errors.Is(err, wait.ErrWaiting) || !strings.Contains(err.Error(), "waits for its current merger to launch") {
		t.Fatalf("the held dequeue notice before the reopened task's merger launched = %v, want it held for that launch", err)
	}
	f.requireNothingSent(t, "before the reopened task's merger launched")
	session := f.currentSession(t, "ses-merger-after-release")
	if launch := f.latestLaunch(t); launch.Attempt == mergeWakeAttempt || launch.Session != session {
		t.Fatalf("the merger's launch after the release is %+v, want the next attempt's launch at %s", launch, session)
	}
	if err := booted.mergeQueueRemoval(ctx, row, f.removal); err != nil {
		t.Fatalf("the held dequeue notice after the release ended = %v, want it delivered", err)
	}
	f.requireToldOnce(t, session)
}

// A held removal whose release ended without reopening the merger's task ends with its reason: it
// is not held forever. It waits while the boot's reopen pass may still reopen the task; once the
// boot attached its release record and the pass skips the task, because another task team holds
// the issue's custody, it ends.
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
	f.requireHeldForTheBootsReopen(t, booted.mergeQueueRemoval(ctx, row, f.removal),
		"before the boot attached its release record")
	f.attachReleaseRecord(t, booted)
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
	snapshot, err := f.tasks.WorkflowSnapshot(ctx, f.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.work.resumeProjectTaskReleases(ctx, f.tasks, snapshot); err != nil {
		t.Fatal(err)
	}
	if still := f.slot(t); still.ClosedAt == nil {
		t.Fatalf("the boot's reopen pass reopened a task whose issue another task team holds: %+v", still)
	}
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

// The merger's process died: the store recorded its launch's end, as saveTaskClaimProcess and
// RecordTaskProcessExit do, and then its claim failed. The removal ends with nobody told; it does
// not wait for a registered session that cannot come, which would keep the row, and the pod, waiting.
func TestADispatchDequeueOfAMergerWhoseProcessEndedAndWhoseClaimFailedEndsWithItsReason(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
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
	worker, found, err = f.st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("the merger's claim after its process ended reads found %t, %v", found, err)
	}
	worker.State, worker.Failure = supervise.StateFailed, "the merger's process died"
	worker.FailureCause, worker.FailedAt = supervise.CauseDied, time.Now().UTC()
	if _, err := f.workers.sup.deps.Store.PutClaim(ctx, supervise.StoredClaim(worker)); err != nil {
		t.Fatal(err)
	}
	booted := f.bootedOutbox()
	logs := mergeWakeLogs(booted)
	if err := booted.mergeQueueRemoval(ctx, mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger whose process ended and whose claim failed = %v, want it finished undelivered", err)
	}
	requireMergeWakeLogged(t, logs, mergeWakeUndelivered+": the merger's claim has failed", "")
	f.requireNothingSent(t, "after the merger's process ended and its claim failed")
}

// ineligibleLaunchClient is scratch Dispatch whose answer to the merger launch's eligibility is no.
type ineligibleLaunchClient struct {
	*dispatch.HTTPClient
}

func (ineligibleLaunchClient) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	return false, nil
}

// Dispatch answers that the merger's launch is no longer eligible: the removal ends with nobody
// told, and the outbox logs why.
func TestADispatchDequeueOfAMergerWhoseLaunchDispatchNoLongerHoldsEligibleEndsWithItsReason(t *testing.T) {
	t.Parallel()
	f := newMergeWake(t, true)
	booted := f.bootedOutbox()
	booted.dispatch = ineligibleLaunchClient{f.client}
	logs := mergeWakeLogs(booted)
	if err := booted.mergeQueueRemoval(t.Context(), mustOutboxRow(t, f.key, f.removal, time.Now()), f.removal); err != nil {
		t.Fatalf("the dequeue notice of a merger whose launch Dispatch no longer holds eligible = %v, want it finished undelivered", err)
	}
	requireMergeWakeLogged(t, logs, mergeWakeUndelivered, "Dispatch no longer holds the merger's launch eligible")
	f.requireNothingSent(t, "after Dispatch refused the merger's launch")
}

// The listener refuses a native merger's removal as a message (413, 400): the row ends at its run
// with the one refusal line, as the positional path's role publish does
// (TestEveryKindThatPublishesToARoleEndsOnTheListenersRefusal). A 503 of a bus that did not answer
// and a 404 for a session the listener does not know keep the row for its retry.
func TestANativeMergersRemovalTheListenerRefusesAsAMessageEndsWithItsRefusalLine(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		name    string
		status  int
		body    string
		refusal string
	}{
		{"the listener's 413 for a message past the max payload", http.StatusRequestEntityTooLarge, listenerTooLarge, listenerTooLargeError},
		{"the listener's 400 for a field it requires", http.StatusBadRequest, listenerFieldRequired, listenerFieldRequiredError},
		{"control: the listener's 503 of a bus that did not answer", http.StatusServiceUnavailable, listenerBusDown, ""},
		{"control: the listener's 404 for a session it does not know", http.StatusNotFound, `{"error":"no such session"}`, ""},
	} {
		t.Run(answer.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			f := newMergeWake(t, true)
			sent := make(chan listenerwire.SendRequest, 4)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var msg listenerwire.SendRequest
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" || json.NewDecoder(r.Body).Decode(&msg) != nil {
					t.Errorf("unexpected Envoy request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				sent <- msg
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(answer.status)
				_, _ = w.Write([]byte(answer.body))
			}))
			t.Cleanup(listener.Close)
			booted := f.bootedOutbox()
			booted.reportSender = notify.New(listener.URL, "").Send
			logs := &syncBuffer{}
			booted.log = jsonLogger(logs)
			if err := store.Transact(ctx, booted.pool, func(ctx context.Context, tx pgx.Tx) error {
				return booted.records.Enqueue(ctx, tx, mustOutboxRow(t, f.key, f.removal, time.Now().Add(-time.Minute)))
			}); err != nil {
				t.Fatalf("queue the removal: %v", err)
			}
			removals := f.queuedRemovals(t)
			if len(removals) != 1 {
				t.Fatalf("UNKNOWN: the outbox holds %d removals of %s, want the one queued", len(removals), f.key)
			}
			id, key := removals[0].row.ID, record.OutboxPublishKey(removals[0].row.ID, removals[0].row.CreatedAt)
			queued, ok := outboxRowOf(t, booted.pool, id)
			if !ok || queued.Kind != record.OutboxKindMergeQueueRemoval {
				t.Fatalf("UNKNOWN: row %d is %+v (held: %t), want the removal", id, queued, ok)
			}

			if err := booted.runRow(ctx, queued); err != nil {
				t.Fatalf("run row %d: %v", id, err)
			}

			if len(sent) != 1 {
				t.Fatalf("the listener took %d sends, want the row's one send to the merger's session:\n%s", len(sent), logs.String())
			}
			if msg := <-sent; msg.TargetSession != f.session || msg.IdempotencyKey != key {
				t.Fatalf("the send went to %q under %q, want the merger's session %q under the row's key %q", msg.TargetSession, msg.IdempotencyKey, f.session, key)
			}
			refusedLines := loggedLines(t, logs.String(), messageRefusedLine)
			if answer.refusal == "" {
				retried, kept := outboxRowOf(t, booted.pool, id)
				if !kept || retried.Attempts != queued.Attempts+1 || len(refusedLines) != 0 {
					t.Fatalf("after the %d the row is kept: %t with %d attempts, and the refusal lines are %v; want the row kept for its retry, %d attempts, and no refusal line:\n%s",
						answer.status, kept, retried.Attempts, refusedLines, queued.Attempts+1, logs.String())
				}
				return
			}
			if _, kept := outboxRowOf(t, booted.pool, id); kept {
				t.Fatalf("the row is kept after the listener's %d, want it finished at its run:\n%s", answer.status, logs.String())
			}
			errorLines := loggedLines(t, logs.String(), `"level":"ERROR"`)
			if len(errorLines) != 1 || errorLines[0]["msg"] != messageRefusedLine {
				t.Fatalf("the lines at Error are %v, want the one line %q:\n%s", errorLines, messageRefusedLine, logs.String())
			}
			line := errorLines[0]
			for field, want := range map[string]any{"row": float64(id), "kind": string(record.OutboxKindMergeQueueRemoval), "issue": f.key, "attempts": float64(queued.Attempts)} {
				if line[field] != want {
					t.Errorf("the refusal line's %s = %v, want %v", field, line[field], want)
				}
			}
			said, _ := line["error"].(string)
			if want := fmt.Sprintf("the listener refused the message itself (%d: %s)", answer.status, answer.refusal); !strings.Contains(said, f.session) || !strings.Contains(said, want) {
				t.Errorf("the refusal line's error = %q, want it to name the session %s and %q", said, f.session, want)
			}
			if failed := loggedLines(t, logs.String(), `"msg":"outbox row failed"`); len(failed) != 0 {
				t.Errorf("logged %v, want no failed row: the refusal line is the row's one line", failed)
			}
		})
	}
}

// taskMergeRemovalTargetOf chooses the merger from Dispatch's view alone. Each row is one branch:
// the removal reaches a merger, is owed to nobody (left), waits, or fails with closedBy's error.
func TestTheMergerATaskWorkflowsDequeueReachesIsChosenFromDispatchsView(t *testing.T) {
	t.Parallel()
	const issue, repo, number, head, moved = "LEGION-9", "acme/widgets", 655, "head-655", "head-656"
	closedAt := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	payload := record.MergeQueueRemoval{Event: 1, Repo: repo, Number: number, Head: head, Reason: "CI_FAILURE"}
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
		{name: "a closed task whose release cannot be read", closedErr: errors.New("the release read failed"),
			failed: "the release read failed", view: view(closedTask)},
		{name: "a latest launch at another head", left: "the merger's latest launch works at another pull request or head",
			view: view(func(v *dispatch.WorkflowSnapshot) { v.Attempts[0].Launches = placed(moved) })},
		{name: "a reopened task whose next merger has not started", waits: "waits for its current merger to launch",
			view: view(func(v *dispatch.WorkflowSnapshot) {
				v.Tasks[0].Attempt, v.Tasks[0].TeamRun, v.Attempts[0].Current = "", "", false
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

// TestConvertedMergeQueueRemovalUsesOnlyTheCurrentDispatchSession is S2's test of the imported
// merger's removal (base line, ContinueScheduler), run on this branch's Dispatch path: the removal
// reaches only the current Dispatch session of the merge run's own attempt, never an earlier
// session or the old role topic, and waits while the project is paused.
func TestConvertedMergeQueueRemovalUsesOnlyTheCurrentDispatchSession(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		live bool
	}{
		{name: "the original worker stays live", live: true},
		{name: "a queued claim has no process to register"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkConvertedMergeQueueRemoval(t, tc.live)
		})
	}
}

const (
	convertedMergeAttempt        = "6e6cd52f-3cbd-4bb4-a30e-9fb20739acba"
	convertedMergeNumber         = 321
	convertedMergeEarlierSession = "ses-original-merger"
)

// convertedMerge is a task-imported issue in merging: Dispatch imported its merge run's merger
// attempt (convertedMergeAttempt), pinned to one open pull request, and the outbox, the workflow and
// the supervisor here deliver its merge-queue removal. With live, the imported merger's claim has a
// live process whose session is convertedMergeEarlierSession.
type convertedMerge struct {
	key             string
	head, staleHead string
	oldToken        claim.Token
	provider        *pgxpool.Pool
	client          *dispatch.HTTPClient
	st              *store.Store
	pool            *store.Pool
	records         record.Store
	workers         *issueRig
	out             *outbox
	received        chan listenerwire.SendRequest
	rolePublishes   *holderPublisher
	observed        *dequeueLaunchClient
	work            *workflowRuntime
	view            dispatch.WorkflowSnapshot
	attempt         dispatch.WorkflowAttempt
	slot            dispatch.WorkflowTaskSlot
}

func newConvertedMerge(t *testing.T, live bool) *convertedMerge {
	t.Helper()
	ctx := t.Context()
	const attemptID, number, earlierSession = convertedMergeAttempt, convertedMergeNumber, convertedMergeEarlierSession
	head, staleHead := dequeueHead(number), dequeueHead(number+1)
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
		Session: earlierSession, SessionFile: "/sessions/original-merger.jsonl"}
	if live {
		worker.State = supervise.StateWorking
		worker.PluginContract = api.DaemonAPIVersion()
		locator, err := workers.rt.Spawn(ctx, runtime.SpawnSpec{Claim: oldToken, Project: workers.project, Tree: key,
			Issue: key, Role: claim.RoleMerger, Generation: worker.Generation})
		if err != nil {
			t.Fatal(err)
		}
		worker.Locator = &locator
	}
	branch := claim.IssueBranch(key)
	writeRecords(t, pool, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		if _, err := tx.Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, 'LEGION', 'An earlier merger', 'merging', 1, 'retro', 'A', 1, true, 'retro', $2, 'main', $2)`,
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
			key, oldToken, branch, startedAgainRepo, number, head, attemptID)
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
	rolePublishes := &holderPublisher{}
	rolePublishes.holdBy(func() string { return earlierSession })
	out := &outbox{pool: pool, records: records, dispatch: client, supervisor: workers.sup, notices: rolePublishes,
		reportSender: notify.New(listener.URL, "").Send, log: quietLogger(), now: time.Now,
		project: workers.project, dispatchProject: "LEGION", gatedSteps: config.DesignGateRootIssues.Steps()}
	engine := workflow.New(records, workflow.Config{Project: workers.project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester}, quietLogger(), workflowtest.Core)
	observed := &dequeueLaunchClient{HTTPClient: client}
	work := &workflowRuntime{pool: pool, records: records, engine: engine, bootStore: st, dispatch: observed, outbox: out,
		projectID: workers.project, dispatchProject: "LEGION", log: quietLogger()}
	if err := work.prepareTaskWorkflow(ctx, key); err != nil {
		t.Fatal(err)
	}
	view := readTypedPlan(t, client, key)
	a, found := taskAttemptOf(view, attemptID)
	if !found || !a.Current || a.Definition.Role != string(claim.RoleMerger) ||
		a.Definition.Repository != startedAgainRepo || a.Definition.PullRequest != number {
		t.Fatalf("Dispatch imported merger %+v, found %t, want the original attempt pinned to %s#%d", a, found, startedAgainRepo, number)
	}
	slot := typedPlanSlot(t, view, a.Task)
	if slot.Attempt != attemptID || !slot.LaunchReady {
		t.Fatalf("selected merge task = %+v, want the original attempt to be launch-ready", slot)
	}
	return &convertedMerge{key: key, head: head, staleHead: staleHead, oldToken: oldToken, provider: provider, client: client,
		st: st, pool: pool, records: records, workers: workers, out: out, received: received, rolePublishes: rolePublishes,
		observed: observed, work: work, view: view, attempt: a, slot: slot}
}

func checkConvertedMergeQueueRemoval(t *testing.T, live bool) {
	t.Helper()
	ctx := t.Context()
	const attemptID, number, earlierSession = convertedMergeAttempt, convertedMergeNumber, convertedMergeEarlierSession
	const replacementSession = "ses-replacement-merger"
	c := newConvertedMerge(t, live)
	key, head, staleHead, oldToken, provider, client := c.key, c.head, c.staleHead, c.oldToken, c.provider, c.client
	st, pool, records, workers, out, received := c.st, c.pool, c.records, c.workers, c.out, c.received
	rolePublishes, observed, work, view, a, slot := c.rolePublishes, c.observed, c.work, c.view, c.attempt, c.slot
	if !live {
		attribute := func(issue *string) {
			t.Helper()
			if _, err := provider.Exec(ctx, `update pull_request_heads set issue_key = $3
				where repo = $1 and number = $2`, startedAgainRepo, number, issue); err != nil {
				t.Fatal(err)
			}
		}
		attribute(nil)
		if pull := taskLaunchPull(readTypedPlan(t, client, key), startedAgainRepo, number); pull != nil {
			t.Fatalf("the assigned merger can read a pull without issue attribution: %+v", pull)
		}
		attribute(&key)
		view = readTypedPlan(t, client, key)
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'hold the merger')`)
	removal := record.MergeQueueRemoval{Event: mergeWakeEvent, Repo: startedAgainRepo, Number: number, Head: head}
	at, err := out.mergingAt(ctx, key, removal.RepoOf, number, head)
	if err != nil || at.NoticeLeft() != "" {
		t.Fatalf("authorized predecessor merge run is not addressable: %+v, %v, refusal %q", at, err, at.NoticeLeft())
	}
	if pull := taskLaunchPull(view, startedAgainRepo, number); pull == nil || pull.Head != head || pull.State != "open" {
		t.Fatalf("the selected merger has no open Dispatch pull at %s: %+v", head, pull)
	}
	dequeue := func(p record.MergeQueueRemoval) error {
		t.Helper()
		return out.mergeQueueRemoval(ctx, mustOutboxRow(t, key, p, time.Now()), p)
	}
	if err := work.launchSelectedTask(ctx, view, slot); err != nil {
		t.Fatal(err)
	}
	if err := dequeue(removal); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("dequeue during pause = %v, want it held", err)
	}
	if len(workers.rt.CallsOf("Spawn")) != boolCount(live) || len(received) != 0 {
		t.Fatal("a pause allowed a new process or a dequeue notice")
	}
	exec(`update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = '' where project = 'LEGION'`)
	wantSession, wantClaim := earlierSession, oldToken
	if !live {
		if err := work.launchSelectedTask(ctx, view, slot); err != nil {
			t.Fatal(err)
		}
		spawn := workers.rt.CallsOf("Spawn")
		if len(spawn) != 1 || spawn[0].Spec.Claim == oldToken {
			t.Fatalf("native reconciliation started %+v, want one new process without reviving the old claim", spawn)
		}
		spec := spawn[0].Spec
		if spec.Repository.String() != startedAgainRepo || spec.ReviewHead != head {
			t.Fatalf("the replacement started with repository %s at %s, want %s at %s",
				spec.Repository, spec.ReviewHead, startedAgainRepo, head)
		}
		wantClaim, wantSession = spec.Claim, replacementSession
		workers.conns.Register(wantClaim, fake.NewConn())
		server := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: workers.sup, BootTokens: api.NewBootTokens(st),
			Project: workers.project, DispatchProject: "LEGION", Pool: pool, Record: records, Trees: st, Dispatch: client,
			Pause: retroLaunchPause{store: st}, Log: quietLogger()}).Handler
		postDequeueRegistration(t, server, spec, wantSession)
		machine, ok := workers.sup.Machine(wantClaim)
		if !ok {
			t.Fatal("the registered merger has no machine")
		}
		if err := machine.Handle(ctx, supervise.RequestReady{Claim: wantClaim, Generation: spec.Generation, Session: wantSession}); err != nil {
			t.Fatal(err)
		}
		c := machine.View().Claim
		if c.Session != wantSession || c.Generation != spec.Generation || c.Locator == nil ||
			(c.State != supervise.StateReady && c.State != supervise.StateIdle) {
			t.Fatalf("the registered replacement is not ready at its exact process: state=%s, session=%s, generation=%d, locator=%t",
				c.State, c.Session, c.Generation, c.Locator != nil)
		}
		view = readTypedPlan(t, client, key)
		slot = typedPlanSlot(t, view, a.Task)
		if !slot.LaunchReady || slot.Attempt != attemptID {
			t.Fatalf("the confirmed launch lost its ready slot after registration: %+v", slot)
		}
		a, _ := taskAttemptOf(view, attemptID)
		bound, found, err := st.LatestTaskLaunch(ctx, key, slot.Key, attemptID)
		if err != nil || !found {
			t.Fatalf("read the saved pre-registration binding: %+v, found=%t, err=%v", bound, found, err)
		}
		binding := taskLaunchBinding(view, a, slot, bound, taskAgentKey(view, a))
		held, err := st.TaskClaimLaunches(ctx, wantClaim)
		if err != nil || !taskSessionPlacementMatches(view, c, held, bound, a, binding.Repository) {
			t.Fatalf("fresh registered merger does not match original task placement: repo=%q, claim_repo=%v, placement=%+v, held=%+v, err=%v",
				binding.Repository, c.WorkingRepository, taskBindingPlace(view, bound.TaskLaunch), held, err)
		}
		if err := work.launchSelectedTask(ctx, view, slot); err != nil {
			t.Fatal(err)
		}
		if observed.session != wantSession || observed.err != nil {
			t.Fatalf("native reconciliation confirmed session %q (want %q), response %v", observed.session, wantSession, observed.err)
		}
	}
	view = readTypedPlan(t, client, key)
	a, _ = taskAttemptOf(view, attemptID)
	launch, saved, err := st.LatestTaskLaunch(ctx, key, slot.Key, attemptID)
	if err != nil || !saved || launch.Claim != wantClaim || launch.Session != wantSession ||
		launch.ProcessGeneration == 0 || launch.ProcessLocator == nil || launch.BindingID == "" || launch.TeamRun != slot.TeamRun {
		t.Fatalf("saved merger launch = %+v, found %t, %v, want the exact native process and session", launch, saved, err)
	}
	current, ok := stashedDequeuePlacement(a, launch.Launch)
	if !ok || current.Session != wantSession || current.Placement == nil || current.Placement.Repository != startedAgainRepo ||
		current.Placement.PullRequest != number || current.Placement.Revision != head {
		t.Fatalf("Dispatch launch = %+v, want the saved session and assigned pull request at %s", current, head)
	}
	if eligible, err := client.TaskLaunchEligible(ctx, launch.TaskLaunch, wantSession, launch.TaskLaunchProof); err != nil || !eligible {
		t.Fatalf("Dispatch eligibility = %t, %v, want the registered merger's exact binding", eligible, err)
	}
	if !live {
		eligible, err := client.TaskLaunchEligible(ctx, launch.TaskLaunch, earlierSession, launch.TaskLaunchProof)
		var refusal *dispatch.Error
		if eligible || !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden {
			t.Fatalf("the older merger session could use the replacement's binding: eligible=%t, response=%v", eligible, err)
		}
	}
	if err := dequeue(record.MergeQueueRemoval{Event: mergeWakeEvent + 1, Repo: startedAgainRepo, Number: number, Head: staleHead}); err != nil {
		t.Fatalf("reject the old head: %v", err)
	}
	if len(received) != 0 {
		t.Fatal("the stale dequeue event received a notice")
	}
	moveHead := func(revision string) {
		t.Helper()
		if _, err := provider.Exec(ctx, `update pull_request_heads set head_sha = $3, verified_repository_head_sha = $3
			where repo = $1 and number = $2`, startedAgainRepo, number, revision); err != nil {
			t.Fatal(err)
		}
	}
	moveHead(staleHead)
	if err := dequeue(removal); err != nil || len(received) != 0 {
		t.Fatalf("dequeue to the former head after Dispatch moved = %v, sent %d; want no delivery", err, len(received))
	}
	moveHead(head)
	if err := dequeue(removal); err != nil {
		t.Fatal(err)
	}
	if len(received) != 1 {
		t.Fatalf("the exact current session received %d messages, want one", len(received))
	}
	msg := <-received
	if msg.TargetSession != wantSession || msg.Message != removal.Message(key, startedAgainRepo) ||
		msg.IdempotencyKey == "" || msg.Handoff == nil || *msg.Handoff {
		t.Fatalf("native dequeue sent %+v, want a live-only notice to %s", msg, wantSession)
	}
	if _, err := client.CloseTaskRelease(ctx, key, slot.Key, dispatch.TaskReleaseClose{TeamRun: launch.TeamRun, Attempt: launch.Attempt}); err != nil {
		t.Fatal(err)
	}
	if err := dequeue(removal); err != nil {
		t.Fatalf("drop the released launch's notice: %v", err)
	}
	if attempts, _ := rolePublishes.snapshot(); len(received) != 0 || attempts != 0 {
		t.Fatalf("a dequeue reached a stale native session or the old role topic: session sends %d, role publishes %d", len(received), attempts)
	}
}

func boolCount(value bool) int {
	if value {
		return 1
	}
	return 0
}

func stashedDequeuePlacement(a dispatch.WorkflowAttempt, number uint64) (dispatch.WorkflowLaunch, bool) {
	for _, launch := range a.Launches {
		if launch.Number == number && !launch.Retired {
			return launch, true
		}
	}
	return dispatch.WorkflowLaunch{}, false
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
