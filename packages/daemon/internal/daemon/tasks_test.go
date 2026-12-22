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
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// B's last merge is the control: an issue with no outstanding defect can enter
// verifying then, but not while B is still working.
func TestAFailedCheckOfAnEarlyMergeWaitsWhileAnotherTaskRuns(t *testing.T) {
	for _, outcome := range []string{"still failing", "repair passes", "defect withdrawn", "no defect"} {
		t.Run(outcome, func(t *testing.T) {
			r, d := newEarlyMergeRig(t, "")
			plan := tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer"}}
			artifact := r.startEarlyMergePlan(plan)
			starts := r.takeStarts("a", "b")
			b, _ := taskStepOf(starts["b"].prompt)
			merger, a, retro, retroStep := r.reachEarlyMerge(starts["a"])
			var defect string
			if outcome == "defect withdrawn" {
				defect = r.reportEarlyMergeDefect(merger, a)
			}
			_, merge := r.completeAndPublishEarlyMerge(merger, a)
			r.requireEarlyMerge("a", "b")
			before := r.stepStartsOfGeneration(r.key, 1)
			switch outcome {
			case "still failing", "repair passes":
				r.recordEarlyMergeResult(d, "fail", merge)
				d.awaitCloseWaitDocument(r.key, "the failed check while B runs", doneByChecksCheck)
				r.requireEarlyMerge("a", "b")
				r.awaitEarlyMergeMessage("check-failed", doneByChecksCheck)
				r.requireStoredEarlyFailure(d)
				if after := r.stepStartsOfGeneration(r.key, 1); !slices.Equal(after, before) {
					t.Fatalf("the failed read replaced or ended an attempt: before %v; after %v", before, after)
				}
			case "defect withdrawn":
				plan.order = append(plan.order, "fix")
				plan.steps["fix"] = plan.steps["b"]
				r.document("plan.md", r.planText(plan))
				if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
					t.Fatalf("register_plan adding the defect's repair: %d %s", status, body)
				}
				const reason = "The live response shows the stale value was from the fixture, not the merge."
				status, body := r.d.request(http.MethodPost, "/legion/v1/defects/withdraw", api.DefectWithdrawRequest{
					GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Defect: defect, Reason: reason,
				}, false)
				if status != http.StatusOK {
					t.Fatalf("withdraw the reported defect: %d %s", status, body)
				}
				d.awaitCloseWaitDocument(r.key, "withdrawal before the final merge", reason)
			}
			r.retroOf(retro, retroStep)
			merger.endTurn()
			if outcome == "repair passes" || outcome == "defect withdrawn" {
				if outcome == "repair passes" {
					plan.order = append(plan.order, "fix")
					plan.steps["fix"] = plan.steps["b"]
					r.document("plan.md", r.planText(plan))
					if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
						t.Fatalf("register_plan adding the check's repair: %d %s", status, body)
					}
				}
				fixAgent, fix := r.earlyMergeStep("fix", phase.Implementing)
				repaired := r.finishEarlyMergeTask(fixAgent, fix, nil)
				if outcome == "repair passes" {
					r.recordEarlyMergeResult(d, "pass", repaired)
				}
				r.requireEarlyMerge("fix", "b")
			}
			last := r.finishEarlyMergeTask(starts["b"].agent, b, func(merge string) {
				r.waitPhase(phase.Verifying)
				// Reobserve the same outcome at the last merge: Dispatch can no longer
				// use a result that predates its newly selected merge basis.
				switch outcome {
				case "still failing":
					r.recordEarlyMergeResult(d, "fail", merge)
				case "repair passes":
					r.recordEarlyMergeResult(d, "pass", merge)
				}
			})
			if outcome == "still failing" {
				r.awaitEarlyMergeChange(d, record.DefectKindCheck)
				return
			}
			// Leave an independent check unpassed so verifying is observable even if the
			// original failure no longer stands.
			r.waitPhase(phase.Verifying)
			d.awaitCloseRead(r.key, "the last merge without a live defect", time.Time{}, namesMerge(earlyMergeHoldCheck, last))
			if issue := d.issueRow(r.key); issue.Generation != 1 || issue.NextChange != 0 {
				t.Fatalf("last merge with %s opened another change: %+v", outcome, issue)
			}
		})
	}
}

func TestDefectsReachTheIssueWhileItsEarlyMergeRetroAndAnotherTaskRun(t *testing.T) {
	r, d := newEarlyMergeRig(t, claim.RoleTester)
	plan := tasksPlan{order: []string{"a", "b", "y", "w"}, needs: map[string][]string{"w": {"y"}},
		steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "y": "implementer reviewer", "w": "implementer reviewer"}}
	r.startEarlyMergePlan(plan)
	starts := r.takeStarts("a", "b", "y")
	y := starts["y"].agent
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: y.token, SessionID: y.session, Secret: y.secret, WaitingOn: "the external review window",
		// The API limits a declared wait to 24 hours. A legal long wait still leaves
		// Y waiting and W unable to start when B merges.
		WakeAt: time.Now().Add(23 * time.Hour).UTC().Format(time.RFC3339),
	}, false)
	var waiting api.WaitResponse
	if status != http.StatusOK || json.Unmarshal(body, &waiting) != nil || waiting.Wait == nil || waiting.Wait.Task != "y" {
		t.Fatalf("Y declares a long wait: %d %s", status, body)
	}
	y.endTurn()
	y.waitState(supervise.StateIdle)
	merger, a, retro, retroStep := r.reachEarlyMerge(starts["a"])
	const reported = "The widget's new response drops its units."
	beforeReport := r.stepStartsOfGeneration(r.key, 1)
	retroOpened := r.openEarlyRetro(retro.token)
	id := r.reportEarlyMergeDefect(merger, a)
	if after := r.stepStartsOfGeneration(r.key, 1); !slices.Equal(beforeReport, after) {
		t.Fatalf("the merger's defect changed a running attempt before the merge: before %v; after %v", beforeReport, after)
	}
	number, aMerge := r.completeAndPublishEarlyMerge(merger, a)
	r.requireEarlyMerge("a", "b")
	before := r.stepStartsOfGeneration(r.key, 1)
	preserved := func(what string) {
		t.Helper()
		r.requireEarlyMerge("a", "b")
		if after := r.stepStartsOfGeneration(r.key, 1); !slices.Equal(before, after) {
			t.Fatalf("%s changed an attempt while A's retro and B's implementer were working: before %v; after %v", what, before, after)
		}
		if after := r.openEarlyRetro(retro.token); !after.Equal(retroOpened) {
			t.Fatalf("%s reopened A's retro: opened at %s instead of %s", what, after, retroOpened)
		}
	}
	d.awaitCloseWaitDocument(r.key, "merger's defect while both attempts run", reported)
	r.awaitEarlyMergeMessage("defect-reported", "reported defect "+id+" of")
	preserved("the merger's defect")
	r.recordEarlyMergeResult(d, "fail", aMerge)
	d.awaitCloseWaitDocument(r.key, "Dispatch's fail while both attempts run", reported, doneByChecksCheck)
	r.awaitEarlyMergeMessage("check-failed", doneByChecksCheck)
	r.requireStoredEarlyFailure(d)
	preserved("Dispatch's fail")
	c, opened, look := r.takeEarlyProductionLook()
	check := readProductionCheck(t, r.st.Pool(), r.records, r.key)
	if check.Task != "a" || check.Number != number || check.MergeSHA != aMerge || !check.OpenedAt.Equal(opened) {
		t.Fatalf("the production look checks %+v, want task A's merge %s on pull request #%d", check, aMerge, number)
	}
	const production = "Production returned the previous widgets after the deployment."
	if status, body := r.complete(c, api.HandoffCompleteRequest{
		Summary: production, Verdict: "fail", CheckOpenedAt: &opened, LookID: look,
	}); status != http.StatusOK {
		t.Fatalf("production failure of A: %d %s", status, body)
	}
	c.endTurn()
	d.awaitCloseWaitDocument(r.key, "production failure while both attempts run", reported, doneByChecksCheck, "at merge `"+aMerge+"` is defect")
	r.awaitEarlyMergeMessage("defect-reported", "The production check after the merge of task a reported defect")
	preserved("the production failure")
	r.retroOf(retro, retroStep)
	merger.endTurn()
	b, _ := taskStepOf(starts["b"].prompt)
	bMerge := r.finishEarlyMergeTask(starts["b"].agent, b, nil)
	// Force a fresh read at B's merge before giving Y its news. This still
	// reports the same failed check, not a new reason for a change.
	beforeRead := time.Now()
	r.recordEarlyMergeResult(d, "fail", bMerge)
	d.awaitCloseRead(r.key, "B's merge while Y waits", beforeRead, namesMerge(earlyMergeHoldCheck, bMerge))
	if issue := d.issueRow(r.key); issue.Generation != 1 || issue.NextChange != 0 || issue.Phase == phase.Verifying {
		t.Fatalf("B's merge started verification or another change while Y waits and W needs Y: %+v", issue)
	}
	if rows := r.taskRows(); rows["b"].state != record.TaskDone || rows["w"].state != record.TaskWaiting {
		t.Fatalf("after B's merge, want B done and W waiting for Y; tasks = %+v", rows)
	}
	var waitID string
	if err := r.st.Pool().QueryRow(t.Context(), `select declared_wait->>'id' from step_starts
		where issue = $1 and generation = 1 and task = 'y' and declared_wait is not null and not (declared_wait ? 'endedAt')`,
		r.key).Scan(&waitID); err != nil || waitID != waiting.Wait.ID {
		t.Fatalf("B's merge left Y's standing wait %q, %v; want %q", waitID, err, waiting.Wait.ID)
	}
	y.waitState(supervise.StateIdle)
	status, body = r.d.request(http.MethodPost, "/legion/v1/claims/wait-news", api.WaitNewsRequest{
		ClaimToken: y.token, SessionID: y.session, Secret: y.secret, WaitID: waiting.Wait.ID,
	}, false)
	var ended api.WaitNewsResponse
	if status != http.StatusOK || json.Unmarshal(body, &ended) != nil || !ended.Ended {
		t.Fatalf("the news that ends Y's wait: %d %s", status, body)
	}
	y.ownTurn()
	yStep, _ := taskStepOf(starts["y"].prompt)
	r.finishEarlyMergeTask(y, yStep, nil)
	w, wStep := r.earlyMergeStep("w", phase.Implementing)
	wMerger, wMerge := r.prepareEarlyMergeTask(w, wStep)
	// The next change waits for the merger's completion. Keep it owed until the
	// daemon has read the failure at W's merge rather than the initial no_result.
	_, last := r.publishTaskMerge(wMerge)
	r.waitPhase(phase.Verifying)
	initial := d.awaitCloseRead(r.key, "W's final merge before recording its result", time.Time{}, noResultAtMerge(doneByChecksCheck, last))
	if issue := d.issueRow(r.key); issue.Generation != 1 || issue.NextChange != 0 || !issue.MergerCompletionOwed {
		t.Fatalf("after W's merge, want generation 1 waiting for the merger's completion, with no next change: %+v", issue)
	}
	result := r.recordEarlyMergeResult(d, "fail", last)
	d.awaitCloseRead(r.key, "the failed result at W's final merge", initial.readAt, func(read doneByChecksRead) error {
		block, held := read.check(doneByChecksCheck)
		if !held || mainMergeCommit(block) != last || block.PassStands.Answer != dispatch.PassStandsNo ||
			block.PassStands.Reason != dispatch.PassStandsReasonFail || !slices.Contains(block.PassStands.Results, result) {
			return fmt.Errorf("%s = %+v, want result %s deciding no/fail at %s", doneByChecksCheck, block.PassStands, result, last)
		}
		return namesMerge(earlyMergeHoldCheck, last)(read)
	})
	r.completeEarlyMerger(wMerger, wMerge)
	wMerger.endTurn()
	r.awaitEarlyMergeChange(d, record.DefectKindDefect, record.DefectKindCheck, record.DefectKindProduction)
}

const earlyMergeHoldCheck = "v-unobserved"

func newEarlyMergeRig(t *testing.T, production claim.Role) (*tasksRig, *doneByChecksRig) {
	t.Helper()
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	r := newTasksPodRig(t, &proof, false)
	app := newRigGitHubCore(t, "")
	appRoutes := http.NewServeMux()
	app.registerRoutes(appRoutes, "/repos/"+liveRepo)
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		switch {
		case strings.HasPrefix(req.URL.Path, "/app/"), req.URL.Path == "/installation/repositories",
			req.URL.Path == "/repos/"+liveRepo+"/installation":
			appRoutes.ServeHTTP(w, req)
		case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/repos/"+liveRepo+"/commits/"):
			ref := strings.TrimPrefix(req.URL.Path, "/repos/"+liveRepo+"/commits/")
			sha, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
			if err != nil {
				app.write(w, http.StatusUnprocessableEntity, map[string]string{"message": "No commit found for SHA: " + ref})
				return
			}
			app.write(w, http.StatusOK, map[string]string{"sha": strings.TrimSpace(sha)})
		default:
			r.serveGitHub(w, req)
		}
	}})
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: github})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, scratch, 1, config.Project{ProductionCheck: production}, nil)
	r.person(http.MethodPut, "/api/v1/settings/delivery", map[string]any{
		"deploy_repo": liveRepo, "deploy_workflow_path": ".github/workflows/deploy.yaml", "production_job_names": []string{"deploy"},
		"pr_checks_workflow_path": ".github/workflows/ci.yaml", "population_authors": []string{stepRecordsPerson},
	}, http.StatusOK, nil)
	r.document("verification.md", doneByChecksVerification+
		"\n:::check{#"+earlyMergeHoldCheck+` surface="cli" when="after_merge" run="go test ./internal/other/"}`+
		"\nThe other endpoint's response is correct.\n:::\n")
	r.boot()
	r.registerArchitects()
	owner := r.worker(claim.RoleArchitect)
	owner.walksSteps.Store(true)
	owner.turnsAtArrival.Store(true)
	r.keepSessionFile(r.key, owner.session)
	return r, &doneByChecksRig{stepRecordsRig: r.stepRecordsRig}
}

func (r *tasksRig) startEarlyMergePlan(plan tasksPlan) string {
	r.t.Helper()
	text := r.planText(plan)
	if _, ok := plan.steps["y"]; ok {
		text = strings.Replace(text, ":::plan_task{#y ", `:::plan_task{#y merges="true" `, 1)
	}
	artifact := r.document("plan.md", text)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		r.t.Fatalf("register_plan with independent merging tasks: %d %s", status, body)
	}
	r.openGate(phase.Implementing)
	return artifact
}

func (r *tasksRig) earlyMergeStep(task string, at phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere(task+" at "+string(at), func(s taskStep) bool {
		return s.task == task && s.phase == string(at)
	})
}

func (r *tasksRig) reachEarlyMerge(start takenPrompt) (*stepClaimant, taskStep, *stepClaimant, taskStep) {
	r.t.Helper()
	step, _ := taskStepOf(start.prompt)
	r.implement(start.agent, step)
	reviewer, review := r.earlyMergeStep(step.task, phase.Reviewing)
	r.review(reviewer, review)
	retro, rating := r.earlyMergeStep(step.task, phase.Retro)
	merger, merge := r.earlyMergeStep(step.task, phase.Merging)
	return merger, merge, retro, rating
}

func (r *tasksRig) completeAndPublishEarlyMerge(merger *stepClaimant, step taskStep) (int, string) {
	r.t.Helper()
	r.completeEarlyMerger(merger, step)
	return r.publishTaskMerge(step)
}

func (r *tasksRig) completeEarlyMerger(merger *stepClaimant, step taskStep) {
	r.t.Helper()
	if status, body := r.complete(merger, api.HandoffCompleteRequest{
		Summary: "merging task " + step.task, Commit: r.repo.Head(r.t, step.branch),
	}); status != http.StatusOK {
		r.t.Fatalf("the merger's completion for task %s: %d %s", step.task, status, body)
	}
}

func (r *tasksRig) prepareEarlyMergeTask(c *stepClaimant, step taskStep) (*stepClaimant, taskStep) {
	r.t.Helper()
	r.implement(c, step)
	reviewer, review := r.earlyMergeStep(step.task, phase.Reviewing)
	r.review(reviewer, review)
	retro, rating := r.earlyMergeStep(step.task, phase.Retro)
	r.retroOf(retro, rating)
	return r.earlyMergeStep(step.task, phase.Merging)
}

func (r *tasksRig) finishEarlyMergeTask(c *stepClaimant, step taskStep, afterMerge func(string)) string {
	r.t.Helper()
	merger, merge := r.prepareEarlyMergeTask(c, step)
	_, sha := r.completeAndPublishEarlyMerge(merger, merge)
	if afterMerge != nil {
		afterMerge(sha)
	}
	merger.endTurn()
	return sha
}

func (r *tasksRig) requireEarlyMerge(merged, working string) {
	r.t.Helper()
	state := r.d.state().Issues[r.key]
	tasks := r.taskRows()
	if state.Generation != 1 || state.Phase == phase.Verifying || state.Phase == phase.Done || tasks[merged].state != record.TaskDone ||
		tasks[working].state != record.TaskRunning || !tasks[working].open {
		r.t.Fatalf("after %s merged, want generation 1 not verifying, %s done, and %s's attempt still open; issue = %s, tasks = %+v",
			merged, merged, working, stateOf(state), tasks)
	}
}

func (r *tasksRig) openEarlyRetro(agent claim.Token) time.Time {
	r.t.Helper()
	var opened time.Time
	if err := r.st.Pool().QueryRow(r.t.Context(), `select opened_at from task_retros
		where issue = $1 and generation = 1 and task = 'a' and agent = $2 and ended_at is null`, r.key, agent).Scan(&opened); err != nil {
		r.t.Fatalf("A's original retro is not open: %v", err)
	}
	return opened
}

func (r *tasksRig) requireStoredEarlyFailure(d *doneByChecksRig) {
	r.t.Helper()
	checks := d.storedWait(r.key).Checks
	if !slices.ContainsFunc(checks, func(c record.WaitCheck) bool {
		return c.ID == doneByChecksCheck && c.Answer == dispatch.PassStandsNo && c.Reason == dispatch.PassStandsReasonFail
	}) {
		r.t.Fatalf("the stored wait does not show the failed check while B works: %+v", checks)
	}
}

func (r *tasksRig) recordEarlyMergeResult(d *doneByChecksRig, verdict, commit string) string {
	r.t.Helper()
	var answer struct {
		Result struct{ ID string } `json:"result"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"check": doneByChecksCheck, "verdict": verdict, "commit": commit, "surface": "cli",
		"run": "go test ./internal/widgets/", "observed": "the widgets reported " + verdict,
		"negative_control": "a widget built broken fails go test ./internal/widgets/",
	}, http.StatusCreated, &answer)
	if answer.Result.ID == "" {
		r.t.Fatal("Dispatch gave the recorded result no ID")
	}
	d.awaitResultFact(answer.Result.ID)
	want := map[string]string{"fail": "no", "pass": "yes"}[verdict]
	id := answer.Result.ID
	d.awaitAnswer("the "+verdict+" at "+commit, func(answer doneByChecksAnswer) error {
		if answer.PassStands.Answer != want || !slices.Contains(answer.PassStands.Results, id) {
			return fmt.Errorf("Dispatch did not compute %s from the recorded result", want)
		}
		return nil
	})
	return id
}

func (r *tasksRig) reportEarlyMergeDefect(merger *stepClaimant, step taskStep) string {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/defects/report", api.DefectReportRequest{
		GrantID: merger.grant(), Issue: r.key, Defect: "The widget's new response drops its units.",
		Head: r.repo.Head(r.t, step.branch),
	}, false)
	var answer api.DefectReportResponse
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || answer.State != "recorded" || answer.Defect == "" {
		r.t.Fatalf("task %s's merger reports a defect: %d %s", step.task, status, body)
	}
	return answer.Defect
}

func (r *tasksRig) awaitEarlyMergeMessage(kind, text string) {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, text+" in one message to the owner", func() bool {
		matches := 0
		for _, message := range r.architectNotices(r.key, kind) {
			if strings.Contains(message.Payload, text) {
				matches++
			}
		}
		if matches > 1 {
			r.t.Fatalf("%s reached the owner in %d messages, want one", text, matches)
		}
		return matches == 1
	})
}

func (r *tasksRig) takeEarlyProductionLook() (*stepClaimant, time.Time, string) {
	r.t.Helper()
	for {
		c, prompt := r.nextPrompt("A's production look")
		opened, err := checkOpenedAt(prompt.Message)
		if err != nil {
			r.passOver(c, prompt)
			continue
		}
		look, err := lookIDOf(prompt.Message)
		if err != nil {
			r.t.Fatal(err)
		}
		if before, begun := c.begunAt(prompt); begun {
			c.awaitTurn(prompt, before)
		} else {
			c.startTurn(prompt)
		}
		return c, opened, look
	}
}

func (r *tasksRig) awaitEarlyMergeChange(d *doneByChecksRig, kinds ...record.DefectKind) {
	r.t.Helper()
	d.awaitIssue(r.key, "the next change after the final merge", func(state api.Issue) error {
		if state.Generation != 2 {
			return fmt.Errorf("generation = %d, want 2", state.Generation)
		}
		return nil
	})
	rows, err := r.st.Pool().Query(r.t.Context(), `select kind from defects where issue = $1 and carried_by = 2 order by kind`, r.key)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var got []record.DefectKind
	for rows.Next() {
		var kind record.DefectKind
		if err := rows.Scan(&kind); err != nil {
			r.t.Fatal(err)
		}
		got = append(got, kind)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(kinds)
	if !slices.Equal(got, kinds) {
		r.t.Fatalf("the next change carries defect kinds %v, want %v", got, kinds)
	}
}
