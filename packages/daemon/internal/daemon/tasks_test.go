package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheExamplePlanRunsItsTasksAtOneTime(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveExamplePlan()
	r.openGate(phase.Implementing)
	r.afterStep = func(_ *stepClaimant, step taskStep) {
		if step.task != "c" || step.phase != string(phase.Implementing) || step.place != 1 {
			return
		}
		started := r.stepOf("c", phase.Implementing, 1)
		if b := started.tasks["b"]; !b.state.StepsPassed() {
			t.Fatalf("c started before b passed its own steps: b stood %q. The tasks then: %v", b.state, started.tasks)
		}
	}
	r.walkFromGate()

	if r.together["a"] != record.TaskRunning || r.together["b"] != record.TaskRunning {
		t.Fatalf("once the first steps of a and b were both taken, the tasks stood %v: want a and b both running, neither done", r.together)
	}
	a, b := r.told["a"], r.told["b"]
	if a.dir == "" || b.dir == "" || a.dir == b.dir {
		t.Fatalf("the working copies of a and b are %+v and %+v: want two directories", a, b)
	}
	r.startedAfter("c", "b")
	r.startedAfter("d", "a", "c")
	r.startsFrom("d", "a", "c")
	r.startedAfter("e", "d")
	r.startsFrom("e", "a", "b", "c", "d")
	r.inOnePod()
}

func TestEachTaskOfTheExamplePlanWorksInItsOwnCopyFromItsJoin(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.walk()

	for _, task := range []string{"a", "b", "c", "d"} {
		r.committedInItsCopy(task)
	}
	if r.together["a"] != record.TaskRunning || r.together["b"] != record.TaskRunning {
		t.Fatalf("once the first steps of a and b were both taken, the tasks stood %v: want a and b running at one time", r.together)
	}
	if a, want := r.told["a"], r.copyFor(claim.IssueBranch(r.key)); a != want {
		t.Fatalf("task a was told the working copy %+v, want the issue's own, %+v", a, want)
	}
	if b, want := r.told["b"], r.copyFor(claim.TaskBranch(r.key, "b")); b != want {
		t.Fatalf("task b was told the working copy %+v, want its own, %+v", b, want)
	}
	r.startsFrom("d", "a", "c")
	r.startsFrom("e", "a", "b", "c", "d")
	r.inOnePod()
	r.readsTheJoinedTree(map[string]string{"x.txt": tasksMainLine})
	r.legionOpensThePullRequestOf("e")
}

func TestAJoinThatConflictsIsRepairedByTheFirstStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, true)
	r.walk()

	join := claim.TaskBranch(r.key, "d") + claim.JoinBranchSuffix
	if !slices.Equal(r.conflictsAtStart["d"], []string{"c"}) {
		t.Fatalf("when the first step of d was given, the store held %v as the needs GitHub refused to join, want c", r.conflictsAtStart["d"])
	}
	for _, task := range []string{"a", "c"} {
		if !r.ancestor(r.lasts[task], r.joinRepaired) {
			t.Fatalf("the join branch %s of d stands at %s once d's implementer pushed its work, which lacks the last commit %s of %s", join, r.joinRepaired, r.lasts[task], task)
		}
	}
	joined := r.fileAt(r.joinRepaired, "x.txt")
	for _, line := range []string{"the line task a wrote\n", "the line task c wrote\n"} {
		if !strings.Contains(joined, line) {
			t.Fatalf("x.txt on the join branch %s holds %q, want the line of a and the line of c", join, joined)
		}
	}
	for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
		if strings.Contains(joined, marker) {
			t.Fatalf("x.txt on the join branch %s holds the conflict marker %q: %q", join, marker, joined)
		}
	}
	if !r.ancestor(r.joinRepaired, r.lasts["d"]) {
		t.Fatalf("the own work of d, %s, does not start from the repaired join %s", r.lasts["d"], r.joinRepaired)
	}
	if told := "GitHub could not join the work of task c into the join branch " + join; !strings.Contains(r.repair, told) {
		t.Fatalf("the task of the first step of d, %q, does not tell its agent %q and how to repair it", r.told["d"], told)
	}
	r.readsTheJoinedTree(map[string]string{"x.txt": "the line task a wrote\nthe line task c wrote\n"})
	r.legionOpensThePullRequestOf("e")
	r.inOnePod()
}

func TestTheOwnerDoesTheRetroOfATaskWithNoImplementationStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveExamplePlan()
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("e", phase.Testing) == 1 })
	owner, retro := r.stepWhere("the retro of task e", func(s taskStep) bool {
		return s.task == "e" && s.phase == string(phase.Retro)
	})
	if architect := r.token(claim.RoleArchitect); owner.token != architect {
		t.Fatalf("the retro of task e was given to %s, want the issue's own architect %s", owner.token, architect)
	}
	owner.mu.Lock()
	secret := owner.secret
	owner.mu.Unlock()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: owner.token, SessionID: owner.session, Secret: secret}, false)
	if status != http.StatusOK {
		t.Fatalf("the owner's ask of what %s owes at the retro of e = %d %s, want 200", owner.token, status, body)
	}
	var owed api.OwedResponse
	if err := json.Unmarshal(body, &owed); err != nil {
		t.Fatalf("decode the owed answer %s: %v", body, err)
	}
	if !owed.Owes || owed.Architect != "" {
		t.Fatalf("the owner %s is told %+v at the retro of e, want it to owe work with no architect named", owner.token, owed)
	}
	r.workStep(owner, retro)
	r.walkOn(nil)

	if owner := r.token(claim.RoleArchitect); r.retroBy != owner {
		t.Fatalf("the retro of task e went to %q, want the issue's own architect %s", r.retroBy, owner)
	}
}

func (r *tasksRig) startedAfter(task string, needs ...string) {
	r.t.Helper()
	states, seen := r.firstRunning[task]
	if !seen {
		r.t.Fatalf("the walk never saw task %s run", task)
	}
	for _, need := range needs {
		if !states[need].StepsPassed() {
			r.t.Fatalf("task %s started before %s passed its own steps: it stood %q. The tasks when %s first ran: %v",
				task, need, states[need], task, states)
		}
	}
}

func (r *tasksRig) startsFrom(task string, from ...string) {
	r.t.Helper()
	branch := claim.TaskBranch(r.key, task)
	made, ok := r.copyOf(branch)
	if !ok {
		r.t.Fatalf("no `legion working-copy` made the working copy of %s on %s", task, branch)
	}
	for _, need := range from {
		last := r.lasts[need]
		if last == "" {
			r.t.Fatalf("the implementer of %s pushed no commit", need)
		}
		if !r.ancestor(last, made.start) {
			r.t.Fatalf("the working copy of %s, %s, started at %s, which lacks the last commit %s of %s", task, made.dir, made.start, last, need)
		}
	}
}

func (r *tasksRig) committedInItsCopy(task string) {
	r.t.Helper()
	branch := claim.IssueBranch(r.key)
	if task != "a" {
		branch = claim.TaskBranch(r.key, task)
	}
	want := r.copyFor(branch)
	if told := r.told[task]; told != want {
		r.t.Fatalf("task %s was told the working copy %+v, want %+v", task, told, want)
	}
	if head := r.inPod(want.dir, "rev-parse", "HEAD"); head != r.lasts[task] {
		r.t.Fatalf("the implementer of %s pushed %s, and the directory its task names, %s, stands at %s", task, r.lasts[task], want.dir, head)
	}
}

func (r *tasksRig) readsTheJoinedTree(also map[string]string) {
	r.t.Helper()
	want := map[string]string{}
	for _, task := range []string{"a", "b", "c", "d"} {
		want[task+".txt"] = r.workOf(task)[task+".txt"]
	}
	for path, content := range also {
		want[path] = content
	}
	for path, content := range want {
		if r.tested[path] != content {
			r.t.Fatalf("the tester of e read %s as %q, want %q: it reads the joined tree. It read %v", path, r.tested[path], content, r.tested)
		}
	}
}

func (r *tasksRig) legionOpensThePullRequestOf(task string) {
	r.t.Helper()
	branch := claim.TaskBranch(r.key, task)
	for _, pull := range r.repo.PullRequests() {
		if pull.Head == branch {
			if pull.Base != "main" || pull.OpenedWith != workflowAppToken {
				r.t.Fatalf("the pull request #%d of %s is against %s, opened with %q: want against main, opened by Legion with %q", pull.Number, task, pull.Base, pull.OpenedWith, workflowAppToken)
			}
			return
		}
	}
	r.t.Fatalf("no pull request was opened on %s; GitHub holds %+v", branch, r.repo.PullRequests())
}

func (r *tasksRig) inOnePod() {
	r.t.Helper()
	launches, creates := r.podLaunches()
	if len(creates) != 1 {
		r.t.Fatalf("the Kubernetes fake created the pods %v, want the one pod of %s", creates, r.key)
	}
	_, pod, _ := strings.Cut(creates[0], " ")
	for _, launch := range launches {
		if launch.pod != pod {
			r.t.Fatalf("%s of %s went into %s, not the one pod %s of the issue", launch.method, launch.claim, launch.pod, pod)
		}
	}
	for _, call := range r.rt.Calls() {
		if call.Method == "ReplacePod" || call.Method == "ReplaceIssuePod" || call.Method == "ReplaceRoundPodAtLaunch" {
			r.t.Fatalf("Legion asked the runtime for another pod: %s of %s", call.Method, call.PodUID)
		}
	}
}
