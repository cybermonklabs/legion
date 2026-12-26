package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestUnregisteredTaskProcessEndsUnderExactCustodyBeforeConfirmingItsReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	clock := &heldClock{}
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim = clock, st.HasTaskClaim
	r.sup.deps.TaskProcessHeld = st.TaskProcessHeld
	const task = "build"
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &registrationRecoveryDispatch{store: st, team: take.TeamRun, task: task}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(taskAgentKey(snapshot, snapshot.Attempts[0])))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{
		Token: worker, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateQueued, Generation: 1,
		EndedWork: supervise.EndedWork{Cause: "the earlier checkout failed", Death: runtime.DeathMissingCheckout, At: clock.Now(), Generation: 1},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	first, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || first.ProcessGeneration == 0 || first.ProcessLocator == nil {
		t.Fatalf("initial exact launch = %+v, found %t, %v", first, found, err)
	}
	c, found, err := st.ReadClaim(ctx, first.Claim)
	if err != nil || !found || c.TreeEpoch != 0 || c.State != supervise.StateLaunching || c.Session != "" {
		t.Fatalf("initial claim has to be a task-only process that never registered: %+v, found %t, %v", c, found, err)
	}
	if c.EndedWork.Generation != 1 || c.EndedWork.Death != runtime.DeathMissingCheckout || c.Generation == c.EndedWork.Generation {
		t.Fatalf("the earlier checkout marker was not preserved on the new process: %+v, generation %d", c.EndedWork, c.Generation)
	}
	if err := st.CheckLaunch(ctx, c); err == nil || !strings.Contains(err.Error(), "unbound lifecycle epoch") {
		t.Fatalf("legacy launch check for this same process = %v, want the unbound epoch refusal", err)
	}

	const other = "LEGION-210"
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Independent work', 'implementing', 1, 'in_progress', 'B', 2)`, other); err != nil {
		t.Fatal(err)
	}
	entered, held, committed := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	release := sync.OnceFunc(func() { close(held) })
	go func() {
		committed <- store.TransactScoped(ctx, st.Pool(), "update another issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `update issues set title = 'Independent write committed' where key = $1`, other); err != nil {
				return err
			}
			close(entered)
			<-held
			return nil
		})
	}()
	defer func() {
		release()
		if err := <-committed; err != nil {
			t.Errorf("independent issue write: %v", err)
		}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	blocked, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	err = st.CheckLaunch(blocked, c)
	cancel()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the occupied legacy gate did not stop a legacy launch check: %v", err)
	}

	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Uncertain})
	clock.advance(runtime.RegistrationDeadline(r.sup.deps.Timeouts.Boot, r.sup.deps.Timeouts.RegistrationIntervals, r.rt.ProvisionBound()))
	fired := make(chan int, 1)
	go func() { fired <- clock.fireKind(supervise.TimerRegistration) }()
	select {
	case n := <-fired:
		if n != 1 {
			t.Fatalf("fired %d registration deadlines, want one", n)
		}
	case <-time.After(3 * time.Second):
		release()
		<-fired
		t.Fatal("the exact task’s registration deadline waited for an independent issue’s legacy write gate")
	}
	c, found, err = st.ReadClaim(ctx, first.Claim)
	if err != nil || !found || c.State != supervise.StateLaunching || !c.ProcessEndedAt().IsZero() || c.Budgets.LaunchFailures != 0 {
		t.Fatalf("an uncertain stop was recorded as an end: %+v, found %t, %v", c, found, err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("an uncertain first process let %d processes start, want one", len(calls))
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})
	clock.advance(r.sup.deps.Timeouts.Probe)
	if n := clock.fireKind(supervise.TimerRegistration); n != 1 {
		t.Fatalf("fired %d registration checks, want one for the confirmed process end", n)
	}
	c, found, err = st.ReadClaim(ctx, first.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() ||
		c.ProcessEnded.Generation != first.ProcessGeneration || c.ProcessEnded.Incarnation != first.ProcessLocator.Incarnation || c.Budgets.LaunchFailures != 1 {
		t.Fatalf("registration recovery did not durably end the same process and charge once: %+v, found %t, %v", c, found, err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || !slices.Contains(client.denied, uint64(2)) {
		t.Fatalf("a refused Dispatch confirmation permitted a replacement: spawns=%d refused=%v", len(calls), client.denied)
	}
	client.acceptReplacement = true
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	replacement, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || replacement.Launch != 2 || replacement.ProcessGeneration <= first.ProcessGeneration || len(r.rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("replacement = %+v, found %t, %v, spawns=%d; want a confirmed launch two in a new process", replacement, found, err, len(r.rt.CallsOf("Spawn")))
	}
	if n := clock.liveOfKind(supervise.TimerRegistration); n != 1 {
		t.Fatal("the replacement did not get its own registration deadline")
	}
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})
	clock.advance(runtime.RegistrationDeadline(r.sup.deps.Timeouts.Boot, r.sup.deps.Timeouts.RegistrationIntervals, r.rt.ProvisionBound()))
	if n := clock.fireKind(supervise.TimerRegistration); n != 1 {
		t.Fatalf("fired %d replacement deadlines, want one", n)
	}
	c, found, err = st.ReadClaim(ctx, replacement.Claim)
	if err != nil || !found || c.State != supervise.StateFailed || c.ProcessEndedAt().IsZero() ||
		c.ProcessEnded.Generation != replacement.ProcessGeneration || c.FailureCause != supervise.CauseNeverRegistered ||
		c.Budgets.LaunchFailures != r.sup.deps.Limits.LaunchFailures || len(r.rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("the exhausted claim has no durable matching terminal proof: %+v, found %t, %v", c, found, err)
	}
}

func TestFailedTaskLaunchNotifiesItsArchitect(t *testing.T) {
	t.Parallel()
	const issue, task, architectSession = custodyTestIssue, "build", "ses_del3_architect"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	gated := taskImportGatedOutboxPool(t, st.Pool())
	launchRig := newIssueRig(t)
	clock := &heldClock{}
	launchRig.sup.store, launchRig.sup.deps.Store = st, st
	launchRig.sup.deps.Clock, launchRig.sup.deps.TaskClaim = clock, st.HasTaskClaim
	launchRig.sup.deps.TaskProcessHeld = st.TaskProcessHeld
	launchRig.sup.deps.Limits.LaunchFailures = 1

	take, err := st.ReserveTaskTake(ctx, issue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	client := &registrationRecoveryDispatch{store: st, team: take.TeamRun, task: task}
	w := &workflowRuntime{
		bootStore: st, pool: gated, records: records, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: launchRig.sup}, limits: launchRig.sup.deps.Limits,
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("start the Dispatch-confirmed task: %v", err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, issue, task, custodyTestAttempt)
	if err != nil || !found || launch.Launch != 1 || launch.ProcessLocator == nil || len(launchRig.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the runtime did not start the exact task process: %+v, found %t, %v", launch, found, err)
	}

	launchRig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})
	timeouts := launchRig.sup.deps.Timeouts
	clock.advance(runtime.RegistrationDeadline(timeouts.Boot, timeouts.RegistrationIntervals, launchRig.rt.ProvisionBound()))
	if n := clock.fireKind(supervise.TimerRegistration); n != 1 {
		t.Fatalf("fired %d registration deadlines, want one", n)
	}
	failed, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseNeverRegistered ||
		failed.ProcessEndedAt().IsZero() || failed.ProcessEnded.Generation != launch.ProcessGeneration ||
		failed.ProcessEnded.Incarnation != launch.ProcessLocator.Incarnation || failed.Session != "" {
		t.Fatalf("the unregistered task did not durably fail at its deadline: %+v, found %t, %v", failed, found, err)
	}
	for range 2 {
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("observe the failed task launch: %v", err)
		}
	}
	var id int64
	var createdAt time.Time
	if err := st.Pool().QueryRow(ctx, `select min(id), min(created_at) from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'
		having count(*) = 1`, issue).Scan(&id, &createdAt); err != nil {
		t.Fatalf("expected one durable failed-launch notice after replaying the observation: %v", err)
	}
	t.Logf("task %s, attempt %s, launch %d failed to register and queued notice row %d", task, custodyTestAttempt, launch.Launch, id)

	architects, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect := mustClaimToken(t, issue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, architects, ctx, supervise.Claim{
		Token: architect, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect,
		State: supervise.StateWorking, Session: architectSession,
	}); err != nil {
		t.Fatalf("create the working architect: %v", err)
	}
	listener := newNoticeListener()
	listener.holds(string(architect), architectSession)
	listener.refuseUnheldRoles()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := &outbox{
		pool: gated, records: records, now: time.Now, dispatchProject: "LEGION", project: "legion", log: quietLogger(),
		notices: notify.New(server.URL, "test-token"), supervisor: architects,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the queued failed-launch notice: %v", err)
	}
	topic := architectTopic(t, issue)
	sent := listener.acceptedOn(topic)
	if len(sent) != 1 {
		var lastError string
		if err := st.Pool().QueryRow(ctx, `select coalesce(last_error, '') from outbox where id = $1`, id).Scan(&lastError); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the delivery outcome for notice row %d: %v", id, err)
		}
		t.Fatalf("the working architect received %d failed-launch notices, want one (row %d, last error %q)", len(sent), id, lastError)
	}
	published := sent[0]
	var notice record.Notice
	if err := json.Unmarshal([]byte(published.Payload), &notice); err != nil {
		t.Fatal(err)
	}
	if published.Message != "worker-died on "+issue || published.DedupeKey != record.OutboxPublishKey(id, createdAt) ||
		notice.Kind != "worker-died" || notice.Role != claim.RoleImplementer ||
		notice.Reason != "Task build, attempt "+custodyTestAttempt+", launch 1." ||
		notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseNeverRegistered) {
		t.Fatalf("the architect received %+v with failure %+v, want the exact failed implementer launch and original delivery key", published, notice.Failure)
	}
	if _, present := outboxRowOf(t, st.Pool(), id); present {
		t.Fatalf("accepted notice row %d was not settled", id)
	}
	if err := runner.RunOnce(ctx); err != nil || len(listener.acceptedOn(topic)) != 1 {
		t.Fatalf("the settled notice did not stay delivered once: %v", err)
	}
	t.Logf("the architect %s received and settled the original notice row %d exactly once", architect, id)
}

func TestUnavailableRepositoryRoleReportsToTheTakingTeamAndKeepsOtherWorkRunning(t *testing.T) {
	t.Parallel()
	const (
		project = "LEGION"
		team    = custodyTestIssue
		source  = "LEGION-210"
		repo    = "acme/widgets"
		dir     = "/repos/acme/widgets/contents/.legion/roles"
	)
	for _, tc := range []struct {
		name, reason string
		files        map[string]string
	}{
		{"missing role", `"checker" is undefined`, nil},
		{"unavailable model", `"unavailable/model"`, map[string]string{
			dir + "@" + trunkHead:            `[{"name":"checker.md","type":"file"}]`,
			dir + "/checker.md@" + trunkHead: "---\ntype: testing\nmodel: unavailable/model\n---\n# Checker\nCheck the work.\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', $1, 'Original work', 'implementing', 1, 'in_progress', 'B', 1)`, source); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, team); err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, team, "@plan", 1)
			if err != nil {
				t.Fatal(err)
			}
			planTask := dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", Attempt: "own-plan", TeamRun: take.TeamRun}
			client := &editedOutsidePlacementClient{
				placedAttemptsClient: placedAttemptsClient{
					taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun},
					issue:                      source,
					sessions:                   map[string]string{},
					first:                      report.Placement{Workspace: "pod", PlaceKey: source + "/check", Repository: repo, Revision: placedRevision},
					next:                       report.Placement{Workspace: "worktree", PlaceKey: source + "/build", Repository: repo, Revision: placedRevision},
				},
				teamSnapshot: dispatch.WorkflowSnapshot{Issue: team, Project: project, Open: true, Labeled: true, PlanTask: &planTask,
					Attempts: []dispatch.WorkflowAttempt{{ID: planTask.Attempt, TaskKey: planTask.Key, TeamIssue: team, TeamProject: project, TeamRun: take.TeamRun, Current: true}}},
			}
			bound := func(key, attempt, role, place string) (dispatch.WorkflowTaskSlot, dispatch.WorkflowAttempt) {
				return dispatch.WorkflowTaskSlot{ID: key, Key: key, Attempt: attempt, TeamRun: take.TeamRun, LaunchReady: true, ReadinessRevision: 6},
					dispatch.WorkflowAttempt{ID: attempt, Task: key, TaskKey: key, TeamIssue: team, TeamProject: project, TeamRun: take.TeamRun,
						Current: true, Definition: dispatch.WorkflowTask{ID: key, Role: role, Repository: repo, Workspace: &place}}
			}
			checkSlot, checker := bound("check", custodyTestAttempt, "checker", "pod")
			buildSlot, builder := bound("build", nextPlacedAttempt, "implementer", "worktree")
			snapshot := dispatch.WorkflowSnapshot{Issue: source, Project: project, Open: true,
				Tasks: []dispatch.WorkflowTaskSlot{checkSlot, buildSlot}, Attempts: []dispatch.WorkflowAttempt{checker, builder}}

			github := newRoleFileGitHub(t, tc.files)
			files := newTestRoleFiles(github, nil, &bytes.Buffer{})
			composer, err := prompts.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", runtimeName: "kubernetes", prompts: composer,
				models: []string{"available/model"}, repositoryRoles: files.definedRoles}
			records := record.NewStore()
			gated := taskImportGatedOutboxPool(t, st.Pool())
			w := &workflowRuntime{bootStore: st, pool: gated, records: records, dispatch: client, dispatchProject: project, projectID: "legion",
				defaultBranches: newDefaultBranches(roleTokens{}, nil, github.url, time.Minute, time.Now),
				outbox:          &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits}
			if err := w.applyOutsideTasks(ctx, snapshot, client); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("selected checker launch error = %v, want %s", err, tc.reason)
			}
			check, found, err := st.LatestTaskLaunch(ctx, source, "check", checker.ID)
			if err != nil || !found || check.ProcessGeneration != 0 {
				t.Fatalf("checker launch = %+v, found %t, %v; want a selected launch without a process", check, found, err)
			}
			failed, found, err := st.ReadClaim(ctx, check.Claim)
			if err != nil || !found || failed.State != supervise.StateFailed || failed.Locator != nil {
				t.Fatalf("the missing role did not fail its own claim: %+v, found %t, %v", failed, found, err)
			}
			build, found, err := st.LatestTaskLaunch(ctx, source, "build", builder.ID)
			if err != nil || !found || build.ProcessGeneration == 0 {
				t.Fatalf("eligible build launch = %+v, found %t, %v; want a started process", build, found, err)
			}
			if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || calls[0].Spec.Claim != build.Claim {
				t.Fatalf("only the eligible build should have started; got %d runtime starts", len(calls))
			}
			architects, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			listener := newNoticeListener()
			listener.refuseUnheldRoles()
			for _, issue := range []string{team, source} {
				architect := mustClaimToken(t, issue, claim.RoleArchitect)
				session := "ses-architect-" + issue
				if _, _, err := createPinnedForTest(t, architects, ctx, supervise.Claim{
					Token: architect, Project: "legion", Issue: issue, Tree: issue, Role: claim.RoleArchitect, State: supervise.StateWorking, Session: session,
				}); err != nil {
					t.Fatal(err)
				}
				listener.holds(string(architect), session)
			}
			server := httptest.NewServer(listener)
			defer server.Close()
			runner := &outbox{pool: gated, records: records, now: time.Now, dispatchProject: project, project: "legion", log: quietLogger(),
				notices: notify.New(server.URL, "test-token"), supervisor: architects, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			buildClaim, found, err := st.ReadClaim(ctx, build.Claim)
			if err != nil || !found || buildClaim.Locator == nil || !buildClaim.ProcessEndedAt().IsZero() {
				t.Fatalf("eligible build lost its process: %+v, found %t, %v", buildClaim, found, err)
			}
			process, live, err := r.rt.FindTaskProcess(ctx, build.Claim, build.ProcessGeneration)
			if err != nil || !live || process.Incarnation != buildClaim.Locator.Incarnation {
				t.Fatalf("the eligible build process is no longer running: %t, %v", live, err)
			}
			sent := listener.acceptedOn(architectTopic(t, team))
			if len(sent) != 1 || len(listener.acceptedOn(architectTopic(t, source))) != 0 {
				t.Fatalf("taking team architect received %d notices, source architect received %d; want one to the taking team only",
					len(sent), len(listener.acceptedOn(architectTopic(t, source))))
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(sent[0].Payload), &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Role != "checker" || notice.Failure == nil || !strings.Contains(notice.Failure.Detail, tc.reason) {
				t.Fatalf("taking team architect got %+v, want the reason %s for the checker launch", notice, tc.reason)
			}
			t.Logf("%s received %q; %s still runs as %s", sent[0].Topic, notice.Failure.Detail, build.Claim, process.Incarnation)
		})
	}
}

type registrationRecoveryDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	store             *store.Store
	team, task        string
	denied            []uint64
	acceptReplacement bool
	retiredFirst      bool
}

func (d *registrationRecoveryDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, n uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || attempt != custodyTestAttempt || binding.TeamRun != d.team || binding.BindingID == "" || binding.ReadinessRevision != 6 {
		return report.Confirmation{}, errors.New("confirmation did not use the exact task launch fence")
	}
	if n > 1 && (!d.retiredFirst || !d.acceptReplacement) {
		d.denied = append(d.denied, n)
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}, nil
}

func (d *registrationRecoveryDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, n uint64) (report.Retirement, error) {
	ended, err := d.store.TaskLaunches(ctx, issue, d.task)
	if err != nil {
		return report.Retirement{}, err
	}
	if n != 1 || !slices.ContainsFunc(ended, func(l store.SavedTaskLaunch) bool {
		return l.Attempt == attempt && l.Launch == n && l.EndedAt != nil && l.ProcessGeneration > 0
	}) {
		return report.Retirement{}, errors.New("Dispatch was asked to retire an unproven process end")
	}
	d.retiredFirst = true
	return report.Retirement{}, nil
}

func TestAStalePluginEndsTheExactTaskProcessBeforeRequestingAnotherLaunch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.PluginRelaunchable = true
	const task = "build"
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &registrationRecoveryDispatch{store: st, team: take.TeamRun, task: task}
	w := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: task, Role: "implementer"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil || !found || launch.ProcessLocator == nil {
		t.Fatalf("exact task launch = %+v, found %t, %v", launch, found, err)
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, launch.Claim)
	if err != nil || !found {
		t.Fatalf("exact task machine found %t, %v", found, err)
	}
	defer unpin()
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Alive}, fake.ProbeResult{Kind: runtime.Gone})
	err = m.Handle(ctx, supervise.RequestRegister{Claim: launch.Claim, Generation: launch.ProcessGeneration,
		Session: "ses-old-plugin", SessionFile: "/sessions/old-plugin.jsonl", PluginContract: r.sup.deps.PluginContract - 1})
	if err == nil {
		t.Fatal("registration with an old plugin succeeded")
	}
	c, found, err := st.ReadClaim(ctx, launch.Claim)
	if err != nil || !found || c.State != supervise.StateQueued || c.ProcessEndedAt().IsZero() ||
		c.ProcessEnded.Generation != launch.ProcessGeneration || c.ProcessEnded.Incarnation != launch.ProcessLocator.Incarnation ||
		c.PluginRelaunchFor != r.sup.deps.PluginContract ||
		c.Budgets.LaunchFailures != 0 || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("old plugin recovery = %+v, found %t, %v; want the exact process ended, with its replacement still subject to Dispatch", c, found, err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 || !slices.Contains(client.denied, uint64(2)) {
		t.Fatalf("the stale plugin could bypass the exact retry confirmation: spawns=%d refused=%v", len(calls), client.denied)
	}
}
