package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const mixedPodArchitectTask = "architect-original-task"

type mixedPodAgent struct {
	token   claim.Token
	task    string
	attempt string
	program string
	launch  store.SavedTaskLaunch
	saved   supervise.Claim
}

type mixedPodRig struct {
	*backlogReopenRig
	top     *testing.T
	st      *store.Store
	rt      *fake.Runtime
	clock   *heldClock
	sup     *supervisor
	boot    func() *supervisor
	closes  bool
	issues  []string
	heads   map[string]string
	agents  map[string][]*mixedPodAgent
	frozen  int
	foreign string
	ended   map[claim.Token]runtime.Locator
}

func newMixedPodRig(t *testing.T, issues int, closes bool) *mixedPodRig {
	t.Helper()
	const project, repo, repositoryID = "LEGION", "acme/widgets", 102
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{env: createsStaged})
	keys := []string{createScratchDispatchIssue(t, board.base, "legion")}
	for n := 1; n < issues; n++ {
		var next scratchIssue
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": project, "title": fmt.Sprintf("Issue %d", n+1), "labels": []string{"legion"}}, &next, asPerson)
		keys = append(keys, next.Key)
	}
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/LEGION", map[string]any{"default_repository": repo}, nil)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	if _, err := db.Exec(ctx, `insert into project_repository_ids (project, repo, repository_id)
		values ($1, $2, $3) on conflict (project, repo) do update set repository_id = excluded.repository_id`, project, repo, repositoryID); err != nil {
		t.Fatal(err)
	}
	st := openOutboxStore(t, isolatedOutboxPool(t))
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Microsecond)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: project, projectID: "legion",
		log: quietLogger(), now: clock.Now, records: record.NewStore()}
	r := &backlogReopenRig{t: t, ctx: ctx, board: board, client: client, w: w}
	r.restart()
	m := &mixedPodRig{backlogReopenRig: r, top: t, st: st, rt: r.rt, clock: clock, closes: closes, issues: keys,
		heads: map[string]string{}, agents: map[string][]*mixedPodAgent{}, ended: map[claim.Token]runtime.Locator{}}
	m.rt.Now = clock.Now
	oldPrompts, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commandPrompts, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	m.boot = func() *supervisor {
		t.Helper()
		if m.closes {
			m.w.engine = workflow.New(m.w.records, workflow.Config{Project: m.w.dispatchProject, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			m.w.admission = admit.New(m.w.records, m.w.engine, len(m.issues), m.w.dispatchProject, quietLogger())
		}
		sup := m.w.outbox.supervisor
		registry, runs := taskway.NewRegistry(), newTaskwayRuns()
		pods := &launcherPods{Runtime: m.rt, registry: registry, image: []string{shimwire.AgentProgramClaudeCode}}
		runs.serve(taskway.NewAgents(), registry, sup.post, st, clock.Now, quietLogger())
		moves := func(role claim.Role) bool { return role == claim.RoleImplementer }
		backendFor := func(role claim.Role) runtime.Backend {
			if moves(role) {
				return runtime.BackendClaude
			}
			return runtime.BackendOmp
		}
		programOf := agentPrograms(moves, backendFor)
		m.w.agentRuns, m.w.agentProgramOf = runs, programOf
		m.w.now, m.w.limits = clock.Now, supervise.Limits{LaunchFailures: 3}
		sup.deps.Runtime, sup.deps.Clock = pods, clock
		sup.deps.TaskClaim, sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
		sup.deps.Store = launchGatedStore{Store: st, release: &projectRelease{}, podTries: m.w.podTriesStopped}
		sup.deps.CheckProcessStart = m.w.checkProcessStart
		sup.deps.AgentRun, sup.deps.TaskByCommand = runs.ordered, taskByCommand(programOf, pods, runs)
		sup.deps.Specs = taskLeftSpecs{repository: ghrepo.MustParse(repo), Specs: specs{
			stateDir: t.TempDir(), project: m.w.projectID, prompts: oldPrompts, commandPrompts: commandPrompts,
			appOwners: noAppOwners, log: quietLogger(), agentRole: moves, agentRun: runs.ordered, runtime: pods,
			backendFor: backendFor,
		}}
		m.sup = sup
		return sup
	}
	m.boot()
	git := fixturegit.Isolated(t, t.TempDir())
	root := t.TempDir()
	remote, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	git.Run(root, fixturegit.InitBare(remote, "main")...)
	git.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	git.Run(seed, "git", "commit", "--allow-empty", "-m", "base")
	base := git.Run(seed, "git", "rev-parse", "HEAD")
	for i, key := range keys {
		dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]string{"repo": repo, "status": "in_progress"}, nil, asPerson)
		branch := claim.IssueBranch(key)
		git.Run(seed, "git", "commit", "--allow-empty", "-m", "published work of "+key)
		git.Run(seed, "git", "push", "--quiet", remote, "HEAD:refs/heads/"+branch, "HEAD:refs/heads/"+branch+"-work")
		m.heads[key] = git.Run(root, "git", "--git-dir="+remote, "rev-parse", "refs/heads/"+branch)
		number := 41 + 2*i
		for j, ref := range []string{branch, branch + "-work"} {
			if _, err := db.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, attribution_source,
				 attribution_complete, event_at, checked_at, verified_head_repository, verified_repository_head_sha,
				 verified_repository_event_at, pull_repository_id, pull_request_id,
				 verified_repository_pull_repository_id, verified_repository_pull_request_id)
				values ($1, $2, $3, $4, 'main', $5, 'open', $6, 'title_body', true, $7, $7, $1, $3, $7, $8, $9, $8, $9)`,
				repo, number+j, m.heads[key], ref, base, key, clock.Now(), repositoryID, number+j+1000); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
			values ($1, $1, $2, $1, 'implementing', 1, 'in_progress', $1, 1, $3, $3, 'main')`, key, project, repo); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, $3)`, key, i, clock.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := st.OpenTreeLifecycle(ctx, m.w.projectID, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatal(err)
		}
		if _, err := client.PutTaskPlan(ctx, key, workflow.PlanID(key, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{
				{ID: backlogReopenTask, Role: "tester", Type: "testing", Repository: repo, PullRequest: number, Merges: new(false)},
				{ID: "work", Role: "implementer", Type: "implementation", Repository: repo, PullRequest: number + 1, Merges: new(false)},
			},
		}); err != nil {
			t.Fatal(err)
		}
		m.issue = key
		m.reconcile("to take both tasks")
		m.reconcile("to start the workers")
		snapshot, _ := m.read()
		if len(snapshot.Tasks) != 2 {
			t.Fatalf("Dispatch lists %d tasks for %s, want both workers' tasks", len(snapshot.Tasks), key)
		}
		architect := mustClaimToken(t, key, claim.RoleArchitect)
		agents := []*mixedPodAgent{{token: architect}}
		for _, slot := range snapshot.Tasks {
			launch, found, err := st.LatestTaskLaunch(ctx, key, slot.Key, slot.Attempt)
			if err != nil || !found || launch.ProcessLocator == nil {
				t.Fatalf("%s task %s launch found %t, error %v, want a recorded process", key, slot.Key, found, err)
			}
			program := ""
			if slot.ID == "work" {
				program = shimwire.AgentProgramClaudeCode
			}
			agent := &mixedPodAgent{token: launch.Claim, task: slot.Key, attempt: slot.Attempt, program: program, launch: launch}
			m.ready(m.machine(launch.Claim), "session-"+key+"-"+slot.ID)
			agents = append(agents, agent)
		}
		m.reconcile("to give each worker its original task")
		a, unpin, _, err := m.sup.Create(ctx, supervise.Claim{Token: architect, Project: m.w.projectID, Tree: key, Issue: key,
			Role: claim.RoleArchitect, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(unpin)
		m.handle(a, supervise.RequestSpawn{Claim: architect})
		m.ready(a, "session-"+key+"-architect")
		m.handle(a, supervise.RequestDeliver{Claim: architect, ID: mixedPodArchitectTask, Task: "Review the two checks."})
		a.Wait()
		for _, agent := range agents {
			m.machine(agent.token).Wait()
			agent.saved = m.claimRow(agent.token)
			if agent.saved.Locator == nil || agent.saved.Session == "" {
				t.Fatalf("%s holds no ready process before its pod fails: %+v", agent.token, agent.saved)
			}
		}
		if task := agents[0].saved.Pending; task == nil || task.ID != mixedPodArchitectTask {
			t.Fatalf("the architect of %s holds %+v, want its original task", key, task)
		}
		m.agents[key] = agents
	}
	if got := m.starts(); got != 3*issues {
		t.Fatalf("started %d processes, want an architect and two workers for each of %d issues", got, issues)
	}
	return m
}

func (m *mixedPodRig) holdForeignIssue() {
	m.t.Helper()
	m.foreign = "OTHER-7"
	if _, err := m.st.Pool().Exec(m.ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'OTHER', 'Foreign issue', 'implementing', 1, 'in_progress', 'Z', 1)`, m.foreign); err != nil {
		m.t.Fatal(err)
	}
	if err := store.Transact(m.ctx, m.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.StopPodTries(ctx, tx, m.foreign, m.clock.Now())
	}); err != nil {
		m.t.Fatal(err)
	}
}

func (m *mixedPodRig) machine(token claim.Token) *supervise.Machine {
	m.t.Helper()
	machine, unpin, found, err := m.sup.MachineOf(m.ctx, token)
	if err != nil || !found {
		m.t.Fatalf("load %s: found %t, err %v", token, found, err)
	}
	m.top.Cleanup(unpin)
	return machine
}

func (m *mixedPodRig) handle(machine *supervise.Machine, event supervise.Event) {
	m.t.Helper()
	if err := machine.Handle(m.ctx, event); err != nil {
		m.t.Fatalf("apply %T: %v", event, err)
	}
}

func (m *mixedPodRig) ready(machine *supervise.Machine, session string) {
	m.t.Helper()
	c := machine.Claim()
	m.sup.deps.Conns.(*fake.Conns).Register(c.Token, fake.NewConn())
	m.handle(machine, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: m.sup.deps.PluginContract})
	m.handle(machine, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: session})
	machine.Wait()
}

func (m *mixedPodRig) claimRow(token claim.Token) supervise.Claim {
	m.t.Helper()
	c, found, err := m.st.ReadClaim(m.ctx, token)
	if err != nil || !found {
		m.t.Fatalf("read %s: found %t, err %v", token, found, err)
	}
	return c
}

func (m *mixedPodRig) starts() int {
	return len(m.rt.CallsOf("Spawn")) + len(m.rt.CallsOf("Resume"))
}

func (m *mixedPodRig) held(issue string) bool {
	m.t.Helper()
	held, err := store.ReadOnly(m.ctx, m.st.Pool(), "read the issue's pod hold", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.PodTriesStopped(ctx, tx, issue)
	})
	if err != nil {
		m.t.Fatal(err)
	}
	return held
}

func (m *mixedPodRig) freezeMade(issue string, created time.Time) runtime.PodFailure {
	m.t.Helper()
	m.clock.advance(time.Minute)
	m.frozen++
	f := runtime.PodFailure{Issue: issue, Pod: "agents/" + strings.ToLower(issue), PodUID: fmt.Sprintf("%s-pod-%d", strings.ToLower(issue), m.frozen),
		Node: "worker-node-7", At: m.clock.Now(), Created: created, Frozen: true, Cause: "the launcher stopped answering its probe"}
	m.report(f)
	return f
}

func (m *mixedPodRig) freeze(issue string) runtime.PodFailure {
	m.t.Helper()
	return m.freezeMade(issue, m.clock.Now())
}

func (m *mixedPodRig) report(f runtime.PodFailure) {
	m.t.Helper()
	failures := &podFailures{}
	failures.workflow.Store(m.w)
	if err := failures.failed(m.ctx, f); err != nil {
		m.t.Fatalf("report the failure of the pod of %s: %v", f.Issue, err)
	}
}

func (m *mixedPodRig) reportAgain(f runtime.PodFailure) {
	m.t.Helper()
	m.clock.advance(time.Minute)
	f.At = m.clock.Now()
	m.report(f)
}

func (m *mixedPodRig) lose(issue string) {
	m.t.Helper()
	for _, agent := range m.agents[issue] {
		machine := m.machine(agent.token)
		c := machine.Claim()
		if c.Locator == nil {
			m.t.Fatalf("%s has no process to lose with its pod", agent.token)
		}
		if err := m.rt.Stop(m.ctx, *c.Locator); err != nil {
			m.t.Fatalf("end the process of %s with its pod: %v", agent.token, err)
		}
		m.ended[agent.token] = *c.Locator
		m.observeEnd(machine, agent.token)
	}
}

func (m *mixedPodRig) observeEnd(machine *supervise.Machine, token claim.Token) {
	m.t.Helper()
	loc, ended := m.ended[token]
	if !ended {
		return
	}
	if c := machine.Claim(); c.Locator == nil || c.Locator.Incarnation != loc.Incarnation {
		delete(m.ended, token)
		return
	}
	err := machine.Handle(m.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: loc,
		Kind: runtime.Gone, At: m.clock.Now(), Cause: runtime.DeathCause{Kind: runtime.DeathPodFroze}}})
	if err != nil && !errors.Is(err, errPodTriesStopped) {
		m.t.Fatalf("observe the frozen pod of %s: %v", token, err)
	}
	machine.Wait()
	after := machine.Claim()
	switch {
	case err != nil:
	case after.Locator == nil || after.Locator.Incarnation != loc.Incarnation || after.State == supervise.StateQueued:
		delete(m.ended, token)
	default:
		m.t.Fatalf("the end of the pod left %s %s on its process %s", token, after.State, loc.Incarnation)
	}
}

func (m *mixedPodRig) restartDaemon() {
	m.t.Helper()
	current := m.t
	m.t = m.top
	defer func() { m.t = current }()
	m.restart()
	m.boot()
}

func (m *mixedPodRig) recover(issues ...string) {
	m.t.Helper()
	for _, issue := range issues {
		for _, agent := range m.agents[issue] {
			machine := m.machine(agent.token)
			err := machine.Handle(m.ctx, supervise.RecordedDeath{Claim: agent.token, Generation: machine.Claim().Generation})
			if err != nil && !errors.Is(err, supervise.ErrLaunchWaits) && !errors.Is(err, supervise.ErrRetryOwedRelaunch) && !errors.Is(err, errPodTriesStopped) {
				m.t.Logf("the recovery of %s answered %v", agent.token, err)
			}
		}
	}
	m.resume(issues...)
}

func (m *mixedPodRig) resume(issues ...string) {
	m.t.Helper()
	for _, issue := range issues {
		for _, agent := range m.agents[issue] {
			m.observeEnd(m.machine(agent.token), agent.token)
		}
		m.issue = issue
		for range 3 {
			m.reconcile("to let the agents of the issue go on")
		}
		architect := m.machine(m.agents[issue][0].token)
		if !architect.RetryWaitingLaunch() {
			m.t.Logf("the architect of %s has no waiting launch to retry: state %s", issue, architect.Claim().State)
		}
		architect.Wait()
		m.reconcile("after the architect's retry")
	}
}

func (m *mixedPodRig) settle(issues ...string) {
	m.t.Helper()
	m.clock.advance(time.Minute)
	for _, issue := range issues {
		for _, agent := range m.agents[issue] {
			machine := m.machine(agent.token)
			if c := machine.Claim(); c.Locator != nil && c.State == supervise.StateLaunching {
				m.ready(machine, agent.saved.Session)
			}
		}
		m.issue = issue
		m.reconcile("to give each resumed worker its task again")
	}
}

func (m *mixedPodRig) resumesOf(token claim.Token, calls []fake.Call) []fake.Call {
	var of []fake.Call
	for _, call := range calls {
		if call.Spec.Claim == token {
			of = append(of, call)
		}
	}
	return of
}

func (m *mixedPodRig) budgetsKept(t *testing.T, why string, issues ...string) {
	t.Helper()
	for _, issue := range issues {
		for _, agent := range m.agents[issue] {
			if got := m.claimRow(agent.token).Budgets; got != agent.saved.Budgets {
				t.Errorf("%s: the pod failure charged %s: budget %+v, want %+v as before its pod failed", why, agent.token, got, agent.saved.Budgets)
			}
		}
	}
}

func (m *mixedPodRig) startsRefused(t *testing.T, why string, issues ...string) {
	t.Helper()
	for _, issue := range issues {
		for _, agent := range m.agents[issue] {
			if err := m.w.checkProcessStart(m.ctx, m.claimRow(agent.token)); !errors.Is(err, errPodTriesStopped) {
				t.Errorf("%s: the start gate lost the pod hold of %s: %v", why, agent.token, err)
			}
		}
	}
}

func (m *mixedPodRig) resumedOnItsWork(t *testing.T, why string, since int, issue string) {
	t.Helper()
	resumed := m.rt.CallsOf("Resume")[since:]
	for _, agent := range m.agents[issue] {
		calls := m.resumesOf(agent.token, resumed)
		if len(calls) != 1 {
			c := m.claimRow(agent.token)
			t.Errorf("%s: %s resumed %d times, want once: it is %s with process %v", why, agent.token, len(calls), c.State, c.Locator)
			continue
		}
		spec := calls[0].Spec
		if spec.ResumeSessionID != agent.saved.Session || spec.ResumeSessionFile != agent.saved.SessionFile || spec.AgentProgram != agent.program {
			t.Errorf("%s: %s did not resume its original session and protocol %q: got session %q, file %q, protocol %q",
				why, agent.token, agent.program, spec.ResumeSessionID, spec.ResumeSessionFile, spec.AgentProgram)
		}
		now := m.claimRow(agent.token)
		if now.Budgets != agent.saved.Budgets {
			t.Errorf("%s: %s resumed with budget %+v, want %+v: no pod failure is its own", why, agent.token, now.Budgets, agent.saved.Budgets)
		}
		if agent.task == "" {
			if now.Pending == nil || now.Pending.ID != mixedPodArchitectTask {
				t.Errorf("%s: the old-protocol architect of %s holds %+v, want its original task", why, issue, now.Pending)
			}
			continue
		}
		if spec.ReviewHead != m.heads[issue] {
			t.Errorf("%s: %s resumed at revision %s, want its last pushed revision %s", why, agent.token, spec.ReviewHead, m.heads[issue])
		}
		launch, found, err := m.st.LatestTaskLaunch(m.ctx, issue, agent.task, agent.attempt)
		if err != nil || !found || launch.Claim != agent.token || launch.Attempt != agent.launch.Attempt {
			t.Errorf("%s: the task %s of %s is on launch %+v, found %t, err %v, want its original attempt %s of %s",
				why, agent.task, issue, launch, found, err, agent.launch.Attempt, agent.token)
		}
	}
}

func (m *mixedPodRig) noResumes(t *testing.T, why string, since int, issues ...string) {
	t.Helper()
	resumed := m.rt.CallsOf("Resume")[since:]
	for _, issue := range issues {
		for _, agent := range m.agents[issue] {
			if calls := m.resumesOf(agent.token, resumed); len(calls) != 0 {
				t.Errorf("%s: %s of the held issue %s resumed %d times, want none", why, agent.token, issue, len(calls))
			}
		}
	}
}

func (m *mixedPodRig) latestNotice(t *testing.T, issue string) string {
	t.Helper()
	var reason string
	if err := m.st.Pool().QueryRow(m.ctx, `select payload->>'reason' from outbox where kind = $1 and issue = $2 order by id desc limit 1`,
		string(record.OutboxKindControllerNotice), issue).Scan(&reason); err != nil {
		t.Fatalf("read the controller notice of %s: %v", issue, err)
	}
	return reason
}

var noticeRetryCommand = regexp.MustCompile("`legion controller retry (--issue ([A-Z]+-[0-9]+)|--all)`")

func retryRequestsOf(t *testing.T, notice string) (issue, all api.IssueRetryRequest) {
	t.Helper()
	found := 0
	for _, command := range noticeRetryCommand.FindAllStringSubmatch(notice, -1) {
		switch {
		case command[1] == "--all":
			all, found = api.IssueRetryRequest{All: true}, found|2
		default:
			issue, found = api.IssueRetryRequest{Issue: command[2]}, found|1
		}
	}
	if found != 3 {
		t.Fatalf("the notice %q names no retry command for its issue and for all issues", notice)
	}
	return issue, all
}

type retryActor struct {
	name  string
	grant func() string
}

func (m *mixedPodRig) retryActors() (func(api.IssueRetryRequest, string) []string, []retryActor) {
	m.t.Helper()
	controllerGrant, post := controllerPodRetry(m.t, m.backlogReopenRig)
	personGrant := func() string {
		var grant api.GrantResponse
		post("/legion/v1/grants", map[string]any{}, "pod-recovery-operator", &grant)
		return grant.GrantID
	}
	retry := func(request api.IssueRetryRequest, grant string) []string {
		request.GrantID = grant
		var answer api.IssueRetryResponse
		post("/legion/v1/issues/retry", request, "", &answer)
		slices.Sort(answer.Issues)
		return answer.Issues
	}
	return retry, []retryActor{{"controller", func() string { return controllerGrant }}, {"person", personGrant}}
}

func (m *mixedPodRig) holdAgain(t *testing.T, issue string) {
	t.Helper()
	for range 3 {
		m.freeze(issue)
	}
	if !m.held(issue) {
		t.Fatalf("three more pods of %s failed in a row after its agents were ready, and it is not held", issue)
	}
	m.lose(issue)
}

// Two issues of the project each run an old-protocol architect and a worker on each protocol in one pod,
// and a third issue of another project is held too. Each pod reaches the limit of failures in a row before
// any turn ends, and one failure is reported again across a restart without counting twice. No agent is
// charged, and no agent of a held pod starts before a release, even after a restart. The retry commands of
// the controller's notice, run by the controller, let the issue they name, or every held issue of the
// project, go on, and no other. Each released agent resumes once on its own task, conversation, protocol
// and pushed revision.
func TestHeldMixedPodsGoOnOnlyWhereTheControllersRetryReaches(t *testing.T) {
	t.Parallel()
	heldMixedPodRetries(t, "controller")
}

// The same held mixed pods as in the controller's case go on only where a person's retry reaches, with the
// commands of the controller's notice, and a later failure of one agent in a pod that answers changes that
// agent alone.
func TestHeldMixedPodsGoOnOnlyWhereAPersonsRetryReaches(t *testing.T) {
	t.Parallel()
	heldMixedPodRetries(t, "person")
}

func heldMixedPodRetries(t *testing.T, by string) {
	m := newMixedPodRig(t, 2, false)
	a, b := m.issues[0], m.issues[1]
	m.holdForeignIssue()
	step := func(name string, run func(t *testing.T)) {
		top := m.t
		if !t.Run(name, func(t *testing.T) {
			m.t = t
			defer func() { m.t = top }()
			run(t)
		}) {
			t.FailNow()
		}
	}

	if by == "controller" {
		step("each pod reaches the limit once per failure before any turn ends", func(t *testing.T) {
			before := m.starts()
			m.freeze(a)
			second := m.freeze(a)
			m.restartDaemon()
			m.reportAgain(second)
			if m.held(a) {
				t.Fatalf("after two frozen pods of %s and one of them reported again across a restart the issue is held, want a pod failure counted once", a)
			}
			m.freeze(a)
			for range 3 {
				m.freeze(b)
			}
			for _, issue := range []string{a, b} {
				if !m.held(issue) {
					t.Fatalf("the pod of %s failed three times in a row, and the issue is not held", issue)
				}
				if notice := m.latestNotice(t, issue); !strings.Contains(notice, fmt.Sprintf("The pod of %s failed 3 times in a row", issue)) {
					t.Errorf("the controller's notice of %s is %q, want the count of three failures in a row", issue, notice)
				}
			}
			m.lose(a)
			m.lose(b)
			if got := m.starts(); got != before {
				t.Fatalf("while held the runtime started %d processes in total, want the original %d", got, before)
			}
			m.budgetsKept(t, "when the pods were held", a, b)
		})

		step("no agent of a held pod starts even after a restart", func(t *testing.T) {
			before := m.starts()
			m.restartDaemon()
			m.startsRefused(t, "after the restart", a, b)
			m.recover(a, b)
			if got := m.starts(); got != before {
				t.Fatalf("while held the runtime started %d processes in total, want the original %d", got, before)
			}
			m.budgetsKept(t, "after the restart", a, b)
		})
	} else {
		step("each pod reaches the limit and holds every agent", func(t *testing.T) {
			before := m.starts()
			for _, issue := range []string{a, b} {
				m.holdAgain(t, issue)
			}
			if got := m.starts(); got != before {
				t.Fatalf("while held the runtime started %d processes in total, want the original %d", got, before)
			}
			m.budgetsKept(t, "when the pods were held", a, b)
		})
	}

	retry, actors := m.retryActors()
	actor := actors[slices.IndexFunc(actors, func(r retryActor) bool { return r.name == by })]
	held := func(t *testing.T, why string, want ...string) {
		t.Helper()
		var got []string
		for _, issue := range []string{a, b, m.foreign} {
			if m.held(issue) {
				got = append(got, issue)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v stay held, want %v", why, got, want)
		}
	}
	named, other := a, b
	if by != "controller" {
		named, other = b, a
	}
	step("the notice's issue command as "+by+" lets only its issue go on", func(t *testing.T) {
		one, _ := retryRequestsOf(t, m.latestNotice(t, named))
		if one.Issue != named {
			t.Fatalf("the notice of %s names the retry of %s", named, one.Issue)
		}
		resumed, spawned := len(m.rt.CallsOf("Resume")), len(m.rt.CallsOf("Spawn"))
		if got := retry(one, actor.grant()); !slices.Equal(got, []string{named}) {
			t.Fatalf("the answer names %v, want [%s]", got, named)
		}
		held(t, "after the retry of one issue", other, m.foreign)
		m.resume(a, b)
		m.resumedOnItsWork(t, "after the retry of "+named, resumed, named)
		m.noResumes(t, "after the retry of "+named, resumed, other)
		if got := len(m.rt.CallsOf("Spawn")); got != spawned {
			t.Errorf("the retry of %s made %d fresh starts, want only resumes", named, got-spawned)
		}
		m.settle(named)
		for _, agent := range m.agents[named] {
			agent.saved = m.claimRow(agent.token)
		}
	})
	step("the notice's project command as "+by+" lets every held issue of the project go on", func(t *testing.T) {
		m.holdAgain(t, named)
		_, all := retryRequestsOf(t, m.latestNotice(t, named))
		resumed := len(m.rt.CallsOf("Resume"))
		want := []string{a, b}
		if got := retry(all, actor.grant()); !slices.Equal(got, want) {
			t.Fatalf("the answer names %v, want %v", got, want)
		}
		held(t, "after the retry of the project", m.foreign)
		m.resume(a, b)
		for _, issue := range want {
			m.resumedOnItsWork(t, "after the retry of the project", resumed, issue)
		}
		m.settle(a, b)
		for _, issue := range want {
			for _, agent := range m.agents[issue] {
				agent.saved = m.claimRow(agent.token)
			}
		}
	})
	if by == "controller" {
		return
	}
	step("a failed start of one agent in a pod that answers changes that agent's count alone", func(t *testing.T) {
		worker := m.agents[a][1]
		machine := m.machine(worker.token)
		c := machine.Claim()
		if c.Locator == nil {
			t.Fatalf("the worker %s has no process", worker.token)
		}
		resumed := len(m.rt.CallsOf("Resume"))
		failed := errors.New("the agent program exited before it was ready")
		m.rt.ScriptResume(fake.SpawnResult{Err: failed})
		if err := m.rt.Stop(m.ctx, *c.Locator); err != nil {
			t.Fatalf("end the process of %s: %v", worker.token, err)
		}
		if err := machine.Handle(m.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone,
			At: m.clock.Now()}}); err != nil {
			t.Fatalf("observe the end of the process of %s: %v", worker.token, err)
		}
		machine.Wait()
		m.issue = a
		snapshot, _ := m.read()
		if err := m.w.applyTaskSnapshot(m.ctx, snapshot, m.client, nil); err == nil || !strings.Contains(err.Error(), failed.Error()) {
			t.Fatalf("the pass that starts the worker whose process ended answered %v, want its failed start", err)
		}
		if calls := m.resumesOf(worker.token, m.rt.CallsOf("Resume")[resumed:]); len(calls) != 1 {
			t.Fatalf("the worker %s tried %d starts after its process ended, want one", worker.token, len(calls))
		}
		if got, want := m.claimRow(worker.token).Budgets.LaunchFailures, worker.saved.Budgets.LaunchFailures+1; got != want {
			t.Errorf("the failed start of %s left its failed starts at %d, want %d", worker.token, got, want)
		}
		for _, agent := range append(slices.Clone(m.agents[a]), m.agents[b]...) {
			if agent.token == worker.token {
				continue
			}
			if got := m.claimRow(agent.token).Budgets; got != agent.saved.Budgets {
				t.Errorf("the failed start of %s changed the budget of %s to %+v, want %+v", worker.token, agent.token, got, agent.saved.Budgets)
			}
		}
		if m.held(a) {
			t.Errorf("one agent's failed start in a pod that answers held %s", a)
		}
	})
}

// Two issues each run an old-protocol architect and a worker on each protocol in one pod, and each pod
// reaches the limit of failures in a row. A person stops one issue and closes the other: both holds end,
// and nothing starts, even after a restart and the daemon's own retries. The closed issue stays closed.
// Only the person's move of the stopped issue back to Todo lets its architect and both workers resume once
// on their own tasks, conversations and protocols, with no retry command.
func TestAStoppedAndAClosedMixedPodLoseTheirHoldsAndOnlyTheMoveResumesTheStoppedOne(t *testing.T) {
	t.Parallel()
	m := newMixedPodRig(t, 2, true)
	stopped, closed := m.issues[0], m.issues[1]
	for _, issue := range m.issues {
		for range 3 {
			m.freeze(issue)
		}
		if !m.held(issue) {
			t.Fatalf("three failures in a row of the pod of %s before any turn ended left it unheld", issue)
		}
		m.lose(issue)
	}
	before := m.starts()
	m.issue = stopped
	m.receive(m.move("backlog"))
	if m.held(stopped) {
		t.Fatalf("the person's stop of %s left its pod held", stopped)
	}
	if by := m.stoppedBy(); by != stopped {
		t.Fatalf("the person's stop left %s stopped by %q", stopped, by)
	}
	m.issue = closed
	m.queue.lifecycleHandlers = admit.Handlers(m.w.records, m.w.dispatchProject, m.w.engine, m.w.admission)
	m.receive(m.move("done"))
	m.queue.lifecycleHandlers = nil
	if m.held(closed) {
		t.Fatalf("the person's close of %s left its pod held", closed)
	}
	runner := &outbox{pool: m.w.pool, records: m.w.records, supervisor: m.sup, trees: m.st, project: m.w.projectID,
		dispatchProject: m.w.dispatchProject, log: quietLogger(), now: m.clock.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: m.clock.Now}
	var due []record.OutboxRow
	if err := store.Transact(m.ctx, m.w.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		due, err = m.w.records.DueRows(ctx, tx, m.w.dispatchProject, closed, []record.OutboxKind{record.OutboxKindSupervise}, m.clock.Now().Add(time.Hour))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range due {
		if err := runner.execute(m.ctx, row); err != nil {
			t.Fatalf("deliver the close's supervise row %d: %v", row.ID, err)
		}
	}
	m.restartDaemon()
	m.recover(stopped, closed)
	if got := m.starts(); got != before {
		t.Fatalf("while one issue is stopped and the other closed the runtime started %d processes in total after the restart, want the original %d", got, before)
	}
	for _, issue := range m.issues {
		if m.held(issue) {
			t.Errorf("%s is held again after the restart", issue)
		}
	}
	if row, err := m.client.IssueRow(m.ctx, closed); err != nil || row.Status != "done" {
		t.Fatalf("the closed issue stands at %s after the restart, err %v, want it closed", row.Status, err)
	}

	resumed := len(m.rt.CallsOf("Resume"))
	m.issue = stopped
	m.receive(m.move("todo"))
	if by := m.stoppedBy(); by != "" {
		t.Fatalf("the person's Todo left %s stopped by %q", stopped, by)
	}
	m.move("in_progress")
	m.resume(stopped)
	m.issue = closed
	for range 2 {
		m.reconcile("while the other issue resumes")
	}
	m.resumedOnItsWork(t, "after the person's Todo", resumed, stopped)
	m.noResumes(t, "after the person's Todo of the other issue", resumed, closed)
	if got, want := m.starts(), before+3; got != want {
		t.Errorf("after the person's Todo the runtime made %d starts in total, want %d: the three agents of %s once each", got, want, stopped)
	}
	if row, err := m.client.IssueRow(m.ctx, closed); err != nil || row.Status != "done" {
		t.Errorf("the closed issue stands at %s after the other issue resumed, err %v, want it closed", row.Status, err)
	}
}

// A recovered issue's pods freeze between finished turns. Two freezes within a day and a third more than a
// day after the first tell nobody, and three within a day tell the controller once with the issue, pod,
// node, count and last error, though no failure in a row is counted and nothing stops. While the controller
// is vacant the notice waits, a restart and a replay of the same freeze add nothing, and the new holder alone
// receives it. After the agents were ready again the next interval tells the controller again. Failed
// planned updates of another issue are counted apart: the third tells the controller once and holds no agent.
func TestFreezesOfARecoveredIssueReachTheCurrentControllerOncePerInterval(t *testing.T) {
	t.Parallel()
	m := newMixedPodRig(t, 2, false)
	issue, updated := m.issues[0], m.issues[1]
	listener := newControllerRoleListener()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	outboxAt := m.clock.Now().Add(time.Hour)
	runner := func() *outbox {
		return &outbox{pool: m.st.Pool(), project: "legion", dispatchProject: "LEGION", records: record.NewStore(), log: quietLogger(),
			notices: notify.New(server.URL, ""), now: func() time.Time { return outboxAt }, owedDelivered: tellCoreNothing,
			corePoint: refuseCorePoint, coreNow: m.clock.Now}
	}
	out := runner()
	deliver := func(t *testing.T, want int, why string) []controllerRolePublish {
		t.Helper()
		outboxAt = latest(outboxAt, m.clock.Now()).Add(fault.BackoffMost + time.Second)
		if err := out.RunOnce(m.ctx); err != nil {
			t.Fatal(err)
		}
		got := listener.publishes()
		if len(got) != want {
			t.Fatalf("%s: delivered %d controller notices, want %d: %+v", why, len(got), want, got)
		}
		return got
	}
	turn := func() time.Time {
		m.t.Helper()
		made := m.clock.Now()
		m.clock.advance(time.Minute)
		architect := m.machine(m.agents[issue][0].token)
		generation := architect.Claim().Generation
		m.handle(architect, supervise.StreamTurnStart{Claim: architect.Claim().Token, Generation: generation})
		m.handle(architect, supervise.StreamTurnEnd{Claim: architect.Claim().Token, Generation: generation})
		architect.Wait()
		return made
	}
	freezeAfterTurn := func() runtime.PodFailure { return m.freezeMade(issue, turn()) }
	nothingStops := func(t *testing.T, why string, issues ...string) {
		t.Helper()
		for _, key := range issues {
			if m.held(key) {
				t.Errorf("%s: %s is held", why, key)
			}
			for _, agent := range m.agents[key] {
				if err := m.w.checkProcessStart(m.ctx, m.claimRow(agent.token)); err != nil {
					t.Errorf("%s: the start of %s is refused: %v", why, agent.token, err)
				}
			}
		}
	}
	step := func(name string, run func(t *testing.T)) {
		top := m.t
		if !t.Run(name, func(t *testing.T) {
			m.t = t
			defer func() { m.t = top }()
			run(t)
		}) {
			t.FailNow()
		}
	}
	var last runtime.PodFailure
	var first controllerRolePublish

	step("three freezes within a day tell the controller once", func(t *testing.T) {
		freezeAfterTurn()
		freezeAfterTurn()
		if got := controllerNoticesOf(t, m.st.Pool(), issue); got != 0 {
			t.Fatalf("after two freezes within a day the controller was told %d times, want 0", got)
		}
		m.clock.advance(podFreezesCountFor)
		freezeAfterTurn()
		freezeAfterTurn()
		if got := controllerNoticesOf(t, m.st.Pool(), issue); got != 0 {
			t.Fatalf("after two freezes within a day and two more than a day before the controller was told %d times, want 0", got)
		}
		last = freezeAfterTurn()
		if got := controllerNoticesOf(t, m.st.Pool(), issue); got != 1 {
			t.Fatalf("after three freezes within a day with finished turns between them the controller was told %d times, want 1", got)
		}
		nothingStops(t, "after the freezes of a recovered issue", issue)
		m.budgetsKept(t, "after the freezes of a recovered issue", issue)
	})

	step("a vacant controller keeps the notice across a restart and a replay", func(t *testing.T) {
		deliver(t, 0, "while the controller is vacant")
		if got := controllerNoticesOf(t, m.st.Pool(), issue); got != 1 {
			t.Fatalf("the controller is vacant and %d notices of %s are held, want one", got, issue)
		}
		m.restartDaemon()
		out = runner()
		m.reportAgain(last)
		if got := controllerNoticesOf(t, m.st.Pool(), issue); got != 1 {
			t.Fatalf("the same freeze reported again after the restart leaves %d controller notices of %s, want the one kept", got, issue)
		}
		listener.answer("ses-old-controller", notify.StateLive)
		registerProjectControllerAs(t, m.st.Pool().Config().ConnString(), "legion", "ses-new-controller")
		deliver(t, 0, "while the role is still held by the old session")
		listener.answer("ses-new-controller", notify.StateLive)
		first = deliver(t, 1, "to the new holder")[0]
		if first.Topic != controllerRoleTopic || first.DedupeKey == "" || first.Payload == nil {
			t.Fatalf("delivered %+v, want the kept notice sent to the controller role", first)
		}
		var payload struct{ Reason string }
		if err := json.Unmarshal([]byte(*first.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"3 pods of " + issue + " stopped answering within a day", last.Pod, last.PodUID, last.Node, last.Cause} {
			if !strings.Contains(payload.Reason, want) {
				t.Errorf("the delivered notice %q lacks %q", payload.Reason, want)
			}
		}
		nothingStops(t, "after the restart", issue)
	})

	step("the next interval after the agents were ready tells the controller again", func(t *testing.T) {
		resumed := len(m.rt.CallsOf("Resume"))
		m.freeze(issue)
		m.lose(issue)
		m.resume(issue)
		for _, agent := range m.agents[issue] {
			calls := m.resumesOf(agent.token, m.rt.CallsOf("Resume")[resumed:])
			if len(calls) != 1 || calls[0].Spec.ResumeSessionID != agent.saved.Session {
				t.Errorf("after the freeze that ended the pod %s resumed %+v, want once in its own session %s", agent.token, calls, agent.saved.Session)
			}
		}
		m.settle(issue)
		freezeAfterTurn()
		deliver(t, 1, "after two freezes once the agents were ready")
		freezeAfterTurn()
		again := deliver(t, 2, "after three freezes in the next interval")[1]
		if again.DedupeKey == first.DedupeKey || again.Topic != controllerRoleTopic {
			t.Errorf("the next interval delivered %+v, want a new notice to the controller", again)
		}
		nothingStops(t, "after the next interval", issue)
	})

	step("failed planned updates are counted apart and hold no agent", func(t *testing.T) {
		tester := m.agents[updated][1].token
		update := func() {
			m.clock.advance(time.Minute)
			f := runtime.PodFailure{Issue: updated, Claim: tester, Pod: "agents/" + strings.ToLower(updated), PodUID: "old-pod-of-update",
				Node: "worker-node-7", At: m.clock.Now(), Update: true, Cause: "the old pod did not go"}
			if err := store.Transact(m.ctx, m.st.Pool(), func(ctx context.Context, tx pgx.Tx) error { return m.w.recordPodFailure(ctx, tx, f) }); err != nil {
				t.Fatal(err)
			}
		}
		update()
		update()
		if got := controllerNoticesOf(t, m.st.Pool(), updated); got != 0 {
			t.Fatalf("after two failed updates the controller was told %d times, want 0", got)
		}
		update()
		if got := controllerNoticesOf(t, m.st.Pool(), updated); got != 1 {
			t.Fatalf("when the third failed update reaches the notice threshold the controller was told %d times, want 1", got)
		}
		if notice := m.latestNotice(t, updated); !strings.Contains(notice, "update of the pod of "+updated+" failed 3 times in a row") {
			t.Errorf("the update notice is %q, want the count of failed updates", notice)
		}
		nothingStops(t, "when the third failed update reaches the notice threshold", updated)
		update()
		if got := controllerNoticesOf(t, m.st.Pool(), updated); got != 1 {
			t.Errorf("a fourth failed update leaves %d notices, want the one", got)
		}
		nothingStops(t, "after a fourth failed update", updated)
		m.budgetsKept(t, "after the failed updates", updated)
	})
}
