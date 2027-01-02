package daemon

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Scripted agents that read nothing but the brief the daemon delivers push to a real repository and
// open pull requests on a GitHub stand-in. The plan of the issue has the implementer tasks a and b,
// which do not need each other. The first run starts a before b and the second b before a, each on
// fresh daemon state, and each relaunches the task that started first after its process died. The
// third run starts a; while a runs with its pull request open, a later version of the plan adds c,
// c starts, and then a relaunches. Before each run the test writes down the branch of each task's id.
func TestScriptedAgentsPushToTheBranchesOfTheirTaskIds(t *testing.T) {
	t.Parallel()
	byOrder := map[string]map[string]string{}
	for _, order := range [][]string{{"a", "b"}, {"b", "a"}} {
		name := order[0] + " starts before " + order[1]
		t.Run(name, func(t *testing.T) {
			run := newTaskBranchRun(t, "a", "b")
			want := run.writeDown("a", "b")
			got := map[string]string{}
			for _, id := range order {
				got[id] = run.start(id)
			}
			first := order[0]
			again := run.relaunch(first)
			for _, id := range order {
				if got[id] != want[id] {
					t.Errorf("the agent of task %s worked on %s, want %s, the branch of its id", id, got[id], want[id])
				}
			}
			if again != got[first] {
				t.Errorf("task %s, which started first, moved from %s to %s at its next launch", first, got[first], again)
			}
			run.requirePulls(got)
			byOrder[name] = got
		})
	}
	if first, second := byOrder["a starts before b"], byOrder["b starts before a"]; first != nil && second != nil && !maps.Equal(first, second) {
		t.Errorf("the branches depend on the start order: %v with a first, %v with b first", first, second)
	}
	t.Run("a later version adds c while a runs", func(t *testing.T) {
		run := newTaskBranchRun(t, "a", "b")
		want := run.writeDown("a", "b", "c")
		a := run.start("a")
		pull := run.github.openPull(a)
		run.addVersion("c")
		c := run.start("c")
		again := run.relaunch("a")
		if a != want["a"] || c != want["c"] {
			t.Errorf("the agents of a and c worked on %s and %s, want %s and %s, the branches of their ids", a, c, want["a"], want["c"])
		}
		if again != a || pull == 0 || run.github.openPull(a) != pull {
			t.Errorf("after c started, a's next launch worked on %s, and the open pull request on %s was #%d and is #%d; want %s and the same pull request",
				again, a, pull, run.github.openPull(a), a)
		}
		run.requirePulls(map[string]string{"a": a, "c": c})
	})
}

func TestTaskBranchUsesTheAttemptAttestationAssignment(t *testing.T) {
	t.Parallel()
	run := newTaskBranchRun(t, "check")
	attempt := run.snapshot.Attempts[0]
	attempt.Definition.Attests = []string{"work"}
	ctx := t.Context()
	token, err := claim.AgentToken(run.r.project, run.snapshot.Issue, claim.Agent(attempt.Definition.Agent))
	if err != nil {
		t.Fatal(err)
	}
	launch, err := run.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{
		Issue: run.snapshot.Issue, Task: attempt.TaskKey, Attempt: attempt.ID, Launch: 1,
	}, attempt.TeamRun, token)
	if err != nil {
		t.Fatal(err)
	}
	choice, held, err := run.w.taskLaunchBranch(ctx, run.snapshot, attempt, launch, run.placement)
	if err != nil || choice != nil || held != "" {
		t.Fatalf("recorded attester overruled by latest producer definition: branch %+v, held %q, error %v", choice, held, err)
	}

	run.snapshot.Plan.Tasks[0].Attests = []string{"work"}
	attempt.Definition.Attests = nil
	choice, held, err = run.w.taskLaunchBranch(ctx, run.snapshot, attempt, launch, run.placement)
	if err != nil || choice == nil || choice.Branch != "legion/LEGION-209.check" || held != "legion/LEGION-209.check" {
		t.Fatalf("recorded producer overruled by latest attester definition: branch %+v, held %q, error %v", choice, held, err)
	}
}

// Dispatch can commit the confirmation of a launch while its answer is lost. The daemon then holds no
// branch for that launch, and it can start another task first. Here the attempt that was taken with the
// id a before a rename of a to build loses the answer. The new task a, which has the id a, starts next,
// and its agent works on the branch of its id. The first task then starts on the branch of its key.
// Dispatch counts the first launch first, so it reads the branch that each agent works on only from
// the branch that the daemon names in the launch's confirmations before the agent gets its brief
// (Binding.Branch): before the first launch is confirmed again, and after.
func TestDispatchReadsTheBranchThatTheDaemonGaveATaskAfterTheAnswerToALaunchWasLost(t *testing.T) {
	t.Parallel()
	run := newTaskBranchRun(t)
	run.addTask("default/a", "a", "build")
	run.addTask("default/a-added", "a", "a")
	waiting := run.slots["default/a"]
	run.dispatch.lose(waiting.Attempt)
	if err := run.w.launchSelectedTask(t.Context(), run.snapshot, waiting); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("the launch of task default/a whose answer was lost: %v, want %v", err, io.ErrUnexpectedEOF)
	}
	added := run.start("default/a-added")
	if named := run.dispatch.branchOf("default/a-added"); named != added {
		t.Errorf("before the launch whose answer was lost is confirmed again, the agent of the new task a works on %s, and Dispatch names %q", added, named)
	}
	first := run.start("default/a")
	if want := taskbranch.Of(custodyTestIssue, "a", 1); added != want {
		t.Errorf("the agent of the new task a works on %s, want %s, the branch of its id", added, want)
	}
	if want := taskbranch.Of(custodyTestIssue, "default/a", 1); first != want {
		t.Errorf("the agent of the task whose answer was lost works on %s, want %s, the branch of its key", first, want)
	}
	for key, worked := range map[string]string{"default/a-added": added, "default/a": first} {
		if named := run.dispatch.branchOf(key); named != worked {
			t.Errorf("the agent of task %s works on %s, and Dispatch names %q", key, worked, named)
		}
	}
	run.requirePulls(map[string]string{"default/a-added": added, "default/a": first})
}

// taskBranchRun is one run on fresh daemon state: a store, a supervisor on the fake runtime, a
// workflow runtime with a Dispatch stand-in, a real repository and a GitHub stand-in.
type taskBranchRun struct {
	t         *testing.T
	st        *store.Store
	r         *issueRig
	clock     *heldClock
	w         *workflowRuntime
	dispatch  *taskBranchDispatch
	placement report.Placement
	snapshot  dispatch.WorkflowSnapshot
	slots     map[string]dispatch.WorkflowTaskSlot
	git       fixturegit.Runner
	root      string
	origin    string
	github    *taskBranchGitHub
	pushed    map[string]string
	works     int
}

func newTaskBranchRun(t *testing.T, ids ...string) *taskBranchRun {
	t.Helper()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = custodyPlacementSpecs{}
	root := t.TempDir()
	run := &taskBranchRun{t: t, st: st, r: r, clock: clock, root: root, origin: filepath.Join(root, "origin.git"),
		git: fixturegit.Isolated(t, filepath.Join(root, "home")), slots: map[string]dispatch.WorkflowTaskSlot{}, pushed: map[string]string{},
		placement: report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: "acme/widgets"}}
	seed := filepath.Join(root, "seed")
	run.git.Run(root, fixturegit.InitBare(run.origin, "main")...)
	run.git.Run(root, fixturegit.InitWorkTree(seed, "main")...)
	run.git.Run(seed, "git", "commit", "--quiet", "--allow-empty", "-m", "base")
	run.git.Run(seed, "git", "push", "--quiet", run.origin, "main")
	run.github = newTaskBranchGitHub(t, run.git, run.origin)
	run.dispatch = &taskBranchDispatch{placement: run.placement, snapshot: &run.snapshot}
	run.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: run.dispatch,
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	repository := run.placement.Repository
	run.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Repository: &repository,
		Plan: &dispatch.WorkflowPlan{ID: "plan-of-the-issue", Generation: 1}}
	run.addVersion(ids...)
	return run
}

// addVersion gives the plan its next version, which adds the tasks ids, and Dispatch their attempts.
func (run *taskBranchRun) addVersion(ids ...string) {
	t := run.t
	t.Helper()
	plan := run.snapshot.Plan
	version := 1
	if plan.Version != nil {
		version = *plan.Version + 1
	}
	plan.Version = &version
	for _, id := range ids {
		run.addTask(id, id, id)
	}
}

// addTask gives the plan's version the task current under key, and Dispatch an attempt of key that was
// taken with the id id: after a rename of id to current, the attempt is of the task before the rename.
func (run *taskBranchRun) addTask(key, id, current string) {
	t := run.t
	t.Helper()
	plan := run.snapshot.Plan
	take, err := run.st.ReserveTaskTake(t.Context(), custodyTestIssue, key, 5)
	if err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	if err := run.st.RecordTaskTake(t.Context(), take, attempt); err != nil {
		t.Fatal(err)
	}
	task := dispatch.WorkflowTask{ID: id, Role: "implementer", Type: "implementation", Agent: "worker-" + fileName(key), Repository: run.placement.Repository}
	planned := task
	if planned.ID = current; key != current {
		planned.BlockID = key
	}
	plan.Tasks = append(plan.Tasks, planned)
	run.snapshot.Attempts = append(run.snapshot.Attempts, dispatch.WorkflowAttempt{ID: attempt, Task: id, TaskKey: key, TeamRun: take.TeamRun,
		PlanID: plan.ID, PlanVersion: *plan.Version, Current: true, Definition: task})
	run.slots[key] = dispatch.WorkflowTaskSlot{ID: current, Key: key, Role: "implementer", TeamRun: take.TeamRun, Attempt: attempt,
		LaunchReady: true, ReadinessRevision: 6}
}

// fileName is key with each slash a dash, for a file, a session or an agent named for a task.
func fileName(key string) string {
	return strings.ReplaceAll(key, "/", "-")
}

func (run *taskBranchRun) writeDown(ids ...string) map[string]string {
	want := map[string]string{}
	for _, id := range ids {
		want[id] = taskbranch.Of(custodyTestIssue, id, run.snapshot.Plan.Generation)
	}
	if names := slices.Compact(slices.Sorted(maps.Values(want))); len(names) != len(ids) || slices.Contains(names, claim.IssueBranch(custodyTestIssue)) {
		run.t.Fatalf("the ids give the branches %v, want one of its own for each task and none the issue's branch", want)
	}
	return want
}

// start runs the roster passes that start task id: the first spawns its process, which registers and
// says it is ready, and the second binds the task to that session and delivers the brief.
func (run *taskBranchRun) start(id string) string {
	run.t.Helper()
	run.pass(id, "spawn")
	launch := run.latest(id)
	if launch.Launch != 1 || launch.ProcessGeneration == 0 || launch.ProcessLocator == nil {
		run.t.Fatalf("the roster pass bound no process to task %s: %+v", id, launch)
	}
	return run.deliver(id, launch)
}

// relaunch ends the process of task id as a crash does, and runs the roster passes that start the
// task's next launch and deliver its brief.
func (run *taskBranchRun) relaunch(id string) string {
	t := run.t
	t.Helper()
	before := run.latest(id)
	m := run.machine(before.Claim)
	run.clock.advance(time.Second)
	run.r.rt.ScriptProbeOf(before.Claim, fake.ProbeResult{Kind: runtime.Gone})
	if err := m.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *before.ProcessLocator,
		Kind: runtime.Gone, At: run.clock.Now()}}); err != nil {
		t.Fatalf("end the process of task %s: %v", id, err)
	}
	run.pass(id, "relaunch")
	after := run.latest(id)
	if after.Launch != before.Launch+1 || after.ProcessGeneration == 0 || after.ProcessLocator == nil {
		t.Fatalf("the roster pass after the end of task %s's launch %d bound launch %+v, want the next launch with a process", id, before.Launch, after)
	}
	return run.deliver(id, after)
}

func (run *taskBranchRun) deliver(id string, launch store.SavedTaskLaunch) string {
	t := run.t
	t.Helper()
	m := run.machine(launch.Claim)
	conn := fake.NewConn()
	run.r.conns.Register(launch.Claim, conn)
	// A relaunched process resumes its claim's agent session.
	generation, session := m.Claim().Generation, cmp.Or(m.Claim().Session, "ses-"+fileName(id))
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: launch.Claim, Generation: generation, Session: session,
			SessionFile: "/sessions/" + session + ".jsonl", PluginContract: run.r.sup.deps.PluginContract},
		supervise.RequestReady{Claim: launch.Claim, Generation: generation, Session: session},
	} {
		if err := m.Handle(t.Context(), event); err != nil {
			t.Fatalf("handle %T for task %s: %v", event, id, err)
		}
	}
	attempt := &run.snapshot.Attempts[slices.IndexFunc(run.snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.TaskKey == id })]
	for i := range attempt.Launches {
		attempt.Launches[i].Retired = true
	}
	placement := run.placement
	attempt.Launches = append(attempt.Launches, dispatch.WorkflowLaunch{Number: launch.Launch, Agent: attempt.Definition.Agent, Placement: &placement})
	run.pass(id, "deliver")
	testwait.Returns(t, "the brief of task "+id+" to reach its agent", m.Wait)
	prompts := conn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != launch.BindingID {
		t.Fatalf("the agent of task %s got %d prompts (%+v), want its brief for binding %s", id, len(prompts), prompts, launch.BindingID)
	}
	attempt.Launches[len(attempt.Launches)-1].Session = session
	return run.work(id, prompts[0].Message)
}

func (run *taskBranchRun) pass(id, stage string) {
	run.t.Helper()
	if err := run.w.launchSelectedTask(run.t.Context(), run.snapshot, run.slots[id]); err != nil {
		run.t.Fatalf("%s task %s: %v", stage, id, err)
	}
}

func (run *taskBranchRun) latest(id string) store.SavedTaskLaunch {
	run.t.Helper()
	launch, found, err := run.st.LatestTaskLaunch(run.t.Context(), custodyTestIssue, id, run.slots[id].Attempt)
	if err != nil || !found {
		run.t.Fatalf("read the latest launch of task %s: found %t, %v", id, found, err)
	}
	return launch
}

func (run *taskBranchRun) machine(token claim.Token) *supervise.Machine {
	run.t.Helper()
	m, unpin, found, err := run.r.sup.MachineOf(run.t.Context(), token)
	if err != nil || !found {
		run.t.Fatalf("load the claim %s: found %t, %v", token, found, err)
	}
	run.t.Cleanup(unpin)
	return m
}

var (
	briefBranch = regexp.MustCompile("Your task's branch is `([^`]+)`\\.")
	briefPull   = regexp.MustCompile(`Your task's branch is the head branch of (\S+)#(\d+)\.`)
	briefCopy   = regexp.MustCompile("working-copy --branch ([^ `]+)")
)

// work is the scripted agent of task id, which reads only its brief. It takes its branch from the
// brief's branch line, or from the head of the pull request that line names, commits to that branch in
// a clone of its own, pushes it, and opens a pull request for it unless one is open.
func (run *taskBranchRun) work(id, brief string) string {
	t := run.t
	t.Helper()
	var branch string
	if found := briefBranch.FindStringSubmatch(brief); found != nil {
		branch = found[1]
		if command := briefCopy.FindStringSubmatch(brief); command == nil || command[1] != branch {
			t.Errorf("the brief of task %s names the branch %s and the working-copy command %q", id, branch, command)
		}
	} else if found := briefPull.FindStringSubmatch(brief); found != nil {
		number, _ := strconv.Atoi(found[2])
		branch = run.github.head(found[1], number)
	} else {
		t.Fatalf("the brief of task %s names no branch:\n%s", id, brief)
	}
	run.works++
	clone := filepath.Join(run.root, fmt.Sprintf("agent-%s-%d", fileName(id), run.works))
	run.git.Run(run.root, "git", "clone", "--quiet", run.origin, clone)
	if run.git.Run(clone, "git", "ls-remote", "--heads", "origin", branch) == "" {
		run.git.Run(clone, "git", "switch", "--quiet", "-c", branch)
	} else {
		run.git.Run(clone, "git", "switch", "--quiet", branch)
	}
	if err := os.WriteFile(filepath.Join(clone, fileName(id)+".txt"), fmt.Appendf(nil, "work %d of task %s\n", run.works, id), 0o600); err != nil {
		t.Fatal(err)
	}
	run.git.Run(clone, "git", "add", "--all")
	run.git.Run(clone, "git", "commit", "--quiet", "-m", "Work of task "+id)
	run.git.Run(clone, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	run.pushed[branch] = run.git.Run(clone, "git", "rev-parse", "HEAD")
	if run.github.openPull(branch) == 0 {
		run.github.open(branch, "Work of task "+id)
	}
	return branch
}

// requirePulls checks that the GitHub stand-in holds one open pull request for each of branches and
// no other, and that the repository holds those branches beside main, each at its agent's last push.
func (run *taskBranchRun) requirePulls(branches map[string]string) {
	t := run.t
	t.Helper()
	want := slices.Sorted(maps.Values(branches))
	var heads []string
	for _, pull := range run.github.list() {
		if pull.State == "open" {
			heads = append(heads, pull.Head.Ref)
		}
	}
	if slices.Sort(heads); !slices.Equal(heads, want) {
		t.Errorf("the GitHub stand-in holds open pull requests on %v, want one on each task's branch %v", heads, want)
	}
	refs := map[string]string{}
	for line := range strings.SplitSeq(run.git.Run(run.root, "git", "ls-remote", "--heads", run.origin), "\n") {
		commit, ref, _ := strings.Cut(line, "\t")
		refs[strings.TrimPrefix(ref, "refs/heads/")] = commit
	}
	delete(refs, "main")
	if names := slices.Sorted(maps.Keys(refs)); !slices.Equal(names, want) {
		t.Errorf("the repository holds the branches %v beside main, want %v", names, want)
	}
	for _, branch := range want {
		if refs[branch] != run.pushed[branch] {
			t.Errorf("the branch %s is at %s, want %s, its agent's last push", branch, refs[branch], run.pushed[branch])
		}
	}
}

// taskBranchDispatch confirms each launch in the issue's working copy and retires an ended launch
// without a report. As Dispatch does, it keeps the launches of the snapshot's attempts in the order
// that it first confirmed them, each with the first branch that a confirmation named for it
// (Binding.Branch). It loses the answer to the next confirmation of each attempt in lost, after it
// kept the launch.
type taskBranchDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	placement report.Placement
	snapshot  *dispatch.WorkflowSnapshot
	mu        sync.Mutex
	starts    []report.TaskBranchStart
	kept      map[string]int
	lost      map[string]bool
}

func (d *taskBranchDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != d.placement.PlaceKey || binding.BindingID == "" || binding.Repository != d.placement.Repository {
		return report.Confirmation{}, fmt.Errorf("unexpected confirmation for %s: %+v", issue, binding)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	key := fmt.Sprintf("%s/%d", attempt, number)
	at, kept := d.kept[key]
	if !kept {
		i := slices.IndexFunc(d.snapshot.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt })
		if i < 0 {
			return report.Confirmation{}, fmt.Errorf("confirmation of launch %d of attempt %s, which the snapshot does not hold", number, attempt)
		}
		a := d.snapshot.Attempts[i]
		at = len(d.starts)
		d.starts = append(d.starts, report.TaskBranchStart{TaskKey: a.TaskKey, Plan: a.PlanID, ID: cmp.Or(a.Definition.ID, a.Task),
			Generation: d.snapshot.Plan.Generation, Place: d.placement.PlaceKey, Produces: taskbranch.ProducesWork(a.Definition)})
		if d.kept == nil {
			d.kept = map[string]int{}
		}
		d.kept[key] = at
	}
	if d.starts[at].Branch == "" {
		d.starts[at].Branch = binding.Branch
	}
	if d.lost[attempt] {
		delete(d.lost, attempt)
		return report.Confirmation{}, io.ErrUnexpectedEOF
	}
	placement := d.placement
	return report.Confirmation{Placement: &placement}, nil
}

// lose loses the answer to the next confirmation of attempt.
func (d *taskBranchDispatch) lose(attempt string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.lost == nil {
		d.lost = map[string]bool{}
	}
	d.lost[attempt] = true
}

// branchOf names the branch of the task key of the snapshot's plan, as Dispatch reads it from the
// launches that it confirmed (report.TaskBranches).
func (d *taskBranchDispatch) branchOf(key string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return report.TaskBranches(d.snapshot.Issue, d.starts)[report.TaskBranchOwner{TaskKey: key, Plan: d.snapshot.Plan.ID}]
}

func (*taskBranchDispatch) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, nil
}

type taskBranchPull struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Head   struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

// taskBranchGitHub stands in for GitHub's pull request API of acme/widgets. It records the head
// branch of each pull request opened, and refuses a head that the repository does not hold or that
// an open pull request already has, as GitHub does.
type taskBranchGitHub struct {
	t      *testing.T
	server *httptest.Server
	mu     sync.Mutex
	pulls  []taskBranchPull
}

func newTaskBranchGitHub(t *testing.T, git fixturegit.Runner, origin string) *taskBranchGitHub {
	g := &taskBranchGitHub{t: t}
	const pulls = "/repos/acme/widgets/pulls"
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == pulls:
			var opened struct{ Head, Base, Title string }
			if err := json.NewDecoder(r.Body).Decode(&opened); err != nil || opened.Base != "main" {
				http.Error(w, "bad pull request", http.StatusUnprocessableEntity)
				return
			}
			held, err := git.Try("", "git", "ls-remote", "--heads", origin, "refs/heads/"+opened.Head)
			if err != nil || strings.TrimSpace(held) == "" || slices.ContainsFunc(g.pulls, func(p taskBranchPull) bool { return p.Head.Ref == opened.Head }) {
				http.Error(w, "no such head, or a pull request already exists for it", http.StatusUnprocessableEntity)
				return
			}
			pull := taskBranchPull{Number: len(g.pulls) + 1, State: "open"}
			pull.Head.Ref = opened.Head
			g.pulls = append(g.pulls, pull)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(pull)
		case r.Method == http.MethodGet && r.URL.Path == pulls:
			head := strings.TrimPrefix(r.URL.Query().Get("head"), "acme:")
			found := []taskBranchPull{}
			for _, pull := range g.pulls {
				if head == "" || pull.Head.Ref == head {
					found = append(found, pull)
				}
			}
			_ = json.NewEncoder(w).Encode(found)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, pulls+"/"):
			number, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, pulls+"/"))
			if err != nil || number < 1 || number > len(g.pulls) {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(g.pulls[number-1])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(g.server.Close)
	return g
}

func (g *taskBranchGitHub) call(method, path string, body any, into any) {
	g.t.Helper()
	var sent bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&sent).Encode(body); err != nil {
			g.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(g.t.Context(), method, g.server.URL+path, &sent)
	if err != nil {
		g.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		g.t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode/100 != 2 {
		g.t.Fatalf("%s %s answered %s", method, path, response.Status)
	}
	if err := json.NewDecoder(response.Body).Decode(into); err != nil {
		g.t.Fatal(err)
	}
}

func (g *taskBranchGitHub) open(branch, title string) {
	var pull taskBranchPull
	g.call(http.MethodPost, "/repos/acme/widgets/pulls", map[string]string{"head": branch, "base": "main", "title": title}, &pull)
}

// openPull answers the number of the open pull request on branch, or 0.
func (g *taskBranchGitHub) openPull(branch string) int {
	var found []taskBranchPull
	g.call(http.MethodGet, "/repos/acme/widgets/pulls?state=open&head=acme:"+branch, nil, &found)
	for _, pull := range found {
		if pull.State == "open" {
			return pull.Number
		}
	}
	return 0
}

func (g *taskBranchGitHub) head(repository string, number int) string {
	if repository != "acme/widgets" {
		g.t.Fatalf("the brief names a pull request of %s, want acme/widgets", repository)
	}
	var pull taskBranchPull
	g.call(http.MethodGet, "/repos/acme/widgets/pulls/"+strconv.Itoa(number), nil, &pull)
	return pull.Head.Ref
}

func (g *taskBranchGitHub) list() []taskBranchPull {
	var found []taskBranchPull
	g.call(http.MethodGet, "/repos/acme/widgets/pulls", nil, &found)
	return found
}
