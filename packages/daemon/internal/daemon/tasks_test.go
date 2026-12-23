// Whole-daemon tests of an example plan and its legacy tester-only variant: tasks a and b
// run `implementer reviewer` with no key, c needs b, d needs a and c, c and d run
// `implementer:cd reviewer:r`, and e, which needs d, runs `implementer tester`.
// E's implementer prepares the branch and opens its pull request without changing the tree.
// Each test boots the daemon under the Kubernetes runtime's fake with a real git repository
// behind the fake GitHub, then walks the plan to its merge (tasksRig, tasks_rig_test.go).
package daemon

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Check p9-parallel (v-parallel). A and B both run before either passes its own steps, in two
// working copies. C starts after B passes its own steps or is done; D does so after A and C.
// D begins its work with A's and C's final commits as ancestors. E's implementer starts after D
// passes its own steps, and prepares a head that contains every input's final commit.
// Every agent starts in the issue's one pod.
//
// Its control (the check's own): the needs of task C taken out of the plan_tasks row the store
// holds once register_plan took the plan, before the gate opens, so C starts with A and B before
// B passed its own steps. The walk judges that rule once it worked C's first step (afterStep), from every task
// as the store held it when that step was taken (walkedStep.tasks), and fails there, before the
// walk goes on: a plan in which C needs nothing has two tasks that merge, which register_plan
// refuses to build, and the walk of such a store fails later, at E's tester's completion. The
// assertion that C starts only after B passed its own steps (startedAfter) stays.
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

// Check p9-copy-and-join (v-copy-and-join), its first test. The example plan runs to its merge,
// and each implementer commits in the directory that its task names. Tasks a and b run at one time
// in two directories: the working copy of the issue, on legion/<KEY>, and the one of
// legion/<KEY>.b. D joins a and c before committing, and e starts with the last commit of
// each other task. Each launch is in the issue's one pod. E's implementer opens its pull request
// before its tester runs.
//
// Its controls: leaving c's input out of d's task leaves its work without c's last commit
// (startsFrom fails); and `legion working-copy` naming no branch
// (the rig's tasksPod.dropsBranch), under which the directory the implementer of b is told holds no
// working copy (the walk fails in implement).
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
	for _, test := range []struct{ task, input string }{{"c", "b"}, {"d", "a"}} {
		branch := claim.TaskBranch(r.key, test.task)
		if made, ok := r.copyOf(branch); !ok || r.lasts[test.input] == "" || made.start != r.lasts[test.input] {
			t.Fatalf("the first working copy of %s started at %s, want task %s's passed head %s", test.task, made.start, test.input, r.lasts[test.input])
		}
	}
	r.startsFrom("d", "a", "c")
	r.startsFrom("e", "a", "b", "c", "d")
	r.inOnePod()
	r.readsTheJoinedTree(map[string]string{"x.txt": tasksMainLine})
	r.examplePreparation()
}

// The first step of d is given the exact input revisions of a and c. Both changed the same
// line of x.txt, so the agent's merge on d's branch conflicts. The agent resolves it before
// writing its own work; e's implementer opens a pull request for that tree, which e's tester reads.
func TestAJoinThatConflictsIsRepairedByTheFirstStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, true)
	r.walk()

	branch := claim.TaskBranch(r.key, "d")
	if r.conflictedInput != "c" {
		t.Fatalf("d's agent hit a conflict merging %q, want c", r.conflictedInput)
	}
	for _, task := range []string{"a", "c"} {
		if !r.ancestor(r.lasts[task], r.joinRepaired) {
			t.Fatalf("the repair on %s at %s lacks task %s's last commit %s", branch, r.joinRepaired, task, r.lasts[task])
		}
	}
	joined := r.fileAt(r.joinRepaired, "x.txt")
	for _, line := range []string{"the line task a wrote\n", "the line task c wrote\n"} {
		if !strings.Contains(joined, line) {
			t.Fatalf("x.txt in the repair on %s holds %q, want the lines of a and c", branch, joined)
		}
	}
	for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
		if strings.Contains(joined, marker) {
			t.Fatalf("x.txt in the repair on %s holds the conflict marker %q: %q", branch, marker, joined)
		}
	}
	if !r.ancestor(r.joinRepaired, r.lasts["d"]) {
		t.Fatalf("the own work of d, %s, does not start from the repaired join %s", r.lasts["d"], r.joinRepaired)
	}
	r.startsFrom("d", "a", "c")
	r.readsTheJoinedTree(map[string]string{"x.txt": "the line task a wrote\nthe line task c wrote\n"})
	r.examplePreparation()
	r.inOnePod()
}

// A recorded legacy plan can still run a task with no built-in preparation step. An external
// agent pushes its joined head and opens its pull request. The daemon restarts during e's original
// tester step. After the tester passes, the daemon starts the merger and gives e's retro beside
// it (workflow's giveRetroBesideMerge). The issue's architect completes the retro with a rating
// of the plan, the daemon takes that completion (retroOf holds it to 200), and the issue reaches
// done after the merge. The daemon promises no order between
// the prompts of the retro and the merge, so the walk waits for e's retro by its task and phase
// (stepWhere) and takes the merge after it. Before the retro's completion, the owner's session
// asks what its claim owes (`POST /legion/v1/claims/owed`) and is told it owes work, with no
// architect above it named.
//
// Its control, the rule before this release: in retroAgent (internal/workflow/retro.go)
// `ownersRetro(w)` read as `false`, under which the retro's start reaches the implementer's own
// claim, A's implementer (`implementer`), which never worked e, and the assertion of the retro's
// agent fails. The owed answer's control: claimOwed answering every
// claim that is no phase worker nothing (`!isPhaseWorker(c.Role) && !architect` read as
// `!isPhaseWorker(c.Role)`), under which the owner is told it owes nothing.
func TestTheOwnerDoesTheRetroOfATaskWithNoImplementationStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	legacy := examplePlan
	legacy.steps = maps.Clone(examplePlan.steps)
	legacy.steps["e"] = "tester"
	legacy.text = nil
	r.seedLegacyTasksPlan(legacy)
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("d", phase.Reviewing) == 1 })
	tester, test := r.nextStep("the legacy tester of task e")
	if test.task != "e" || test.phase != string(phase.Testing) || test.place != 1 || tester.role != claim.RoleTester {
		t.Fatalf("the first legacy step of e went to %s: %+v; want step 1 of the original tester", tester.token, test)
	}
	r.prepareLegacyTask(tester, test, r.lasts["d"])
	r.restartAttestation()
	if task := r.taskRows()["e"]; task.state != record.TaskRunning || !task.open {
		t.Fatalf("after the restart, task e stands %+v; want its already-running tester step", task)
	}
	r.workStep(tester, test)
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

// startedAfter requires each input's own-step pass, not its later external attestation.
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

// startsFrom checks the head before the task's own work. For an implementing task, the agent
// may have had to join more inputs after checking out the branch.
func (r *tasksRig) startsFrom(task string, from ...string) {
	r.t.Helper()
	branch := claim.TaskBranch(r.key, task)
	made, ok := r.copyOf(branch)
	if !ok {
		r.t.Fatalf("no `legion working-copy` made the working copy of %s on %s", task, branch)
	}
	head := made.start
	if prepared := r.preparedHeads[task]; prepared != "" {
		head = prepared
	}
	for _, need := range from {
		last := r.lasts[need]
		if last == "" {
			r.t.Fatalf("the implementer of %s pushed no commit", need)
		}
		if !r.ancestor(last, head) {
			r.t.Fatalf("the work of %s, in %s, started at %s, which lacks the last commit %s of %s", task, made.dir, head, last, need)
		}
	}
}

// committedInItsCopy fails the test unless the first step of task named its own working copy (the
// issue's for a, the one of its own branch beside it for each other) and the last commit its
// implementer pushed is that directory's head.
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

// readsTheJoinedTree fails the test unless the tester of e read each task's file with that task's
// work, and each of also with its content.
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

// examplePreparation checks the original tester ran after preparation and read the branch opened
// by e's implementer, at d's passed head without an extra change.
func (r *tasksRig) examplePreparation() {
	r.t.Helper()
	prep, test := r.stepOf("e", phase.Implementing, 1), r.stepOf("e", phase.Testing, 1)
	if prep.place != 1 || test.place != 2 || r.indexOf(prep) >= r.indexOf(test) || prep.token == test.token {
		r.t.Fatalf("e must run its implementer and then its original tester in separate claims: %v", r.walkedLines())
	}
	branch := claim.TaskBranch(r.key, "e")
	d, head := r.lasts["d"], r.lasts["e"]
	remote, tested := r.repo.Head(r.t, branch), r.inPod(test.dir, "rev-parse", "HEAD")
	if d == "" || prep.branch != branch || test.branch != branch || head != d || remote != d || tested != d {
		r.t.Fatalf("e must prepare and test %s at d's passed head %q: prep on %s pushed %q, origin holds %q, tester on %s read %q",
			branch, d, prep.branch, head, remote, test.branch, tested)
	}
	wantOpener := "agent-of-" + string(prep.token)
	var seen int
	for _, pull := range r.repo.PullRequests() {
		if pull.Head != branch {
			continue
		}
		seen++
		if pull.Base != "main" || pull.OpenedWith != wantOpener {
			r.t.Fatalf("the pull request #%d of e is against %s, opened with %q: want against main, opened by %s", pull.Number, pull.Base, pull.OpenedWith, wantOpener)
		}
	}
	if seen != 1 {
		r.t.Fatalf("GitHub holds %d pull requests on %s, want one opened by %s", seen, branch, wantOpener)
	}
}

// inOnePod fails the test unless the runtime created one pod and every launch went into it, and
// Legion asked the runtime to replace no pod.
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
