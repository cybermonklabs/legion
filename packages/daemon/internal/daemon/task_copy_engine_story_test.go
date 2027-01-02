package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// TestOneTaskKeepsItsCopyAcrossAMovedBaseThroughDispatchAndThePodRuntime follows one worktree task through
// the daemon's task engine, a scratch Dispatch and a pod runtime that opens task copies itself. The first
// attempt gets a new copy at the base Dispatch named. The worker commits without pushing and leaves files
// changed, the base moves, and the same task's next attempt is placed by Dispatch at the moved base. That
// start succeeds in the same copy, which keeps its branch, commit and files. A sibling task whose copy path
// is blocked ends with a checkout mismatch, starts no process, and leaves the first worker running.
func TestOneTaskKeepsItsCopyAcrossAMovedBaseThroughDispatchAndThePodRuntime(t *testing.T) {
	t.Parallel()
	const project, repo = "LEGION", "acme/widgets"
	ctx := t.Context()
	hub := &copyStoryGitHub{}
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: githubtest.Server(t, githubtest.Spec{Handle: hub.serve(t)})})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": project, "name": "Task copy story"}, nil, asPerson)
	var issue scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "Keep the task copy", "labels": []string{"legion"}}, &issue, asPerson)
	layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(issue.Key), strings.ToLower(issue.Key))
	base := layout.Head("main")
	hub.move(base)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "in_progress"}, nil, asPerson)
	dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"repo": repo}, nil, asPerson)

	cfg := config.Config{Project: project, DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	settled, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	calls := &copyStoryDispatch{next: settled}
	client := daemonDispatchClient(cfg, calls, "")
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Keep the task copy', 'testing', 1, 'in_progress', 'A', 1)`, issue.Key); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatal(err)
	}
	worktree := "worktree"
	tasks := []dispatch.WorkflowTask{
		{ID: "build", Role: "implementer", Agent: "implementer", Needs: []string{}, Merges: new(false), Workspace: &worktree, Repository: repo},
		{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false), Workspace: &worktree, Repository: repo},
	}
	if plan, err := client.PutTaskPlan(ctx, issue.Key, workflow.PlanID(issue.Key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil || len(plan.Tasks) != len(tasks) {
		t.Fatalf("select the two worktree tasks: %+v, %v", plan, err)
	}

	process := newIssueRig(t)
	rt := process.rt
	rt.InPod = true
	run := copyStoryRunner{
		Runner: workspace.NewRunnerIn(procgroup.NoReaper, fixturegit.Isolated(t, filepath.Join(layout.Root, "home")).Env,
			workspace.CommandTimeout, map[string]string{"git": fixturegit.CompiledGit(t), "jj": layout.JJ}),
		seen: &copyStoryCommands{},
	}
	pods := &copyStoryPods{assignedTaskPodRuntime: &assignedTaskPodRuntime{productionPodRuntime{Runtime: rt}},
		issueDir: layout.Issue, run: run, dispatch: calls, log: func(line string) { t.Log(line) }}
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	process.sup.store, process.sup.deps.Store, process.sup.deps.Runtime = st, st, pods
	process.sup.deps.TaskClaim = st.HasTaskClaim
	process.sup.deps.Specs = specs{project: process.project, stateDir: t.TempDir(), prompts: composer, runtimeName: "kubernetes",
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse(repo), DefaultBranch: "main"}, nil
		}}
	acts := &copyStoryActs{}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: project, projectID: "legion",
		log: quietLogger(), now: time.Now, records: record.NewStore(), outbox: &outbox{supervisor: process.sup, acts: acts}}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue

	read := func() (dispatch.WorkflowSnapshot, map[string]dispatch.WorkflowTaskSlot) {
		t.Helper()
		snapshot, err := client.WorkflowSnapshot(ctx, issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		slots := map[string]dispatch.WorkflowTaskSlot{}
		for _, slot := range snapshot.Tasks {
			slots[slot.ID] = slot
		}
		return snapshot, slots
	}
	latest := func(task, attempt string) (store.SavedTaskLaunch, bool) {
		t.Helper()
		launch, found, err := st.LatestTaskLaunch(ctx, issue.Key, task, attempt)
		if err != nil {
			t.Fatal(err)
		}
		return launch, found
	}
	settle := func(why string, done func() bool) {
		t.Helper()
		for range 5 {
			if done() {
				return
			}
			snapshot, _ := read()
			if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
				t.Logf("the pass to %s returned: %v", why, err)
			}
		}
	}

	_, slots := read()
	buildKey, checkKey := slots["build"].Key, slots["check"].Key
	if buildKey == "" || checkKey == "" {
		t.Fatalf("Dispatch has no slot for both tasks: %+v", slots)
	}
	buildName := workspace.NativeTaskWorktree(issue.Key, issue.Key+"/"+buildKey)
	checkName := workspace.NativeTaskWorktree(issue.Key, issue.Key+"/"+checkKey)
	buildDir, err := workspace.TaskDir(layout.Issue, buildName)
	if err != nil {
		t.Fatal(err)
	}
	blockedDir, err := workspace.TaskDir(layout.Issue, checkName)
	if err != nil {
		t.Fatal(err)
	}
	const obstruction = "this path holds no working copy\n"
	if err := os.MkdirAll(filepath.Dir(blockedDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blockedDir, []byte(obstruction), 0o600); err != nil {
		t.Fatal(err)
	}

	settle("take and start both tasks", func() bool {
		snapshot, slots := read()
		build, check := slots["build"], slots["check"]
		if build.Attempt == "" || check.Attempt == "" {
			return false
		}
		started, found := latest(buildKey, build.Attempt)
		checked, _ := taskAttemptOf(snapshot, check.Attempt)
		return found && started.ProcessLocator != nil && len(checked.Launches) != 0 && checked.Launches[0].Retired
	})
	snapshot, slots := read()
	firstAttempt, checkAttempt := slots["build"].Attempt, slots["check"].Attempt
	first, found := latest(buildKey, firstAttempt)
	if !found || first.ProcessLocator == nil || first.EndedAt != nil {
		t.Fatalf("the first attempt %s of the task has launch %+v (found %t), want a running process", firstAttempt, first, found)
	}
	placed, _ := taskAttemptOf(snapshot, firstAttempt)
	if len(placed.Launches) != 1 || placed.Launches[0].Placement == nil ||
		*placed.Launches[0].Placement != copyStoryPlace(issue.Key, buildKey, repo, base) {
		t.Fatalf("Dispatch placed the first attempt at %+v, want a worktree at %s", placed.Launches, base)
	}
	opened := pods.opensOf(buildName)
	if len(opened) != 1 || opened[0].err != nil || opened[0].dir != buildDir || opened[0].revision != base ||
		opened[0].worker != first.Claim || opened[0].generation != first.ProcessGeneration {
		t.Fatalf("the runtime opened the task's copy %+v, want one open of %s at %s for %s generation %d",
			opened, buildDir, base, first.Claim, first.ProcessGeneration)
	}
	if opened[0].created != 1 || opened[0].checks == 0 {
		t.Fatalf("the first start made %d working copies after %d Dispatch checks, want one copy made after Dispatch checked the launch",
			opened[0].created, opened[0].checks)
	}

	blocked := pods.opensOf(checkName)
	var mismatch *workspace.TaskCheckoutUnavailable
	if len(blocked) == 0 || blocked[0].dir != "" || !errors.As(blocked[0].err, &mismatch) || mismatch.Revision != base {
		t.Fatalf("the runtime opened the blocked copy as %+v, want a checkout mismatch at %s", blocked, base)
	}
	refused, _ := taskAttemptOf(snapshot, checkAttempt)
	if len(refused.Launches) == 0 || !refused.Launches[0].Retired || refused.Launches[0].EndResult != "checkout_mismatch" {
		t.Fatalf("Dispatch holds the blocked task's launches as %+v, want its first launch retired for a checkout mismatch", refused.Launches)
	}
	ended, err := st.TaskLaunches(ctx, issue.Key, checkKey)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(ended, func(l store.SavedTaskLaunch) bool { return l.Attempt == checkAttempt && l.Launch == 1 })
	if i < 0 || ended[i].EndedAt == nil || ended[i].ProcessLocator != nil {
		t.Fatalf("the daemon holds the blocked task's launches as %+v, want launch 1 ended with no process", ended)
	}
	for _, call := range rt.CallsOf("Spawn") {
		if call.Spec.Claim == ended[i].Claim {
			t.Fatalf("the blocked task's worker %s started a process: %+v", ended[i].Claim, call.Spec.TaskWorktree)
		}
	}
	if data, err := os.ReadFile(blockedDir); err != nil || string(data) != obstruction {
		t.Fatalf("the refused start changed what stands at %s: %q (%v)", blockedDir, data, err)
	}
	if observed, err := rt.Probe(ctx, *first.ProcessLocator); err != nil || observed.Kind != runtime.Alive ||
		slices.ContainsFunc(rt.CallsOf("Stop"), func(c fake.Call) bool { return c.Locator.Claim == first.Claim }) {
		t.Fatalf("after the blocked task ended, the first worker is %+v (%v), want it still running", observed, err)
	}

	layout.Do(buildDir, "git", "switch", "-c", "local-work")
	layout.Do(buildDir, "git", "commit", "--allow-empty", "-m", "work that is not pushed")
	unpushed := layout.Do(buildDir, "git", "rev-parse", "HEAD")
	const changed, untracked = "an edit no commit holds\n", "a file git does not track\n"
	if err := os.WriteFile(filepath.Join(buildDir, "base.txt"), []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(buildDir, "notes.txt"), []byte(untracked), 0o600); err != nil {
		t.Fatal(err)
	}
	moved := layout.Push(layout.Commit("main", map[string]string{"moved.txt": "the base moved\n"}, "move the base"), "main")
	layout.Do(layout.Clone, layout.JJ, "git", "fetch", "--branch", "main", "--ignore-working-copy", "-R", layout.Clone)
	hub.move(moved)

	m, unpin, found, err := process.sup.MachineOf(ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("read the first worker: found %t, error %v", found, err)
	}
	defer unpin()
	if err := m.Handle(ctx, supervise.RequestDeliver{Claim: first.Claim, ID: first.BindingID, Task: "Build the change",
		PlanTask: buildKey, TaskLaunch: &first.TaskLaunch, TaskLaunchProof: first.TaskLaunchProof}); err != nil {
		t.Fatal(err)
	}
	if err := m.Handle(ctx, supervise.RequestStop{Claim: first.Claim, By: supervise.AskedByDaemon}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	observed, err := rt.Probe(ctx, *first.ProcessLocator)
	if err != nil || observed.Kind != runtime.Gone {
		t.Fatalf("the first process = %+v, error %v, want it gone", observed, err)
	}
	if err := st.RecordObservedTaskExit(ctx, first, observed); err != nil {
		t.Fatal(err)
	}
	closed, err := client.CloseTaskRelease(ctx, issue.Key, buildKey, dispatch.TaskReleaseClose{TeamRun: first.TeamRun, Attempt: first.Attempt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.OpenTaskRelease(ctx, issue.Key, buildKey, dispatch.TaskReleaseOpen{TeamRun: first.TeamRun, ReleaseID: closed.ReleaseID,
		Ended: []dispatch.TaskLaunchEnd{{Attempt: first.Attempt, Number: first.Launch, BindingID: first.BindingID}}}); err != nil {
		t.Fatal(err)
	}

	settle("start the task's next attempt", func() bool {
		_, slots := read()
		next := slots["build"].Attempt
		if next == "" || next == firstAttempt {
			return false
		}
		launch, found := latest(buildKey, next)
		return found && (launch.ProcessLocator != nil || launch.EndedAt != nil)
	})
	snapshot, slots = read()
	nextAttempt := slots["build"].Attempt
	approved, found := taskAttemptOf(snapshot, nextAttempt)
	if nextAttempt == firstAttempt || !found || !approved.Current || len(approved.Launches) == 0 || approved.Launches[0].Placement == nil {
		t.Fatalf("after the release Dispatch holds attempt %q (%+v), want a new current attempt of the task with a placed launch", nextAttempt, approved)
	}
	candidate := *approved.Launches[0].Placement
	if candidate != copyStoryPlace(issue.Key, buildKey, repo, moved) || candidate.PlaceKey != placed.Launches[0].Placement.PlaceKey {
		t.Fatalf("Dispatch placed the next attempt at %+v, want the same worktree place at the moved base %s", candidate, moved)
	}
	second, found := latest(buildKey, nextAttempt)
	if !found || second.ProcessLocator == nil || second.EndedAt != nil || approved.Launches[0].Retired || approved.Launches[0].EndResult != "" {
		t.Fatalf("the start of the next attempt at %s left launch %+v (found %t) and Dispatch's %+v, want a running process",
			moved, second, found, approved.Launches[0])
	}
	opened = pods.opensOf(buildName)
	if len(opened) != 2 || opened[1].err != nil || opened[1].dir != buildDir || opened[1].revision != moved || opened[1].worker != second.Claim {
		t.Fatalf("the runtime opened the task's copy %+v, want a second open of %s at %s", opened, buildDir, moved)
	}
	if opened[1].created != 0 || opened[1].commands == 0 || opened[1].checks == 0 {
		t.Fatalf("the second start made %d working copies with %d commands after %d Dispatch checks, want the copy checked and reopened, not made",
			opened[1].created, opened[1].commands, opened[1].checks)
	}
	if branch := layout.Do(buildDir, "git", "rev-parse", "--abbrev-ref", "HEAD"); branch != "local-work" {
		t.Errorf("after the start at the moved base the copy is on %q, want the worker's branch local-work", branch)
	}
	if head := layout.Do(buildDir, "git", "rev-parse", "HEAD"); head != unpushed {
		t.Errorf("after the start at the moved base the copy is at %s, want the unpushed commit %s", head, unpushed)
	}
	for file, want := range map[string]string{"base.txt": changed, "notes.txt": untracked, "moved.txt": ""} {
		got, err := os.ReadFile(filepath.Join(buildDir, file))
		if errors.Is(err, os.ErrNotExist) {
			got, err = nil, nil
		}
		if err != nil || string(got) != want {
			t.Errorf("after the start at the moved base %s holds %q (%v), want %q", file, got, err, want)
		}
	}

	if made := acts.made(); len(made) != 0 {
		t.Errorf("the daemon provisioned working copies itself: %v", made)
	}
	for _, path := range []string{
		"/api/v2/issues/" + issue.Key + "/runs/" + firstAttempt + "/launches/1",
		"/api/v2/issues/" + issue.Key + "/runs/" + nextAttempt + "/launches/1",
	} {
		if calls.count(http.MethodPut, path) == 0 {
			t.Errorf("Dispatch was never asked to confirm %s: %v", path, calls.seen())
		}
	}
	if path := "/api/v2/issues/" + issue.Key + "/runs/" + checkAttempt + "/launches/1"; calls.count(http.MethodDelete, path) != 1 {
		t.Errorf("the blocked launch %s was ended %d times: %v", path, calls.count(http.MethodDelete, path), calls.seen())
	}
	if heads := hub.answered(); !slices.Contains(heads, base) || !slices.Contains(heads, moved) {
		t.Errorf("Dispatch read the default branch at %v, want reads before and after the base moved to %s", heads, moved)
	}
	for _, open := range pods.opensOf(buildName) {
		t.Logf("runtime open of %s at %s: %d copies made, %d commands, %d Dispatch checks", open.name, open.revision, open.created, open.commands, open.checks)
	}
}

func copyStoryPlace(issue, task, repo, revision string) report.Placement {
	return report.Placement{Workspace: "worktree", PlaceKey: issue + "/" + task, Repository: repo, Revision: revision, RepositoryID: 81}
}

type copyStoryGitHub struct {
	head  atomic.Pointer[string]
	mu    sync.Mutex
	reads []string
}

func (g *copyStoryGitHub) move(head string) { g.head.Store(&head) }

func (g *copyStoryGitHub) answered() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reads)
}

func (g *copyStoryGitHub) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens" {
			w.WriteHeader(http.StatusCreated)
			mintedToken(w, "copy-story-github-token", map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"})
			return
		}
		head := ""
		if held := g.head.Load(); held != nil {
			head = *held
		}
		tail, onRepo := strings.CutPrefix(r.URL.Path, "/repos/acme/widgets")
		switch {
		case !onRepo || head == "" || r.Method != http.MethodGet:
		case tail == "":
			_, _ = io.WriteString(w, `{"id":81,"full_name":"acme/widgets","default_branch":"main"}`)
			return
		case tail == "/installation":
			_, _ = io.WriteString(w, `{"id":1,"permissions":{"contents":"read","metadata":"read","pull_requests":"read"}}`)
			return
		case tail == "/git/ref/heads/main":
			g.mu.Lock()
			g.reads = append(g.reads, head)
			g.mu.Unlock()
			_, _ = io.WriteString(w, `{"ref":"refs/heads/main","object":{"sha":"`+head+`","type":"commit"}}`)
			return
		case tail == "/branches/main":
			_, _ = io.WriteString(w, `{"name":"main","commit":{"sha":"`+head+`"}}`)
			return
		case tail == "/commits/main" || tail == "/commits/"+head:
			if strings.Contains(r.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = io.WriteString(w, head)
			} else {
				_, _ = io.WriteString(w, `{"sha":"`+head+`","commit":{"tree":{"sha":"`+head+`"}}}`)
			}
			return
		}
		t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

type copyStoryDispatch struct {
	next  http.RoundTripper
	mu    sync.Mutex
	calls []string
}

func (d *copyStoryDispatch) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.Contains(r.URL.Path, "/launches/") {
		d.mu.Lock()
		d.calls = append(d.calls, r.Method+" "+r.URL.Path)
		d.mu.Unlock()
	}
	return d.next.RoundTrip(r)
}

func (d *copyStoryDispatch) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

func (d *copyStoryDispatch) count(method, path string) int {
	n := 0
	for _, call := range d.seen() {
		if call == method+" "+path {
			n++
		}
	}
	return n
}

func (d *copyStoryDispatch) confirms() int {
	n := 0
	for _, call := range d.seen() {
		if strings.HasPrefix(call, http.MethodPut+" ") {
			n++
		}
	}
	return n
}

type copyStoryCommands struct {
	mu   sync.Mutex
	argv [][]string
}

func (c *copyStoryCommands) take() [][]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := c.argv
	c.argv = nil
	return taken
}

type copyStoryRunner struct {
	workspace.Runner
	seen *copyStoryCommands
}

func (r copyStoryRunner) Run(ctx context.Context, command workspace.Command) (workspace.Result, error) {
	r.seen.mu.Lock()
	r.seen.argv = append(r.seen.argv, slices.Clone(command.Argv))
	r.seen.mu.Unlock()
	return r.Runner.Run(ctx, command)
}

type copyStoryOpen struct {
	worker     claim.Token
	generation uint64
	name       string
	revision   string
	dir        string
	created    int
	commands   int
	checks     int
	err        error
}

type copyStoryPods struct {
	*assignedTaskPodRuntime
	issueDir string
	run      copyStoryRunner
	dispatch *copyStoryDispatch
	log      func(string)
	mu       sync.Mutex
	opens    []copyStoryOpen
}

func (p *copyStoryPods) opensOf(name string) []copyStoryOpen {
	p.mu.Lock()
	defer p.mu.Unlock()
	var of []copyStoryOpen
	for _, open := range p.opens {
		if open.name == name {
			of = append(of, open)
		}
	}
	return of
}

func (p *copyStoryPods) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	const pod = "copy-story-pod"
	loc := runtime.Locator{
		Claim: spec.Claim, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation(pod, spec.Generation),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", PodUID: pod,
			Container: runtime.IssuePodContainer, Generation: spec.Generation},
	}
	confirms := p.dispatch.confirms()
	if spec.PrepareTaskPodStart != nil {
		if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
			return runtime.Locator{}, errors.Join(runtime.ErrTaskPreparation, err)
		}
	}
	if spec.CheckProcessStart != nil {
		if err := spec.CheckProcessStart(ctx); err != nil {
			return runtime.Locator{}, runtime.NoProcessStarted(err)
		}
	}
	if task := spec.TaskWorktree; task != nil {
		open := copyStoryOpen{worker: spec.Claim, generation: spec.Generation, name: task.Name, revision: task.Revision,
			checks: p.dispatch.confirms() - confirms}
		p.run.seen.take()
		made, err := workspace.ProvisionPodTaskAt(ctx, p.run, p.issueDir, "main", task.Name, task.Revision, workspace.GitOrigin{}, p.log)
		open.dir, open.err = made.Dir, err
		for _, argv := range p.run.seen.take() {
			open.commands++
			if at := slices.Index(argv, "workspace"); at >= 0 && at+1 < len(argv) && argv[at+1] == "add" {
				open.created++
			}
		}
		p.opens = append(p.opens, open)
		if err != nil {
			var missing runtime.MissingCheckout
			if errors.As(err, &missing) {
				return runtime.Locator{}, &workspace.TaskCheckoutUnavailable{Revision: task.Revision, Err: runtime.NoProcessStarted(err)}
			}
			return runtime.Locator{}, runtime.NoProcessStarted(err)
		}
	}
	p.Runtime.ScriptSpawn(fake.SpawnResult{Locator: loc})
	return p.Runtime.Spawn(ctx, spec)
}

type copyStoryActs struct {
	outboxActs
	mu    sync.Mutex
	calls []string
}

func (a *copyStoryActs) note(call string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, call)
}

func (a *copyStoryActs) made() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.calls)
}

func (a *copyStoryActs) Provision(_ context.Context, request workspace.Request, _ func(context.Context) (string, error), _ paneuser.Lines) (workspace.Workspace, error) {
	a.note("issue copy of " + request.Issue)
	return workspace.Workspace{}, errors.New("the daemon must leave the working copies to the pod runtime")
}

func (a *copyStoryActs) ProvisionTask(_ context.Context, _ string, _ workspace.Workspace, task runtime.TaskWorktree, _ sync.Locker, _ reviewOrigin, _ paneuser.Lines) (string, error) {
	a.note("task copy " + task.Name + " at " + task.Revision)
	return "", errors.New("the daemon must leave the task copies to the pod runtime")
}
