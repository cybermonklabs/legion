package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const taskExecutionKind = record.OutboxKind("task_launch_execution")

func TestOutsideTaskLaunchExecutionUsesExactObservedEvidenceAndRetries(t *testing.T) {
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = configuredExecutionSpecs{}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	clock := &heldClock{}
	r.sup.deps.Clock = clock
	r.rt.Now = func() time.Time { return clock.Now().Add(-time.Millisecond) }
	life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.ReserveTaskTake(ctx, custodyTestIssue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	const source, task = "SOURCE-11", "build"
	basis, err := json.Marshal(dispatch.TaskTake{TeamIssue: custodyTestIssue,
		Capability: &dispatch.TaskCapability{Repository: "owner/repository", Role: "implementer"}})
	if err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team.TeamRun, source, task, 7, string(basis))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	first := claim.TaskLaunch{Issue: source, Task: task, Attempt: custodyTestAttempt, Launch: 1}
	models := []string{"observed/first", "observed/second"}
	wants := make(map[executionRequest]int)
	keys := []claim.TaskLaunch{first, {Issue: source, Task: task, Attempt: custodyTestAttempt, Launch: 2}}
	for n, key := range keys {
		worker, machine, conn := readyExecutionWorker(t, r, life.Epoch, fmt.Sprintf("observer-%d", n+1))
		c := machine.Claim()
		launch, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
			t.Fatal(err)
		}
		if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
			t.Fatal(err)
		}
		if err := machine.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: "Run the bound task.",
			TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
			t.Fatal(err)
		}
		assertExecutionCount(t, st, n*2)
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence(), "must-not-record-before-turn")
		assertExecutionCount(t, st, n*2)
		if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: launch.BindingID}); err != nil {
			t.Fatal(err)
		}
		executionAnswer(t, machine, worker, c.Generation+1, conn.Sequence(), "wrong-generation")
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence()+1, "wrong-connection")
		assertExecutionCount(t, st, n*2)
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence(), models[n])
		executionAnswer(t, machine, worker, c.Generation, conn.Sequence(), "observed/later-fallback")
		assertExecutionCount(t, st, n*2+1)
		if err := machine.DropTaskDelivery(ctx, key); err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Second)
		ended := r.rt.Now().UTC().Truncate(time.Microsecond)
		if n == 0 {
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			if err := machine.StopTaskProcess(ctx, c.Generation); err != nil {
				t.Fatal(err)
			}
			if machine.Claim().ProcessEndedAt().IsZero() {
				t.Fatal("the exact process has no confirmed end")
			}
		}
		exact, err := st.ReadTaskLaunch(ctx, key, team.TeamRun)
		if err != nil || exact.ProcessLocator == nil || exact.Session != c.Session || exact.ProcessGeneration != c.Generation {
			t.Fatalf("recovery did not find the exact registered launch: found locator %t, generation %d, err %v",
				exact.ProcessLocator != nil, exact.ProcessGeneration, err)
		}
		different := *exact.ProcessLocator
		different.Incarnation += "-stale"
		if err := st.RecordTaskScopeEnd(ctx, exact, runtime.Observation{Kind: runtime.Gone, At: ended, Locator: different}); !errors.Is(err, store.ErrTaskCustodyChanged) {
			t.Fatalf("recovery accepted a different process incarnation: %v", err)
		}
		assertExecutionCount(t, st, n*2+1)
		observation := runtime.Observation{Kind: runtime.Gone, At: ended, Locator: *exact.ProcessLocator}
		if err := st.RecordTaskScopeEnd(ctx, exact, observation); err != nil {
			t.Fatal(err)
		}
		observation.At = ended.Add(time.Second)
		if err := st.RecordTaskScopeEnd(ctx, exact, observation); err != nil {
			t.Fatal(err)
		}
		assertExecutionCount(t, st, n*2+2)
		if _, err := st.ReserveTaskLaunch(ctx, key, team.TeamRun, worker); !errors.Is(err, store.ErrTaskCustodyChanged) {
			t.Fatalf("reserve ended launch %d again: %v", key.Launch, err)
		}
		path := fmt.Sprintf("/api/v2/issues/%s/runs/%s/launches/%d/execution", key.Issue, key.Attempt, key.Launch)
		wants[executionRequest{Path: path, Binding: launch.BindingID, Team: team.TeamRun, Model: models[n]}] = 1
		wants[executionRequest{Path: path, Binding: launch.BindingID, Team: team.TeamRun,
			Scope: report.TaskScopeEnd{Kind: report.TaskScopeStopped, Session: c.Session, Generation: c.Generation, At: ended}}] = 1
	}

	worker, machine, _ := readyExecutionWorker(t, r, life.Epoch, "uncertain-exit-worker")
	c := machine.Claim()
	uncertainKey := claim.TaskLaunch{Issue: source, Task: "other", Attempt: "f9e44ae1-95f7-4307-ac07-a812051137bd", Launch: 1}
	uncertain, err := st.ReserveTaskLaunch(ctx, uncertainKey, team.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, uncertain, c.Session); err != nil {
		t.Fatal(err)
	}
	if err := st.BindTaskProcess(ctx, uncertain, c.Generation); err != nil {
		t.Fatal(err)
	}
	uncertain, err = st.ReadTaskLaunch(ctx, uncertainKey, team.TeamRun)
	if err != nil || uncertain.ProcessLocator == nil {
		t.Fatalf("read possibly missing process: locator %t, err %v", uncertain.ProcessLocator != nil, err)
	}
	if err := st.RecordObservedTaskExit(ctx, uncertain, runtime.Observation{Kind: runtime.NotRecordedProcess,
		At: clock.Now(), Locator: *uncertain.ProcessLocator}); err != nil {
		t.Fatal(err)
	}
	if !machine.Claim().ProcessEndedAt().IsZero() {
		t.Fatal("disappearance unexpectedly supplied the supervisor's confirmed end")
	}
	assertExecutionCount(t, st, 4)

	var mu sync.Mutex
	var calls []executionRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var proof report.LaunchExecution
		if req.Method != http.MethodPut || json.NewDecoder(req.Body).Decode(&proof) != nil {
			http.Error(w, "invalid launch execution request", http.StatusBadRequest)
			return
		}
		seen := executionRequest{Path: req.URL.Path, Binding: proof.BindingID, Team: proof.TeamRun}
		if proof.ExecutionModel != nil {
			seen.Model = *proof.ExecutionModel
		}
		if proof.ScopeEnd != nil {
			seen.Scope = *proof.ScopeEnd
			seen.Scope.At = seen.Scope.At.UTC()
		}
		mu.Lock()
		calls = append(calls, seen)
		mu.Unlock()
		writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: proof.ScopeEnd})
	}))
	t.Cleanup(server.Close)
	clockNow := time.Now().UTC().Add(time.Hour)
	newOutbox := func(transport http.RoundTripper) *outbox {
		return &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", project: "legion",
			log: quietLogger(), now: func() time.Time { return clockNow }, dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), transport)}
	}
	firstSender := newOutbox(&lostTakeResponse{RoundTripper: server.Client().Transport})
	drained, _ := firstSender.drain(ctx, custodyTestIssue, []record.OutboxKind{taskExecutionKind})
	if !drained {
		t.Fatal("the executing team's lane could not drain its due observations")
	}
	assertExecutionCount(t, st, 1)
	clockNow = clockNow.Add(time.Hour)
	restarted := newOutbox(server.Client().Transport)
	drained, _ = restarted.drain(ctx, custodyTestIssue, []record.OutboxKind{taskExecutionKind})
	if !drained {
		t.Fatal("the restarted sender could not drain the durable retry")
	}
	assertExecutionCount(t, st, 0)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 5 || !slices.Contains(calls[1:], calls[0]) {
		t.Fatalf("observed PUTs %+v, want four exact observations and an identical lost-reply retry", calls)
	}
	wants[calls[0]]++
	got := make(map[executionRequest]int)
	for _, call := range calls {
		got[call]++
	}
	if !reflect.DeepEqual(got, wants) {
		t.Fatalf("wire source/launch/team/observation = %+v, want %+v", got, wants)
	}
}

func TestThreeTasksOfOneRoleRunAtOneTime(t *testing.T) {
	t.Parallel()
	runThreeTasksOfOneRole(t, false)
}

func TestThreeTasksOfOneRolePrepareDistinctWorkingCopies(t *testing.T) {
	t.Parallel()
	runThreeTasksOfOneRole(t, true)
}

func runThreeTasksOfOneRole(t *testing.T, prepareWorkingCopies bool) {
	t.Helper()
	const issue, repo = custodyTestIssue, "acme/widgets"
	const head = "afc27ea4919b09d87d4eded8c9fd40ff2636f666"
	const model = "test-provider/model"
	const podUID = "pod-legion-209"
	const takeRevision, launchRevision = 5, 6
	const role = claim.RoleImplementer
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	if _, err := st.OpenTreeLifecycle(ctx, r.project, issue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt := &sameRoleTaskRuntime{Runtime: r.rt, podUID: podUID, placements: make(map[claim.Token]report.Placement)}
	rt.InPod = true
	rt.ScriptIssuePod(issue, podUID)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Runtime = rt
	r.sup.deps.Specs = specs{project: r.project, runtimeName: "kubernetes", prompts: composer, models: []string{model}}
	board := &sameRoleTaskDispatch{placements: make(map[string]report.Placement), bindings: make(map[string]report.Binding)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	plan := &dispatch.WorkflowPlan{ID: "selected-plan", Source: "owner", Generation: 1}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Status: "in_progress", Open: true, Labeled: true,
		Revision: launchRevision, Admission: dispatch.WorkflowAdmission{Eligible: true}, Plan: plan}
	tasks := []struct{ key, attempt, agent, session string }{
		{"a", custodyTestAttempt, "implementer", "session-a"},
		{"b", "29abebe8-06c5-4da2-8bba-034ba682eb19", "implementer-2", "session-b"},
		{"c", "4cbdb693-b574-4da0-8c69-5c00ffeb1343", "implementer-3", "session-c"},
	}
	var copies *sameRoleWorkingCopies
	if prepareWorkingCopies {
		copies = newSameRoleWorkingCopies(t, issue, ghrepo.MustParse(repo))
	}
	var team string
	for _, task := range tasks {
		take, err := st.ReserveTaskTake(ctx, issue, task.key, takeRevision)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, task.attempt); err != nil {
			t.Fatal(err)
		}
		team = take.TeamRun
		definition := dispatch.WorkflowTask{ID: task.key, BlockID: task.key, Role: string(role), Type: "implementation",
			Agent: task.agent, Workspace: new("worktree"), Model: model, Repository: repo}
		revision := head
		if copies != nil {
			revision, definition.Text = copies.publishTask(t, task.key)
		}
		plan.Tasks = append(plan.Tasks, definition)
		snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, Role: string(role),
			Attempt: task.attempt, TeamRun: team, ReadinessRevision: launchRevision, LaunchReady: true})
		snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: task.attempt, TaskKey: task.key, TeamRun: team,
			PlanID: plan.ID, Current: true, Definition: definition})
		board.placements[task.attempt] = report.Placement{Workspace: "worktree", PlaceKey: issue + "/" + task.key, Repository: repo, Revision: revision}
	}
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
		t.Fatalf("start the ready tasks of the selected plan: %v", err)
	}
	spawns := rt.CallsOf("Spawn")
	if len(spawns) != len(tasks) {
		t.Fatalf("one ready roster started %d processes before any worker registered, want %d same-role starts", len(spawns), len(tasks))
	}
	spawned := make(map[claim.Token]runtime.SpawnSpec)
	for _, start := range spawns {
		spawned[start.Spec.Claim] = start.Spec
	}
	workers := make([]claim.Token, len(tasks))
	machines := make([]*supervise.Machine, len(tasks))
	conns := make([]*fake.Conn, len(tasks))
	for i, task := range tasks {
		worker, err := claim.AgentToken(r.project, issue, claim.Agent(task.agent))
		if err != nil {
			t.Fatal(err)
		}
		workers[i] = worker
		spec, started := spawned[worker]
		placement := board.placements[task.attempt]
		if !started || spec.Role != role || spec.Issue != issue || spec.TaskScope || spec.TaskPodUID != "" ||
			spec.Repository.StringOrEmpty() != repo || spec.ReviewHead != placement.Revision || rt.placements[worker] != placement {
			t.Fatalf("task %s did not start %s in its requested worktree %q in the issue pod; starts %d, worker placement %+v",
				task.key, worker, placement.PlaceKey, len(spawned), rt.placements[worker])
		}
		binding := board.bindings[task.attempt]
		if binding.TeamRun != team || binding.AgentKey != task.agent || binding.BindingID == "" || binding.Session != "" ||
			binding.ReadinessRevision != launchRevision || binding.Revision != placement.Revision {
			t.Fatalf("task %s did not confirm a fresh launch: %+v", task.key, binding)
		}
		snapshot.Attempts[i].Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: task.agent, Placement: &placement,
			BindingID: binding.BindingID, ReportWriteRoute: report.DurableWriteRoute}}
		m, unpin, exists, err := r.sup.MachineOf(ctx, worker)
		if err != nil || !exists {
			t.Fatalf("find the worker of task %s: exists=%t, err=%v", task.key, exists, err)
		}
		t.Cleanup(unpin)
		machines[i], conns[i] = m, fake.NewConn()
		r.conns.Register(worker, conns[i])
		for _, event := range []supervise.Event{
			supervise.RequestRegister{Claim: worker, Generation: spec.Generation, Session: task.session,
				SessionFile: "/sessions/" + task.session + ".jsonl", PluginContract: r.sup.deps.PluginContract},
			supervise.RequestReady{Claim: worker, Generation: spec.Generation, Session: task.session},
		} {
			if err := m.Handle(ctx, event); err != nil {
				t.Fatalf("%s handle %T: %v", worker, event, err)
			}
		}
	}
	if err := w.applyTaskSnapshot(ctx, snapshot, nil, nil); err != nil {
		t.Fatalf("deliver the three confirmed launches: %v", err)
	}
	bindingIDs := make(map[string]string)
	for i, task := range tasks {
		m, worker := machines[i], workers[i]
		testwait.Returns(t, "the task delivery to settle", m.Wait)
		binding := board.bindings[task.attempt]
		prompts := conns[i].Prompts()
		if binding.Session != task.session || binding.BindingID != snapshot.Attempts[i].Launches[0].BindingID ||
			len(prompts) != 1 || prompts[0].DeliveryID != binding.BindingID {
			t.Fatalf("task %s session %q received %d prompts with confirmation %+v; want its exact task attempt and launch",
				task.key, task.session, len(prompts), binding)
		}
		if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: binding.BindingID}); err != nil {
			t.Fatalf("start work on task %s: %v", task.key, err)
		}
		if other, duplicate := bindingIDs[binding.BindingID]; duplicate {
			t.Fatalf("tasks %s and %s share binding %s", other, task.key, binding.BindingID)
		}
		bindingIDs[binding.BindingID] = task.key
	}

	if copies != nil {
		for i, task := range tasks {
			copies.prepare(t, task.key, conns[i].Prompts()[0].Message)
		}
		copies.check(t)
	}

	for i, task := range tasks {
		worker := workers[i]
		binding := board.bindings[task.attempt]
		key := claim.TaskLaunch{Issue: issue, Task: task.key, Attempt: task.attempt, Launch: 1}
		saved, err := st.ReadTaskLaunch(ctx, key, team)
		if err != nil {
			t.Fatalf("read the launch of task %s: %v", task.key, err)
		}
		c, found, err := st.ReadClaim(ctx, worker)
		if err != nil || !found {
			t.Fatalf("read the claim for task %s: found=%t, err=%v", task.key, found, err)
		}
		_, inTurn := c.OpenTurn()
		loc, live, err := rt.FindTaskProcess(ctx, worker, saved.ProcessGeneration)
		if err != nil || !live || loc.Sandbox == nil || loc.Sandbox.PodUID != podUID || loc.Claim != worker ||
			!reflect.DeepEqual(saved.ProcessLocator, &loc) || !reflect.DeepEqual(c.Locator, &loc) ||
			saved.Claim != worker || saved.BindingID != binding.BindingID || saved.Session != task.session || saved.EndedAt != nil ||
			c.Role != role || c.Session != task.session || c.Generation != saved.ProcessGeneration || !inTurn || c.State != supervise.StateWorking ||
			c.Pending == nil || c.Pending.ID != binding.BindingID || c.Pending.TaskLaunch == nil || *c.Pending.TaskLaunch != key || c.Pending.ConfirmedAt.IsZero() {
			t.Fatalf("task %s is not working on its confirmed launch in session %q: launch %+v, claim state %s, process %+v, live=%t, err=%v",
				task.key, task.session, saved, c.State, loc, live, err)
		}
	}
	if starts, resumes, stops := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume")), len(rt.CallsOf("Stop")); starts != len(tasks) || resumes != 0 || stops != 0 {
		t.Fatalf("the three overlapping tasks used %d starts, %d resumes and %d stops", starts, resumes, stops)
	}
}

type sameRoleWorkingCopies struct {
	issue, base string
	workspace   workspace.Workspace
	repo        *githubtest.GitRepo
	git, legion fixturegit.Runner
	binary      string
	tasks       map[string]sameRoleWorkingCopy
}

type sameRoleWorkingCopy struct {
	branch, revision, dir string
}

func newSameRoleWorkingCopies(t *testing.T, issue string, repo ghrepo.Repository) *sameRoleWorkingCopies {
	t.Helper()
	binary := buildLegion(t)
	origin := githubtest.GitRepository(t, repo.Owner(), repo.Name(), "main")
	base := origin.Head(t, "main")
	state, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	located, err := workspace.Location(state, repo, issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Dir(located.Clone), filepath.Dir(located.Dir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	git := fixturegit.Isolated(t, t.TempDir())
	git.Run(state, "jj", "git", "clone", "--colocate", origin.Dir(), located.Clone)
	git.Run(located.Clone, "jj", "workspace", "add", located.Dir, "--name", filepath.Base(located.Dir), "--revision", base)

	bin := t.TempDir()
	wrapper := "#!/bin/sh\nGIT_ALLOW_PROTOCOL=file exec \"$ROW1198_FIXTURE_GIT\" \"$@\"\n"
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	legion := git.With("LEGION_WORKSPACE="+located.Dir, "ROW1198_FIXTURE_GIT="+fixturegit.CompiledGit(t),
		"PATH="+bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return &sameRoleWorkingCopies{issue: issue, base: base, workspace: located, repo: origin, git: git, legion: legion,
		binary: binary, tasks: make(map[string]sameRoleWorkingCopy)}
}

func (w *sameRoleWorkingCopies) publishTask(t *testing.T, task string) (revision, text string) {
	t.Helper()
	branch := claim.TaskBranch(w.issue, task)
	revision = w.repo.Commit(t, branch, map[string]string{"task.txt": task + "\n"}, "Work for task "+task)
	w.tasks[task] = sameRoleWorkingCopy{branch: branch, revision: revision}
	return revision, fmt.Sprintf("Run `legion working-copy --branch %s --from %s` and use the directory it prints.", branch, revision)
}

func (w *sameRoleWorkingCopies) prepare(t *testing.T, task, prompt string) {
	t.Helper()
	copy := w.tasks[task]
	want := w.workspace.Dir + "." + task
	if _, err := os.Stat(want); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat task %s's workspace %s before working-copy: %v, want no directory", task, want, err)
	}
	_, command, present := strings.Cut(prompt, "`legion ")
	command, _, closed := strings.Cut(command, "`")
	args := strings.Fields(command)
	if !present || !closed || !slices.Equal(args, []string{"working-copy", "--branch", copy.branch, "--from", copy.revision}) {
		t.Fatalf("task %s did not receive its working-copy command: %q", task, prompt)
	}
	copy.dir = strings.TrimSpace(w.legion.Out(w.workspace.Dir, append([]string{w.binary}, args...)...))
	if !filepath.IsAbs(copy.dir) || copy.dir != want {
		t.Fatalf("task %s's working-copy command returned %q, want %q", task, copy.dir, want)
	}
	w.tasks[task] = copy
}

func (w *sameRoleWorkingCopies) check(t *testing.T) {
	t.Helper()
	gitDirs := make(map[string]string)
	for task, copy := range w.tasks {
		if top := w.git.Run(copy.dir, "git", "rev-parse", "--show-toplevel"); top != copy.dir {
			t.Fatalf("task %s opened Git tree %q, want %q", task, top, copy.dir)
		}
		dir := w.git.Run(copy.dir, "git", "rev-parse", "--absolute-git-dir")
		if other, used := gitDirs[dir]; used {
			t.Fatalf("tasks %s and %s share Git worktree %s", other, task, dir)
		}
		gitDirs[dir] = task
		if common, want := w.git.Run(copy.dir, "git", "rev-parse", "--path-format=absolute", "--git-common-dir"), filepath.Join(w.workspace.Clone, ".git"); common != want {
			t.Fatalf("task %s uses Git common directory %q, want the issue pod's %q", task, common, want)
		}
		branchAtParent := fmt.Sprintf("@- & bookmarks(exact:%q)", copy.branch)
		if head := w.git.Run(copy.dir, "jj", "log", "--ignore-working-copy", "--no-graph", "-r", branchAtParent, "-T", "commit_id"); head != copy.revision {
			t.Fatalf("task %s should be based on branch %s at %s, found %q in %s", task, copy.branch, copy.revision, head, copy.dir)
		}
		if base := w.git.Run(copy.dir, "git", "rev-parse", copy.revision+"^"); base != w.base {
			t.Fatalf("task %s's commit is based on %s, want the original main commit %s", task, base, w.base)
		}
		if content, err := os.ReadFile(filepath.Join(copy.dir, "task.txt")); err != nil || string(content) != task+"\n" {
			t.Fatalf("task %s's checkout holds task.txt as %q, %v", task, content, err)
		}
	}
	if _, err := os.Stat(filepath.Join(w.workspace.Dir, "task.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("task work changed the issue's shared directory %s: task.txt stat error %v", w.workspace.Dir, err)
	}
}

type sameRoleTaskDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	placements map[string]report.Placement
	bindings   map[string]report.Binding
}

func (d *sameRoleTaskDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	place, known := d.placements[attempt]
	if issue != custodyTestIssue || !known || number != 1 || binding.Repository != place.Repository {
		return report.Confirmation{}, fmt.Errorf("unexpected launch confirmation for %s attempt %s launch %d: %+v", issue, attempt, number, binding)
	}
	d.bindings[attempt] = binding
	return report.Confirmation{Placement: &place, ReportWriteRoute: report.DurableWriteRoute}, nil
}

type sameRoleTaskRuntime struct {
	*fake.Runtime
	podUID     string
	placements map[claim.Token]report.Placement
}

func (r *sameRoleTaskRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	task, found := taskLaunchFrom(ctx)
	if !found {
		return runtime.Locator{}, fmt.Errorf("spawn of %s has no native task launch", spec.Claim)
	}
	r.placements[spec.Claim] = task.Placement
	r.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim,
		Incarnation: runtime.SandboxIncarnation(r.podUID, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "sandbox-legion-209", PodUID: r.podUID,
			Container: runtime.IssuePodContainer, Generation: spec.Generation}}})
	return r.Runtime.Spawn(ctx, spec)
}

type executionRequest struct {
	Path, Binding, Team, Model string
	Scope                      report.TaskScopeEnd
}

type configuredExecutionSpecs struct{}

func (configuredExecutionSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Model: "configured/not-observed"}, nil
}

func readyExecutionWorker(t *testing.T, r *issueRig, epoch uint64, name string) (claim.Token, *supervise.Machine, *fake.Conn) {
	t.Helper()
	ctx := t.Context()
	worker, err := claim.AgentToken(r.project, custodyTestIssue, claim.Agent(name))
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, TreeEpoch: epoch, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	if err := m.Handle(ctx, supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	generation, session := m.Claim().Generation, "ses-"+name
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: generation, Session: session,
			SessionFile: "/sessions/" + name + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: worker, Generation: generation, Session: session},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("authenticate worker %s: %v", name, err)
		}
	}
	return worker, m, conn
}

func executionAnswer(t *testing.T, m *supervise.Machine, worker claim.Token, generation, sequence uint64, model string) {
	t.Helper()
	if err := m.Handle(t.Context(), supervise.StreamAnswered{Claim: worker, Model: model, Generation: generation, ConnSequence: sequence}); err != nil {
		t.Fatal(err)
	}
}

func assertExecutionCount(t *testing.T, st *store.Store, want int) {
	t.Helper()
	var count, local int
	err := st.Pool().QueryRow(t.Context(), `select count(*), count(*) filter (where issue = $2) from outbox where kind = $1`, taskExecutionKind, custodyTestIssue).Scan(&count, &local)
	if err != nil || count != want || local != want {
		t.Fatalf("durable observations = %d, %d routed to executing team, err %v; want %d", count, local, err, want)
	}
}

func TestNativeSessionReuseChecksPlacementAndOutsideCustodyIndependently(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	const team = "current-team"
	worker := claim.Token("legion-legion-legion-72-implementer")
	locator := runtime.Locator{Claim: worker, Incarnation: "same-process"}
	claimState := supervise.Claim{Issue: issue, Token: worker, Session: "same-session", Generation: 3, Locator: &locator}
	identity := claim.TaskLaunch{Issue: issue, Task: "build", Attempt: "exact-attempt", Launch: 1}
	held := store.SavedTaskLaunch{TaskLaunch: identity, Claim: worker, Session: claimState.Session,
		TeamRun: team, ProcessGeneration: claimState.Generation, ProcessLocator: &locator}
	place := &report.Placement{Workspace: "worktree", PlaceKey: issue + "/build", Repository: "example-org/source"}
	attempt := dispatch.WorkflowAttempt{ID: identity.Attempt, TaskKey: identity.Task,
		Launches: []dispatch.WorkflowLaunch{{Number: identity.Launch, Session: claimState.Session, Placement: place}}}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Attempts: []dispatch.WorkflowAttempt{attempt}}
	if !outsideTaskSessionOwnsLaunch(claimState, held, team) || !taskSessionPlacementMatches(snapshot, claimState, []store.SavedTaskLaunch{held}, held, attempt, place.Repository) {
		t.Fatal("the matching bound process cannot be reused")
	}
	if outsideTaskSessionOwnsLaunch(claimState, held, "different-team") {
		t.Fatal("the same physical workspace let a different team reuse the launch")
	}
	newAttempt := dispatch.WorkflowAttempt{ID: "another-attempt", TaskKey: "check", Launches: []dispatch.WorkflowLaunch{{
		Number: 1, Placement: &report.Placement{Workspace: "worktree", PlaceKey: issue + "/check", Repository: place.Repository},
	}}}
	snapshot.Attempts = append(snapshot.Attempts, newAttempt)
	wanted := held
	wanted.Attempt = newAttempt.ID
	wanted.Task = newAttempt.TaskKey
	if !outsideTaskSessionOwnsLaunch(claimState, wanted, team) {
		t.Fatal("the placement test did not hold the owner and process fixed")
	}
	if taskSessionPlacementMatches(snapshot, claimState, []store.SavedTaskLaunch{held}, wanted, newAttempt, place.Repository) {
		t.Fatal("the same holder reused a process in a different physical workspace")
	}
	newAttempt.Launches[0].Placement = &report.Placement{
		Workspace: place.Workspace, PlaceKey: place.PlaceKey, Repository: "example-org/other",
	}
	snapshot.Attempts[1] = newAttempt
	if !outsideTaskSessionOwnsLaunch(claimState, wanted, team) {
		t.Fatal("the repository control must keep the owner and process fixed")
	}
	if taskSessionPlacementMatches(snapshot, claimState, []store.SavedTaskLaunch{held}, wanted, newAttempt, "example-org/other") {
		t.Fatal("the same holder and placement key reused a process in a different repository")
	}
}

func TestArchitectSessionReuseRequiresItsRecordedRepository(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-72"
	repository, err := ghrepo.Parse("test repository", "example-org/source")
	if err != nil {
		t.Fatal(err)
	}
	state := supervise.Claim{Issue: issue, Role: claim.RoleArchitect, WorkingRepository: &repository}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue}
	var launch store.SavedTaskLaunch
	var attempt dispatch.WorkflowAttempt
	if !taskSessionPlacementMatches(snapshot, state, nil, launch, attempt, "EXAMPLE-ORG/SOURCE") {
		t.Fatal("the architect could not reuse the issue workspace for its recorded repository")
	}
	if taskSessionPlacementMatches(snapshot, state, nil, launch, attempt, "example-org/other") {
		t.Fatal("the architect reused its workspace for a different repository")
	}
	state.WorkingRepository = nil
	if taskSessionPlacementMatches(snapshot, state, nil, launch, attempt, "example-org/source") {
		t.Fatal("an architect with no recorded repository reused its session for a repository-bound task")
	}
}
