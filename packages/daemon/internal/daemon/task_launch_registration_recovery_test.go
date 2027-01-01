package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire/native"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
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
	if err != nil || !found || c.State != supervise.StateLaunching || c.Session != "" {
		t.Fatalf("initial claim has to be a task-only process that never registered: %+v, found %t, %v", c, found, err)
	}
	if c.EndedWork.Generation != 1 || c.EndedWork.Death != runtime.DeathMissingCheckout || c.Generation == c.EndedWork.Generation {
		t.Fatalf("the earlier checkout marker was not preserved on the new process: %+v, generation %d", c.EndedWork, c.Generation)
	}
	if err := st.CheckLaunch(ctx, c); !errors.Is(err, treelifecycle.ErrLifecycleAbsent) {
		t.Fatalf("legacy launch check for this same process = %v, want the refusal of a tree with no lifecycle", err)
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
	if err != nil || !found || c.State != supervise.StateExhausted || c.ProcessEndedAt().IsZero() ||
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
	if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseNeverRegistered ||
		failed.ProcessEndedAt().IsZero() || failed.ProcessEnded.Generation != launch.ProcessGeneration ||
		failed.ProcessEnded.Incarnation != launch.ProcessLocator.Incarnation || failed.Session != "" {
		t.Fatalf("the unregistered task is not durably exhausted at its deadline: %+v, found %t, %v", failed, found, err)
	}
	for range 2 {
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("observe the failed task launch: %v", err)
		}
	}
	if spawned := launchRig.rt.CallsOf("Spawn"); len(spawned) != 1 {
		t.Fatalf("replaying the failed attempt started %d processes, want only the first", len(spawned))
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

func TestOutsideTaskLaunchRefusalReachesOnlyTheTakingTeamsArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const missingRole, missingModelRole = "auditor", "custom-checker"
	const listedModel, missingModel = "test-provider/listed", "test-provider/unlisted"
	const repository = "acme/widgets"
	state := t.TempDir()
	composer, err := prompts.New(state)
	if err != nil {
		t.Fatal(err)
	}
	launchSpecs := specs{stateDir: state, project: "legion", runtimeName: "tmux", prompts: composer, models: []string{listedModel}}
	repoMetadata := map[string]any{"full_name": repository, "default_branch": "main", "id": 81}
	permissions := map[string]string{"contents": "read", "metadata": "read"}
	installation := map[string]any{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": permissions}
	var roleLists, missingRoleFiles, missingModelFiles, repositoryVersion atomic.Int32
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/app":
			writeOutsideTaskTestJSON(t, w, map[string]any{"id": 1, "slug": "scratch-refusal"})
		case "/app/hook/deliveries":
			writeOutsideTaskTestJSON(t, w, []any{})
		case "/app/installations":
			writeOutsideTaskTestJSON(t, w, []any{installation})
		case "/app/installations/1", "/repos/" + repository + "/installation":
			writeOutsideTaskTestJSON(t, w, installation)
		case "/installation/repositories":
			writeOutsideTaskTestJSON(t, w, map[string]any{"total_count": 1, "repositories": []any{repoMetadata}})
		case "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "scratch-refusal-github-token", permissions)
		case "/repos/" + repository:
			writeOutsideTaskTestJSON(t, w, repoMetadata)
		case "/repos/" + repository + "/git/ref/heads/main":
			head := strings.Repeat(string(rune('a'+repositoryVersion.Load())), 40)
			writeOutsideTaskTestJSON(t, w, map[string]any{"object": map[string]string{"sha": head}})
		case "/repos/" + repository + "/contents/.legion/roles":
			roleLists.Add(1)
			roles := []map[string]any{{"name": missingModelRole + ".md", "type": "file", "size": 90}}
			if req.URL.Query().Get("ref") != strings.Repeat("b", 40) {
				roles = append(roles, map[string]any{"name": missingRole + ".md", "type": "file", "size": 90})
			}
			writeOutsideTaskTestJSON(t, w, roles)
		case "/repos/" + repository + "/contents/.legion/roles/" + missingModelRole + ".md",
			"/repos/" + repository + "/contents/.legion/roles/" + missingRole + ".md":
			if strings.HasSuffix(req.URL.Path, "/"+missingRole+".md") {
				missingRoleFiles.Add(1)
			} else {
				missingModelFiles.Add(1)
			}
			model := listedModel
			if req.URL.Query().Get("ref") == strings.Repeat("c", 40) {
				model = missingModel
			}
			_, _ = w.Write([]byte("---\ntype: testing\nmodel: " + model + "\n---\nCheck the change.\n"))
		default:
			t.Errorf("unexpected GitHub role lookup: %s %s", req.Method, req.URL)
			http.NotFound(w, req)
		}
	}})
	s := newLateEchoScratchOn(t, scratchDispatchOptions{github: github})
	takingIssue := s.issue
	planIssue := createBlockersIssue(t, s.board.base, "LEGION", "Plan held by another team", "", nil)
	putOutboxIssue(t, s.pool, s.records, record.Issue{
		Key: planIssue, Tree: planIssue, Project: "LEGION", Title: "Plan held by another team",
		Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Admitted, Generation: 1,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
	})
	local := openOutboxStore(t, s.pool)
	takingRun, err := local.EnsureAdmittedTaskTeamRun(ctx, "LEGION", takingIssue)
	if err != nil || takingRun == "" {
		t.Fatalf("read the locally admitted taking team: %q, %v", takingRun, err)
	}
	holdSlot(t, s.pool, planIssue)
	openTree(t, s.pool, "LEGION", planIssue)
	planRun, err := local.EnsureAdmittedTaskTeamRun(ctx, "LEGION", planIssue)
	if err != nil || planRun == "" || planRun == takingRun {
		t.Fatalf("read a distinct locally admitted plan team: %q, %v", planRun, err)
	}

	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = local, local
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = local.HasTaskClaim, local.TaskProcessHeld
	rig.sup.deps.Limits.LaunchFailures = 1
	rig.sup.deps.Specs = launchSpecs
	w := &workflowRuntime{
		bootStore: local, pool: s.pool, records: s.records, dispatch: s.client, dispatchProject: "LEGION", projectID: "legion",
		outbox: &outbox{supervisor: rig.sup}, limits: rig.sup.deps.Limits, log: quietLogger(),
	}
	w.apps = bothApps("acme")
	w.repositories = newRepositories(w.dispatchProject, ghrepo.Renames{})
	w.defaultBranches = newDefaultBranches(w.apps, w.repositories, github, time.Minute, time.Now)
	w.roleFiles = newRepositoryRoles(w.apps, w.repositories, github, w.defaultBranches, w.dispatchProject, nil, time.Now, quietLogger())

	takingToken := string(mustClaimToken(t, takingIssue, claim.RoleArchitect))
	planToken := string(mustClaimToken(t, planIssue, claim.RoleArchitect))
	live := newRealServiceRigFor(t, w.dispatchProject, nil, takingToken, planToken)
	conn := live.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(w.dispatchProject, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	publisher := notify.BySide(service, notify.New(live.listener.url, live.listener.bearer))
	takingSession, takingEpoch := live.claims(t, takingToken)
	planSession, planEpoch := live.claims(t, planToken)
	architects, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	var planAttempt string
	for _, team := range []struct{ issue, run, session string }{
		{planIssue, planRun, planSession}, {takingIssue, takingRun, takingSession},
	} {
		setDispatchStatus(t, s.board.base, team.issue, "in_progress")
		token := mustClaimToken(t, team.issue, claim.RoleArchitect)
		if err := s.client.PutRoleHolders(ctx, team.issue, []dispatch.RoleHolder{{Role: "architect", Session: team.session}}); err != nil {
			t.Fatalf("register the architect of %s in Dispatch: %v", team.issue, err)
		}
		if _, _, err := createPinnedForTest(t, architects, ctx, supervise.Claim{
			Token: token, Project: "legion", Tree: team.issue, Issue: team.issue, Role: claim.RoleArchitect,
			State: supervise.StateWorking, Session: team.session,
		}); err != nil {
			t.Fatal(err)
		}
		snapshot := readTypedPlan(t, s.client, team.issue)
		if snapshot.PlanTask == nil || !snapshot.PlanTask.Ready {
			t.Fatalf("the plan task of %s is not ready: %+v", team.issue, snapshot.PlanTask)
		}
		grant, err := s.client.TakeTask(ctx, team.issue, "@plan", dispatch.TaskTake{
			TeamRun: team.run, RequestID: uuid.NewString(), ReadinessRevision: snapshot.PlanTask.ReadinessRevision,
		})
		if err != nil {
			t.Fatalf("take the team's plan in Dispatch: %v", err)
		}
		if team.issue == planIssue {
			planAttempt = grant.Attempt
		}
	}
	s.runner.supervisor, s.runner.notices = architects, publisher
	planID := workflow.PlanID(planIssue, 1)
	_, err = s.client.PutTaskPlan(ctx, planIssue, planID, dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", PlanAttempt: planAttempt, ArchitectSession: planSession,
		Tasks: []dispatch.WorkflowTask{
			{ID: "prior", Role: "tester"},
			{ID: "unrelated-role", Role: "reviewer"}, {ID: "unrelated-model", Role: "reviewer"},
			{ID: "missing-role", Role: missingRole}, {ID: "missing-model", Role: missingModelRole},
		},
	})
	if err != nil {
		t.Fatalf("the plan holder could not select the plan in Dispatch: %v", err)
	}
	selected := readTypedPlan(t, s.client, planIssue)
	if selected.Plan == nil || selected.Plan.ID != planID || selected.Plan.Generation != 1 ||
		selected.PlanTask == nil || selected.PlanTask.Attempt != planAttempt ||
		roleLists.Load() != 0 || missingRoleFiles.Load() != 0 || missingModelFiles.Load() != 0 {
		t.Fatalf("selection must keep the plan holder's attempt without a repository role read: plan=%+v holder=%+v lists=%d role files=%d model files=%d",
			selected.Plan, selected.PlanTask, roleLists.Load(), missingRoleFiles.Load(), missingModelFiles.Load())
	}

	queue, err := newTaskIssueQueue(w, s.client, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkRole := func(ctx context.Context, issue string, task dispatch.WorkflowTask, repo ghrepo.Repository) error {
		role := claim.Role(task.Role)
		branch, definition, err := w.readOutsideTaskRole(ctx, repo, 0, role)
		if err != nil {
			return err
		}
		_, err = launchSpecs.resolveTaskRole(ctx, supervise.Claim{Issue: issue, Role: role},
			taskLaunchSpec{Definition: task, Outside: true, RepositoryRole: definition}, repo, branch)
		return err
	}
	take := func(t *testing.T, task string) dispatch.TaskGrant {
		t.Helper()
		source := readTypedPlan(t, s.client, planIssue)
		grant, err := queue.takeOutsideTask(ctx, takingIssue, takingRun, takingSession, source, "default/"+task, checkRole, func() error { return nil })
		if err != nil || grant.Attempt == "" {
			t.Fatalf("the outside team could not take %s: %+v (%v)", task, grant, err)
		}
		return grant
	}
	readHeld := func(t *testing.T, task, id string) (dispatch.WorkflowSnapshot, dispatch.WorkflowTaskSlot, dispatch.WorkflowAttempt) {
		t.Helper()
		source := readTypedPlan(t, s.client, planIssue)
		slot, _, found := outsideTaskSlot(source, "default/"+task)
		attempt, held := taskAttemptOf(source, id)
		if !found || !held || !attempt.Current || slot.Attempt != id || slot.TeamRun != takingRun ||
			attempt.TeamIssue != takingIssue || attempt.TeamRun != takingRun {
			t.Fatalf("Dispatch did not keep %s with the taking team: slot %+v, attempt %+v", task, slot, attempt)
		}
		return source, slot, attempt
	}
	readBinding := func(t *testing.T, key, attempt string) store.SavedTaskLaunch {
		t.Helper()
		binding, found, err := local.LatestTaskLaunch(ctx, planIssue, key, attempt)
		if err != nil || !found || binding.TeamRun != takingRun || binding.BindingID == "" || binding.Launch == 0 {
			t.Fatalf("read the original task's launch binding: %+v, found %t, error %v", binding, found, err)
		}
		return binding
	}
	start := func(t *testing.T, task, id string, role claim.Role, model string) store.SavedTaskLaunch {
		t.Helper()
		source, slot, attempt := readHeld(t, task, id)
		n := len(rig.rt.CallsOf("Spawn"))
		if err := w.applyOutsideTask(ctx, source, slot, attempt, s.client, nil); err != nil {
			t.Fatalf("start %s: %v", task, err)
		}
		binding := readBinding(t, slot.Key, id)
		starts := rig.rt.CallsOf("Spawn")
		if len(starts) != n+1 || starts[n].Spec.Claim != binding.Claim || starts[n].Spec.Role != role ||
			starts[n].Spec.Model != model || binding.ProcessLocator == nil || binding.ProcessGeneration == 0 {
			t.Fatalf("%s did not start the bound process in the selected role %s on %q: binding %+v, starts %+v", task, role, model, binding, starts[n:])
		}
		return binding
	}
	prior := take(t, "prior")
	startedPrior := start(t, "prior", prior.Attempt, claim.RoleTester, "")
	_, _, priorAttempt := readHeld(t, "prior", prior.Attempt)
	if len(priorAttempt.Launches) != 1 || priorAttempt.Launches[0].BindingID != startedPrior.BindingID || priorAttempt.Launches[0].Placement == nil {
		t.Fatalf("Dispatch has no prior launch bound to its running process: %+v", priorAttempt.Launches)
	}
	var takingAfter, planAfter uint64
	for _, tc := range []struct {
		task, role, cause, model, unrelated string
		version                             int32
	}{
		{"missing-role", missingRole, "undefined", "", "unrelated-role", 1},
		{"missing-model", missingModelRole, "unavailable", missingModel, "unrelated-model", 2},
	} {
		t.Run(tc.task, func(t *testing.T) {
			grant := take(t, tc.task)
			repositoryVersion.Store(tc.version)
			t.Cleanup(func() { repositoryVersion.Store(0) })
			beforeLists, beforeRoleFiles, beforeModelFiles := roleLists.Load(), missingRoleFiles.Load(), missingModelFiles.Load()
			spawns, resumes := len(rig.rt.CallsOf("Spawn")), len(rig.rt.CallsOf("Resume"))
			source, slot, attempt := readHeld(t, tc.task, grant.Attempt)
			if !slot.LaunchReady {
				t.Fatalf("Dispatch did not ready %s for the taking team's launch: %+v", tc.task, slot)
			}
			if err := w.applyOutsideTask(ctx, source, slot, attempt, s.client, nil); err != nil && !errors.Is(err, supervise.ErrLaunchesRanOut) {
				t.Fatalf("attempt to launch %s: %v", slot.Key, err)
			}
			if roleLists.Load() <= beforeLists || missingRoleFiles.Load() != beforeRoleFiles ||
				(missingModelFiles.Load() > beforeModelFiles) != (tc.model != "") ||
				len(rig.rt.CallsOf("Spawn")) != spawns || len(rig.rt.CallsOf("Resume")) != resumes {
				t.Fatalf("%s: lists %d→%d, role files %d→%d, model files %d→%d, spawns %d→%d, resumes %d→%d: want a refused start after the distinct repository lookup",
					slot.Key, beforeLists, roleLists.Load(), beforeRoleFiles, missingRoleFiles.Load(), beforeModelFiles, missingModelFiles.Load(),
					spawns, len(rig.rt.CallsOf("Spawn")), resumes, len(rig.rt.CallsOf("Resume")))
			}
			failed := readBinding(t, slot.Key, grant.Attempt)
			if failed.ProcessLocator != nil || failed.Session != "" {
				t.Fatalf("refusal left a process or session on %s: %+v", slot.Key, failed)
			}
			after, _, afterAttempt := readHeld(t, tc.task, grant.Attempt)
			_, _, afterPrior := readHeld(t, "prior", prior.Attempt)
			priorBinding := readBinding(t, startedPrior.Task, prior.Attempt)
			if after.Plan == nil || after.Plan.ID != selected.Plan.ID || after.Plan.Generation != selected.Plan.Generation ||
				!reflect.DeepEqual(after.Plan.Tasks, selected.Plan.Tasks) || after.PlanTask == nil ||
				after.PlanTask.TeamRun != planRun || after.PlanTask.Attempt != planAttempt ||
				!reflect.DeepEqual(afterAttempt.Definition, attempt.Definition) ||
				!reflect.DeepEqual(afterPrior.Launches, priorAttempt.Launches) ||
				priorBinding.BindingID != startedPrior.BindingID || priorBinding.ProcessGeneration != startedPrior.ProcessGeneration ||
				!reflect.DeepEqual(priorBinding.ProcessLocator, startedPrior.ProcessLocator) || priorBinding.EndedAt != nil {
				t.Fatalf("the refusal changed plan custody, the task, or the earlier running binding: plan=%+v holder=%+v task=%+v prior=%+v", after.Plan, after.PlanTask, afterAttempt, priorBinding)
			}
			if err := s.runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			stored := live.storedIn(t, native.RoleMailboxStream, grant.Attempt)
			takingNotices := readRefusalMailbox(t, live, publisher, takingToken, takingSession, takingEpoch, &takingAfter, tc.task)
			planNotices := readRefusalMailbox(t, live, publisher, planToken, planSession, planEpoch, &planAfter, tc.task)
			if len(takingNotices) != 1 || len(planNotices) != 0 || stored != 1 {
				t.Fatalf("taking architect received %+v, plan architect received %+v; want one notice to the taking architect alone (stored copies: %d)",
					takingNotices, planNotices, stored)
			}
			notice := takingNotices[0]
			identity := strings.FieldsFunc(notice.Reason, func(r rune) bool { return r == ' ' || r == ',' || r == '.' })
			if notice.Kind != "worker-died" || notice.Role != claim.Role(tc.role) ||
				!slices.Contains(identity, slot.Key) || !slices.Contains(identity, grant.Attempt) ||
				!slices.Contains(identity, fmt.Sprint(failed.Launch)) {
				t.Fatalf("notice did not identify refused task %s, attempt %s, launch %d, role %s: %+v",
					slot.Key, grant.Attempt, failed.Launch, tc.role, notice)
			}
			if notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseLaunchRefused) {
				t.Fatalf("notice did not mark %s as a launch refusal: %+v", slot.Key, notice.Failure)
			}
			for _, reason := range []string{notice.Failure.StartFailure, notice.Failure.Detail} {
				if !strings.Contains(reason, tc.role) || !strings.Contains(reason, tc.cause) ||
					(tc.model != "" && !strings.Contains(reason, tc.model)) {
					t.Fatalf("notice did not explain the launch refusal for %s (role %s, cause %s, model %q): %q",
						slot.Key, tc.role, tc.cause, tc.model, reason)
				}
			}
			t.Logf("%s: plan=%s generation=%d prior-binding=%s launch=%s/%d reason=%q; stored=%d, recipient=%s copies=%d, plan-holder=%s copies=%d",
				slot.Key, planID, after.Plan.Generation, priorBinding.BindingID, grant.Attempt, failed.Launch, notice.Failure.StartFailure, stored, takingSession, len(takingNotices), planSession, len(planNotices))

			unrelated := take(t, tc.unrelated)
			unrelatedStart := start(t, tc.unrelated, unrelated.Attempt, claim.RoleReviewer, "")
			t.Logf("unrelated task %s started while %s was still refused", unrelatedStart.Attempt, grant.Attempt)
			repositoryVersion.Store(0)
			m, unpin, found, err := rig.sup.MachineOf(ctx, failed.Claim)
			if err != nil || !found {
				t.Fatalf("read the refused worker %s: found %t, error %v", failed.Claim, found, err)
			}
			defer unpin()
			c := m.View().Claim
			retry := supervise.TaskRetry{Generation: c.Generation, By: supervise.AskedByOperator}
			if c.Pending != nil {
				retry.Launch, retry.Binding = c.Pending.TaskLaunch, c.Pending.ID
			}
			if err := m.PrepareTaskRetry(ctx, retry); err != nil {
				t.Fatalf("retry the original task after restoring its role and model: %v", err)
			}
			corrected := start(t, tc.task, grant.Attempt, claim.Role(tc.role), listedModel)
			t.Logf("corrected task %s started as attempt %s launch %d binding %s", slot.Key, corrected.Attempt, corrected.Launch, corrected.BindingID)
		})
	}
}

func readRefusalMailbox(t *testing.T, live *realServiceRig, publisher notify.Roles, token, session string, epoch uint64, after *uint64, label string) []record.Notice {
	t.Helper()
	barrier := "after launch refusal " + label
	if sent, err := publisher.Publish(t.Context(), notify.RoleTopicPrefix+token, barrier, nil, uuid.NewString()); err != nil || sent.Holder != session {
		t.Fatalf("send mailbox barrier to %s: %+v, %v", session, sent, err)
	}
	request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{
		HeldRole: native.HeldRole{Role: token, Project: "LEGION", HolderEpoch: epoch}, After: *after,
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := native.DecodeRoleCatchupAnswer(live.calls(t, session, native.RoleCallVerbCatchup, request))
	if err != nil || page.Result != native.RoleCatchupResultPage || page.More || page.GapAt != 0 || len(page.Copies) == 0 {
		t.Fatalf("read %s's mailbox: %+v, %v", session, page, err)
	}
	var notices []record.Notice
	for index, copy := range page.Copies {
		var envelope idleRigEnvelope
		if err := json.Unmarshal([]byte(copy.Body), &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.PayloadSummary == barrier && index == len(page.Copies)-1 {
			*after = page.Next
			return notices
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil {
			t.Fatal(err)
		}
		notices = append(notices, notice)
	}
	t.Fatalf("mailbox %s has no final barrier after %s", session, label)
	return nil
}

func TestASelectedTaskWhoseRoleCannotResolveFailsItsLaunchAndTellsTheArchitectWhy(t *testing.T) {
	t.Parallel()
	const task, listed, unlisted = "build", "test-provider/listed", "test-provider/unlisted"
	for _, tc := range []struct {
		name, role, reason string
		inputs             []dispatch.WorkflowAttempt
		remedies           []string
	}{
		{name: "a role with no role block", role: "auditor", reason: `task role "auditor" is undefined for ` + custodyTestIssue},
		{name: "a role whose model the deployment does not list", role: "checker", reason: `task role "checker" uses unavailable model "` + unlisted + `"`},
		{
			name: "a check of separate revisions", role: "reviewer",
			reason:   `task "build" attests inputs a, b at different revisions`,
			remedies: []string{"task that joins", "pull_request"},
			inputs: []dispatch.WorkflowAttempt{
				{ID: "a-attempt", Task: "a", Report: &report.Receipt{Facts: report.Facts{Commit: "aaaa7ea4919b09d87d4eded8c9fd40ff2636f666"}}},
				{ID: "b-attempt", Task: "b", Report: &report.Receipt{Facts: report.Facts{Commit: "baaa7ea4919b09d87d4eded8c9fd40ff2636f666"}}},
			},
		},
		{
			name: "a check across repositories", role: "reviewer",
			reason:   `task "build" attests inputs a, b in different repositories`,
			remedies: []string{"Give each repository its own check"},
			inputs: []dispatch.WorkflowAttempt{
				{ID: "a-attempt", Task: "a", Definition: dispatch.WorkflowTask{Repository: "acme/widgets"},
					Report: &report.Receipt{Facts: report.Facts{Commit: "aaaa7ea4919b09d87d4eded8c9fd40ff2636f666"}}},
				{ID: "b-attempt", Task: "b", Definition: dispatch.WorkflowTask{Repository: "acme/gadgets"},
					Report: &report.Receipt{Facts: report.Facts{Commit: "baaa7ea4919b09d87d4eded8c9fd40ff2636f666"}}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			rig := newIssueRig(t)
			rig.sup.store, rig.sup.deps.Store = st, st
			rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			rig.sup.deps.Limits.LaunchFailures = 1
			if len(tc.inputs) == 0 {
				rig.sup.deps.Specs = specs{stateDir: t.TempDir(), project: "legion", models: []string{listed},
					repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
						return []stepplan.PlanRole{{Name: "checker", Type: stepplan.TypeTesting, Model: unlisted, Prompt: "# Checker"}}, nil
					}}
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			client := placedRecoveryDispatch{&registrationRecoveryDispatch{store: st, team: take.TeamRun, task: task}}
			w := &workflowRuntime{
				bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
				dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: rig.sup}, limits: rig.sup.deps.Limits,
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: task, Role: tc.role}, Current: true}}}
			for _, input := range tc.inputs {
				snapshot.Attempts[0].Inputs = append(snapshot.Attempts[0].Inputs, dispatch.WorkflowInput{Attempt: input.ID, Attests: true})
				snapshot.Attempts = append(snapshot.Attempts, input)
			}
			slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
			client.snapshot = &snapshot
			launched := w.launchSelectedTask(ctx, snapshot, slot)
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
			if err != nil || !found {
				t.Fatalf("the selected task has no launch (launch error %v): found %t, %v", launched, found, err)
			}
			failed, found, err := st.ReadClaim(ctx, launch.Claim)
			if err != nil || !found || len(rig.rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("the refused %s claim has state %s, found %t (%v), and %d process starts",
					tc.role, failed.State, found, err, len(rig.rt.CallsOf("Spawn")))
			}
			if len(tc.inputs) != 0 {
				if failed.State != supervise.StateQueued || failed.Budgets.LaunchFailures != 0 || failed.LastStartFailure != "" {
					t.Fatalf("the unjoined check claim is %s with %d launch failures and start failure %q, want it queued and uncharged",
						failed.State, failed.Budgets.LaunchFailures, failed.LastStartFailure)
				}
			} else if failed.State != supervise.StateExhausted || !strings.Contains(failed.LastStartFailure, tc.reason) {
				t.Fatalf("the unavailable %s claim is %s with start failure %q, want it exhausted with %q",
					tc.role, failed.State, failed.LastStartFailure, tc.reason)
			}
			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("observe the failed task launch: %v", err)
			}
			var payload []byte
			var notices int
			if err := st.Pool().QueryRow(ctx, `select count(*), (array_agg(payload))[1] from outbox
				where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, custodyTestIssue).Scan(&notices, &payload); err != nil {
				t.Fatalf("read the architect's failed-launch notice: %v", err)
			}
			if notices != 1 {
				t.Fatalf("the architect has %d failed-launch notices, want one", notices)
			}
			var notice record.Notice
			if err := json.Unmarshal(payload, &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Role != claim.Role(tc.role) || notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseLaunchRefused) ||
				!strings.Contains(notice.Failure.StartFailure, tc.reason) || !strings.Contains(notice.Failure.Detail, tc.reason) ||
				slices.ContainsFunc(tc.remedies, func(remedy string) bool { return !strings.Contains(notice.Failure.Detail, remedy) }) {
				t.Fatalf("the architect's notice = %+v with failure %+v, want the %s launch refused with %q", notice, notice.Failure, tc.role, tc.reason)
			}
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
	snapshot          *dispatch.WorkflowSnapshot
}

func (d *registrationRecoveryDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	if d.snapshot != nil {
		return *d.snapshot, nil
	}
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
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

type placedRecoveryDispatch struct{ *registrationRecoveryDispatch }

func (d placedRecoveryDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, n uint64, binding report.Binding) (report.Confirmation, error) {
	confirmed, err := d.registrationRecoveryDispatch.ConfirmTaskLaunch(ctx, issue, attempt, n, binding)
	if confirmed.Placement != nil {
		confirmed.Placement.Repository = "acme/widgets"
	}
	return confirmed, err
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
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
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
