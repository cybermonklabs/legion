package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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
)

func TestBothWorkerProtocolsResumeAtEachReleasedIssuesPushedRevision(t *testing.T) {
	t.Parallel()
	const project, repo, repositoryID = "LEGION", "acme/widgets", 102
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{env: createsStaged})
	first := createScratchDispatchIssue(t, board.base, "legion")
	var second scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Second issue", "labels": []string{"legion"}}, &second, asPerson)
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
	rt := r.rt
	rt.Now = clock.Now
	oldPrompts, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commandPrompts, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	boot := func() *supervisor {
		t.Helper()
		sup := r.w.outbox.supervisor
		registry, runs := taskway.NewRegistry(), newTaskwayRuns()
		pods := &launcherPods{Runtime: rt, registry: registry, image: []string{shimwire.AgentProgramClaudeCode}}
		runs.serve(taskway.NewAgents(), registry, sup.post, st, clock.Now, quietLogger())
		moves := func(role claim.Role) bool { return role == claim.RoleImplementer }
		backendFor := func(role claim.Role) runtime.Backend {
			if moves(role) {
				return runtime.BackendClaude
			}
			return runtime.BackendOmp
		}
		programOf := agentPrograms(moves, backendFor)
		r.w.agentRuns, r.w.agentProgramOf = runs, programOf
		r.w.now, r.w.limits = clock.Now, supervise.Limits{LaunchFailures: 3}
		sup.deps.Runtime, sup.deps.Clock = pods, clock
		sup.deps.TaskClaim, sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
		sup.deps.Store = launchGatedStore{Store: st, release: &projectRelease{}, podTries: r.w.podTriesStopped}
		sup.deps.CheckProcessStart = r.w.checkProcessStart
		sup.deps.AgentRun, sup.deps.TaskByCommand = runs.ordered, taskByCommand(programOf, pods, runs)
		sup.deps.Specs = taskLeftSpecs{repository: ghrepo.MustParse(repo), Specs: specs{
			stateDir: t.TempDir(), project: r.w.projectID, prompts: oldPrompts, commandPrompts: commandPrompts,
			appOwners: noAppOwners, log: quietLogger(), agentRole: moves, agentRun: runs.ordered, runtime: pods,
			backendFor: backendFor,
		}}
		return sup
	}
	sup := boot()
	ctxGit := fixturegit.Isolated(t, t.TempDir())
	root := t.TempDir()
	remote, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	ctxGit.Run(root, fixturegit.InitBare(remote, "main")...)
	ctxGit.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	ctxGit.Run(seed, "git", "commit", "--allow-empty", "-m", "base")
	base := ctxGit.Run(seed, "git", "rev-parse", "HEAD")
	readLaunch := func(key string, slot dispatch.WorkflowTaskSlot) store.SavedTaskLaunch {
		t.Helper()
		launch, found, err := st.LatestTaskLaunch(ctx, key, slot.Key, slot.Attempt)
		if err != nil || !found || launch.ProcessLocator == nil {
			t.Fatalf("%s task %s launch found %t, error %v, want a recorded process", key, slot.Key, found, err)
		}
		return launch
	}
	apply := func(m *supervise.Machine, e supervise.Event) {
		t.Helper()
		if err := m.Handle(ctx, e); err != nil {
			t.Fatalf("apply %T: %v", e, err)
		}
	}
	type worker struct {
		launch store.SavedTaskLaunch
		claim  supervise.Claim
	}
	byIssue := map[string]map[string]worker{}
	heads := map[string]string{}
	failures := &podFailures{}
	failures.workflow.Store(r.w)
	for i, key := range []string{first, second.Key} {
		dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]string{"repo": repo, "status": "in_progress"}, nil, asPerson)
		branch := claim.IssueBranch(key)
		ctxGit.Run(seed, "git", "commit", "--allow-empty", "-m", "published work of "+key)
		ctxGit.Run(seed, "git", "push", "--quiet", remote, "HEAD:refs/heads/"+branch, "HEAD:refs/heads/"+branch+"-work")
		head := ctxGit.Run(root, "git", "--git-dir="+remote, "rev-parse", "refs/heads/"+branch)
		heads[key] = head
		number := 41 + 2*i
		for j, ref := range []string{branch, branch + "-work"} {
			if _, err := db.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, base_sha, state, issue_key, attribution_source,
				 attribution_complete, event_at, checked_at, verified_head_repository, verified_repository_head_sha,
				 verified_repository_event_at, pull_repository_id, pull_request_id,
				 verified_repository_pull_repository_id, verified_repository_pull_request_id)
				values ($1, $2, $3, $4, 'main', $5, 'open', $6, 'title_body', true, $7, $7, $1, $3, $7, $8, $9, $8, $9)`,
				repo, number+j, head, ref, base, key, clock.Now(), repositoryID, number+j+1000); err != nil {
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
		if _, err := st.OpenTreeLifecycle(ctx, r.w.projectID, key, treelifecycle.AuthorityWorkflow); err != nil {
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
		r.issue = key
		r.reconcile("to take both tasks")
		r.reconcile("to start the workers")
		snapshot, _ := r.read()
		if len(snapshot.Tasks) != 2 {
			t.Fatalf("Dispatch lists %d tasks for %s, want both workers' tasks", len(snapshot.Tasks), key)
		}
		byIssue[key] = map[string]worker{}
		for _, slot := range snapshot.Tasks {
			launch := readLaunch(key, slot)
			m, unpin, found, err := sup.MachineOf(ctx, launch.Claim)
			if err != nil || !found {
				t.Fatalf("load worker %s: found %t, error %v", launch.Claim, found, err)
			}
			t.Cleanup(unpin)
			c := m.Claim()
			session := "session-" + key + "-" + slot.ID
			sup.deps.Conns.(*fake.Conns).Register(c.Token, fake.NewConn())
			apply(m, supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: session,
				SessionFile: "/sessions/" + session + ".jsonl", PluginContract: sup.deps.PluginContract})
			apply(m, supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: session})
			byIssue[key][slot.Key] = worker{launch: launch, claim: m.Claim()}
		}
		r.reconcile("to give each worker its original task")
		for n := range 3 {
			clock.advance(time.Minute)
			f := runtime.PodFailure{Issue: key, PodUID: fmt.Sprintf("%s-pod-%d", key, n), Node: "worker-node",
				At: clock.Now(), Created: clock.Now().Add(-time.Second), Frozen: true, Cause: "launcher stopped answering"}
			if err := failures.failed(ctx, f); err != nil {
				t.Fatal(err)
			}
		}
		for _, saved := range byIssue[key] {
			m, unpin, found, err := sup.MachineOf(ctx, saved.claim.Token)
			if err != nil || !found {
				t.Fatalf("load frozen worker %s: found %t, error %v", saved.claim.Token, found, err)
			}
			t.Cleanup(unpin)
			rt.ScriptProbeOf(saved.claim.Token, fake.ProbeResult{Kind: runtime.Gone})
			apply(m, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *saved.launch.ProcessLocator,
				Kind: runtime.Gone, At: clock.Now(), Cause: runtime.DeathCause{Kind: runtime.DeathPodFroze}}})
		}
	}
	if got := len(rt.CallsOf("Spawn")); got != 4 {
		t.Fatalf("started %d initial processes, want two workers on each of two issues", got)
	}
	r.restart()
	boot()
	for _, key := range []string{first, second.Key} {
		for _, saved := range byIssue[key] {
			if err := r.w.checkProcessStart(ctx, saved.claim); !errors.Is(err, errPodTriesStopped) {
				t.Fatalf("the start gate lost the pod hold of %s across restart: %v", saved.claim.Token, err)
			}
		}
		r.issue = key
		r.reconcile("while the pod is held across restart")
	}
	if got := len(rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("started %d recovery processes while the issues were held, want none", got)
	}
	grant, post := controllerPodRetry(t, r)
	for _, request := range []api.IssueRetryRequest{{Issue: first, GrantID: grant}, {All: true, GrantID: grant}} {
		var retried api.IssueRetryResponse
		post("/legion/v1/issues/retry", request, "", &retried)
		key := first
		if request.All {
			key = second.Key
		}
		if !slices.Equal(retried.Issues, []string{key}) {
			t.Fatalf("controller released %v, want %s", retried.Issues, key)
		}
		before := len(rt.CallsOf("Resume"))
		for _, issue := range []string{first, second.Key} {
			r.issue = issue
			for range 3 {
				r.reconcile("after the controller released " + key)
			}
		}
		resumed := rt.CallsOf("Resume")[before:]
		if len(resumed) != 2 || len(rt.CallsOf("Spawn")) != 4 {
			t.Fatalf("after retrying %s, got %d resumes and %d total fresh starts, want two resumes and no new fresh starts", key, len(resumed), len(rt.CallsOf("Spawn")))
		}
		r.issue = key
		view, _ := r.read()
		if len(view.Tasks) != 2 {
			t.Fatalf("after retrying %s, Dispatch lists %d tasks, want both workers' tasks", key, len(view.Tasks))
		}
		for _, slot := range view.Tasks {
			worker := byIssue[key][slot.Key]
			launch := readLaunch(key, slot)
			c, found, err := st.ReadClaim(ctx, launch.Claim)
			if err != nil || !found || c.Budgets != worker.claim.Budgets || launch.Attempt != worker.launch.Attempt ||
				launch.Claim != worker.claim.Token || launch.ProcessGeneration <= worker.claim.Generation ||
				launch.ProcessLocator.Incarnation == worker.launch.ProcessLocator.Incarnation {
				t.Fatalf("%s task %s lost its original task or budget: current attempt %s, claim %s, generation %d, budget %+v, error %v",
					key, slot.Key, launch.Attempt, launch.Claim, launch.ProcessGeneration, c.Budgets, err)
			}
			program := ""
			if slot.ID == "work" {
				program = shimwire.AgentProgramClaudeCode
			}
			i := slices.IndexFunc(resumed, func(call fake.Call) bool { return call.Spec.Claim == launch.Claim })
			if i < 0 {
				t.Fatalf("%s task %s made no resume call for %s", key, slot.Key, launch.Claim)
			}
			spec := resumed[i].Spec
			if spec.ResumeSessionID != worker.claim.Session || spec.ResumeSessionFile != worker.claim.SessionFile ||
				spec.AgentProgram != program || spec.ReviewHead != heads[key] {
				t.Fatalf("%s task %s did not resume its original session and protocol %q at pushed revision %s: got session %q, file %q, protocol %q, revision %s",
					key, slot.Key, program, heads[key], spec.ResumeSessionID, spec.ResumeSessionFile, spec.AgentProgram, spec.ReviewHead)
			}
		}
	}
}

func controllerPodRetry(t *testing.T, r *backlogReopenRig) (string, func(string, any, string, any)) {
	t.Helper()
	const operator = "pod-recovery-operator"
	st := r.w.bootStore
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: r.w.outbox.supervisor,
		Pool: st.Pool(), Record: r.w.records, Project: r.w.projectID, DispatchProject: r.w.dispatchProject,
		Controller: st, Grants: credential.New(nil), OperatorToken: operator, Log: quietLogger()}).Handler
	post := func(route string, body any, bearer string, answer any) {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(r.ctx, http.MethodPost, route, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(dispatch.DaemonContractHeader, strconv.Itoa(api.DaemonAPIVersion()))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != http.StatusOK {
			t.Fatalf("%s returned status %d", route, resp.Code)
		}
		if err := json.Unmarshal(resp.Body.Bytes(), answer); err != nil {
			t.Fatalf("decode the answer of %s: %v", route, err)
		}
	}
	var capability api.ControllerSecretResponse
	post("/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, operator, &capability)
	var grant api.GrantResponse
	post("/legion/v1/grants", api.GrantRequest{Secret: capability.Secret}, "", &grant)
	return grant.GrantID, post
}

func TestTheControllersRetryResumesEachWorkerLostWithItsPodOnItsTaskWithNothingCharged(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRigOn(t, false, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)},
		dispatch.WorkflowTask{ID: "cross-check", Role: "tester", Type: "testing", Agent: "other-tester", Needs: []string{}, Merges: new(false)})
	r.patch(map[string]string{"repo": "acme/widgets"})
	st, rt := r.w.bootStore, r.rt
	clock := &heldClock{}
	rt.Now = clock.Now
	sup := r.w.outbox.supervisor
	sup.deps.Runtime, sup.deps.Clock = rt, clock
	sup.deps.TaskClaim, sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	sup.deps.Store = launchGatedStore{Store: st, release: &projectRelease{}, podTries: r.w.podTriesStopped}
	sup.deps.CheckProcessStart = r.w.checkProcessStart
	r.w.limits = supervise.Limits{LaunchFailures: 3}
	r.w.now = clock.Now
	claimRow := func(token claim.Token) supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(r.ctx, token)
		if err != nil || !found {
			t.Fatalf("read %s: found %t, err %v", token, found, err)
		}
		return c
	}
	handle := func(m *supervise.Machine, event supervise.Event) {
		t.Helper()
		if err := m.Handle(r.ctx, event); err != nil {
			t.Fatalf("apply %T: %v", event, err)
		}
	}
	r.reconcile("to take both tasks")
	r.reconcile("to start both workers")
	before, _ := r.read()
	if len(before.Tasks) != 2 || len(rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("Dispatch lists %d tasks and the runtime made %d starts, want two of each", len(before.Tasks), len(rt.CallsOf("Spawn")))
	}
	type worker struct {
		launch  store.SavedTaskLaunch
		machine *supervise.Machine
	}
	workers := map[string]worker{}
	for _, slot := range before.Tasks {
		l, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
		if err != nil || !found || l.ProcessLocator == nil {
			t.Fatalf("task %s has launch %+v, found %t, err %v, want a recorded process", slot.Key, l, found, err)
		}
		m, unpin, found, err := sup.MachineOf(r.ctx, l.Claim)
		if err != nil || !found {
			t.Fatalf("load the worker of %s: found %t, err %v", slot.Key, found, err)
		}
		t.Cleanup(unpin)
		session := "session-" + slot.ID
		sup.deps.Conns.(*fake.Conns).Register(l.Claim, fake.NewConn())
		handle(m, supervise.RequestRegister{Claim: l.Claim, Generation: m.Claim().Generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: sup.deps.PluginContract})
		handle(m, supervise.RequestReady{Claim: l.Claim, Generation: m.Claim().Generation, Session: session})
		workers[slot.Key] = worker{launch: l, machine: m}
	}
	r.reconcile("to give each worker its task")
	if _, err := st.OpenTreeLifecycle(r.ctx, r.w.projectID, r.issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	saved := map[claim.Token]supervise.Claim{}
	for _, w := range workers {
		w.machine.Wait()
		saved[w.launch.Claim] = claimRow(w.launch.Claim)
		if task := saved[w.launch.Claim].Pending; task == nil || task.TaskLaunch == nil || *task.TaskLaunch != w.launch.TaskLaunch {
			t.Fatalf("worker %s holds task %+v when its pod freezes, want its open Dispatch launch %+v", w.launch.Claim, task, w.launch.TaskLaunch)
		}
	}
	for n := range 3 {
		clock.advance(time.Minute)
		pods := &podFailures{}
		pods.workflow.Store(r.w)
		if err := pods.failed(r.ctx, runtime.PodFailure{Issue: r.issue, PodUID: fmt.Sprintf("frozen-pod-%d", n), Node: "node-7",
			At: clock.Now(), Created: clock.Now().Add(-time.Second), Frozen: true, Cause: "launcher readiness probe failed"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, w := range workers {
		rt.ScriptProbeOf(w.launch.Claim, fake.ProbeResult{Kind: runtime.Gone})
		handle(w.machine, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *w.launch.ProcessLocator,
			Kind: runtime.Gone, At: clock.Now(), Cause: runtime.DeathCause{Kind: runtime.DeathPodFroze}}})
		if got, want := claimRow(w.launch.Claim).Budgets, saved[w.launch.Claim].Budgets; got != want {
			t.Errorf("the pod failure that held the issue for the controller charged the worker of %s lost with its pod: budget %+v, want %+v as before its pod froze", w.launch.Claim, got, want)
		}
	}
	for range 2 {
		r.reconcile("while the pod is held")
	}
	if got := len(rt.CallsOf("Resume")); got != 0 {
		t.Fatalf("the runtime resumed %d workers while their pod was held, want none", got)
	}

	grant, post := controllerPodRetry(t, r)
	var retried api.IssueRetryResponse
	post("/legion/v1/issues/retry", api.IssueRetryRequest{Issue: r.issue, GrantID: grant}, "", &retried)
	if !slices.Equal(retried.Issues, []string{r.issue}) {
		t.Fatalf("the controller's retry released %v, want %s", retried.Issues, r.issue)
	}
	for key, w := range workers {
		if got, want := claimRow(w.launch.Claim).Budgets, saved[w.launch.Claim].Budgets; got != want {
			t.Errorf("when the controller let the tries go on, the worker of %s lost with its pod had budget %+v, want %+v as before its pod froze", key, got, want)
		}
	}
	for range 3 {
		r.reconcile("after the controller's retry")
	}
	resumed := rt.CallsOf("Resume")
	after, _ := r.read()
	for _, slot := range after.Tasks {
		w := workers[slot.Key]
		s := saved[w.launch.Claim]
		l, found, err := st.LatestTaskLaunch(r.ctx, r.issue, slot.Key, slot.Attempt)
		if err != nil || !found || l.Claim != w.launch.Claim || l.Attempt != w.launch.Attempt || !slices.ContainsFunc(resumed, func(call fake.Call) bool {
			return call.Spec.Claim == w.launch.Claim && call.Spec.ResumeSessionID == s.Session && call.Spec.ResumeSessionFile == s.SessionFile
		}) {
			t.Errorf("after the controller's retry the worker of %s lost with its pod did not resume its conversation %s on its original attempt %s: launch of %s on %s, found %t, err %v",
				slot.Key, s.Session, w.launch.Attempt, l.Claim, l.Attempt, found, err)
		}
	}
	if len(resumed) != 2 || len(rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("after the controller's retry the runtime made %d resumes and %d fresh starts in total, want each lost worker resumed once", len(resumed), len(rt.CallsOf("Spawn")))
	}
}
