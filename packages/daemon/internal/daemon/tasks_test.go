// The whole-daemon tests of the spec's example plan: tasks a and b
// run `implementer reviewer` with no key, c needs b, d needs a and c, c and d run
// `implementer:cd reviewer:r`, and e, which needs d, runs `tester` alone, so e is the task that
// merges. Each test boots the daemon under the Kubernetes runtime's fake with a real git
// repository behind the fake GitHub, has the issue's owner give the plan through register_plan,
// and walks it to its merge (tasksRig, tasks_rig_test.go), then holds what the walk saw to its
// check's words.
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

// Check p9-parallel (v-parallel). A and B both run before either passes its own steps, in two
// working copies. C starts after B passes its own steps or is done; D does so after A and C.
// D starts with A's and C's final commits as ancestors. E starts after D passes its own steps,
// before E's external attestation can finish D. Its head contains every task's final commit.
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
// in two directories: the working copies of legion/<KEY>.a and legion/<KEY>.b.
// The last commits of a and of c are ancestors of the commit that the working copy
// of d started at, and the last commit of each other task is an ancestor of the start of e. Each
// launch is in the one pod of the issue. E reads the joined tree, and Legion opens the pull request
// of e (plan row 2).
//
// Its controls: the join of a task's needs merging its first need alone, under which the start of
// d lacks the last commit of c (startsFrom of d fails); and `legion working-copy` naming no branch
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
	if a, want := r.told["a"], r.copyFor(claim.TaskBranch(r.key, "a")); a != want {
		t.Fatalf("task a was told the working copy %+v, want its own, %+v", a, want)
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

func TestTaskNamesStandWhenTheArchitectAddsTasks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		first, next []string
		openA       bool
	}{
		{name: "a before b", first: []string{"a"}, next: []string{"b"}},
		{name: "b before a", first: []string{"b"}, next: []string{"a"}},
		{name: "c starts while a has an open pull request", first: []string{"a", "b"}, next: []string{"c"}, openA: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			planFor := func(ids []string) string {
				p := tasksPlan{order: append(slices.Clone(ids), "integrate"),
					needs: map[string][]string{"integrate": ids}, steps: map[string]string{"integrate": "tester reviewer"}}
				for _, id := range ids {
					p.steps[id] = "implementer:" + id + " reviewer"
				}
				return r.planText(p)
			}
			ids := append(slices.Clone(tc.first), tc.next...)
			expected := make(map[string]string, len(ids))
			for _, id := range ids {
				expected[id] = "legion/" + r.key + "." + id
			}
			artifact := r.document("plan.md", planFor(tc.first))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("register plan version 1: %d %s", status, body)
			}
			r.openGate(phase.Implementing)
			initial := r.takeStarts(tc.first...)
			var opened int
			var branch, head string
			if tc.openA {
				step, _ := taskStepOf(initial["a"].prompt)
				r.implement(initial["a"].agent, step)
				branch, opened = step.branch, r.openPullOf(step.branch)
				if opened == 0 {
					t.Fatalf("no pull request was open on task a's branch %s before adding c", branch)
				}
				head = r.repo.Head(t, branch)
			}
			var written struct {
				Version struct {
					Number int `json:"number"`
				} `json:"version"`
			}
			r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts",
				map[string]string{"name": "plan.md", "content": planFor(ids)}, http.StatusCreated, &written)
			if written.Version.Number != 2 {
				t.Fatalf("updated plan has version %d, want 2", written.Version.Number)
			}
			if status, body := r.registerPlan(artifact, written.Version.Number); status != http.StatusOK {
				t.Fatalf("register plan version 2: %d %s", status, body)
			}
			r.takeStarts(tc.next...)
			for _, id := range ids {
				if got := r.told[id].branch; got != expected[id] {
					t.Errorf("task %s was started on %s, want %s", id, got, expected[id])
				}
				var recorded string
				err := r.st.Pool().QueryRow(t.Context(), `select p.branch from plan_tasks p join issues i
					on p.issue = i.key and p.generation = i.generation where i.key = $1 and p.task = $2`,
					r.key, id).Scan(&recorded)
				if err != nil || recorded != expected[id] {
					t.Errorf("task %s branch after the new version = (%s, %v), want %s", id, recorded, err, expected[id])
				}
			}
			if tc.openA && (r.openPullOf(branch) != opened || r.repo.Head(t, branch) != head) {
				t.Errorf("adding c changed pull request #%d or moved a's branch %s", opened, branch)
			}
		})
	}
}

// Check p9-copy-and-join (v-copy-and-join), its second test (plan row 3). Tasks a and c each change
// the one line of x.txt that main holds, so GitHub refuses the merge of c into the join branch of
// d. The task of the first step of d tells its agent how to repair the join. The join branch then
// holds the last commits of a and of c, and x.txt with both lines and no conflict marker, and the
// own work of d starts from it. Task E reads the joined tree, and Legion opens the pull request of
// E. The log of creates of the Kubernetes fake holds one pod.
//
// Its control: joinToRepair in package workflow answering nothing, under which d's agent repairs
// nothing and the join branch of d lacks the last commit of c.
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

// The retro of task e, which merges and has no implementation step, is its owner's
// (the spec, "The retro and the merge": where the task has no implementation step, the owner of
// the task does it). The example plan runs to
// its merge: the pass of e's test starts e's merger and gives e's retro beside it (workflow's
// giveRetroBesideMerge), the retro's task goes to the claim of the issue's own architect, which
// completes it with a rating of the plan, the daemon takes that completion (retroOf holds it to
// 200), and the issue goes on to its merge and reaches done. The daemon promises no order between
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

// startsFrom fails the test unless the commit the working copy of task started at has the last
// commit each of from pushed as an ancestor.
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

// The first step and the commit the implementer pushed must refer to the same task checkout.
func (r *tasksRig) committedInItsCopy(task string) {
	r.t.Helper()
	want := r.copyFor(claim.TaskBranch(r.key, task))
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

// legionOpensThePullRequestOf fails the test unless the pull request of task, which no step of it
// implements, was opened against main by Legion, with the token of its App, and by no agent.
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
