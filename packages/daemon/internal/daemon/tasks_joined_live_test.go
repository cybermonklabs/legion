//go:build e2e

// The joined case of tasks.sh's proof (check v-owner-example of dispatch://INFRA-4113): the owner
// of an issue gives Legion a plan of three tasks, a and b each `implementer` and c, which needs
// both, `tester reviewer`. a and b run at one time in two directories of the issue's one pod; once
// their own steps pass, c starts on the join of their final commits; c's tester fails a and passes
// b, and a alone returns, in its implementation session, with the report; deliveries of an earlier
// attempt and approvals of an earlier head change nothing; once a's fix passes, c's tester runs
// again in its own session at a head that holds a's fix and b's final commit, its reviewer starts
// only after that pass and approves that head, and c's owner-held retro and its merger start at
// it. The daemon is stopped and booted again on the same store at four points of the walk, and each
// keeps every task's place and every count of starts. Beside it, an issue of one task that the
// release before left in reviewing (the fixture of TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy,
// seedLeftIssueRig) goes on to done with its steps, claims, branch, working copy and sessions.
//
// The case runs on a run of its own (newJoinedRun), not as a fifth issue of the four issues' run:
// the old issue's rows are written in the columns of the release before, on a store that holds that
// release's schema, before this release's migrations run, and the four issues' store is migrated
// when the proof opens it. Its daemon boots on the script's broker and the same Dispatch once the
// four issues' daemon has stopped, or before it boots (TestTasksLive), so the broker serves one
// daemon at a time: both rigs answer GitHub's envelopes of one repository by pull request number.
//
// Three checks of the scenario need INFRA-6539's attestation predicate, which this tree does not
// hold, and are not run here: joined-merge-gated, joined-post-fix-unattested and joined-merge-ready,
// with their controls joined-own-pass-is-attested, joined-old-pass-attests and joined-merge-never.
// The comments of joinedCase and of each check body name where each goes and what it will call.
package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// joinedTitle is the title of the joined case's issue, which shares no word that counts with the old
// issue's (releaseTitle): Dispatch refuses a near copy of an open issue's title.
const joinedTitle = "Joined work of two implementers"

// joinedPlan is the plan of check v-owner-example: a and b each `implementer`, needing nothing, and
// c, which needs both, `tester reviewer`, in that order.
var joinedPlan = tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
	steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester reviewer"}}

// joinedFailure is what c's tester's first run finds wrong with a's work, which a's step again must
// tell its agent.
const joinedFailure = "a.txt holds no fix for the joined test"

// joinedReport is the report of c's tester's first run: it fails a and passes b. The completion's
// contract names no verdict of each task a tester attests (api.HandoffCompleteRequest), so the run
// fails with this report and names no step to return to.
const joinedReport = "task a fails: " + joinedFailure + "; task b passes: b.txt holds its work"

// joinedRun is the joined case's run: the tasks rig over the old issue the release before left
// (left) and the joined issue, and what its walk saw that a later check judges.
type joinedRun struct {
	*liveTasksRun
	left *leftIssueRig
	// joined and old are the keys of the joined issue and of the issue the release before left.
	joined, old string
	// root is the checkout the run builds from, whose commit the old issue's check names.
	root string
	// boots is how many boots of the run's daemon the record holds (waitBoots).
	boots int
	// points is each restart of the daemon and what the joined issue held across it.
	points []restartPoint
	// starts is a's and b's first steps, each taken by its own agent.
	starts map[string]takenPrompt
	// finalA and finalB are the final implementation commits of a and b at their own passes, and
	// fixA a's commit once its fix passed.
	finalA, finalB, fixA string
	// tester and testStep are c's tester and the first step it was given; firstJoined the head its
	// working copy stood at then, c's first joined head; firstTest the completion of that run.
	tester      *stepClaimant
	testStep    taskStep
	firstJoined string
	firstTest   api.HandoffCompleteRequest
	// pull is the number of c's pull request, which Legion opens for c's joined work.
	pull int
	// fixAgent and fixStep are a's implementer and the step it was given again.
	fixAgent *stepClaimant
	fixStep  taskStep
	// stale is what each earlier delivery sent while a's fix was pending was answered and moved.
	stale []string
	// retester is the claimant that c's tester's step went to again, and passing the head that run passed.
	retester *stepClaimant
	passing  string
	// reviewed is the head c's reviewer approved, and reviewedAt how many calls the runtime held
	// once the reviewer completed.
	reviewed   string
	reviewedAt int
	// merger and mergeStep are c's merge, held where it was given before c's retro.
	merger    *stepClaimant
	mergeStep taskStep
}

// restartPoint is one restart of the daemon (restartAt): where in the walk, and what the joined issue
// held before it and once the boot replayed (standing).
type restartPoint struct {
	at, before, after string
}

// joinedCase boots the joined case's run (newJoinedRun) and runs its checks in the order the check
// lists them, then stops its daemon. The three checks of the attestation predicate join it in a
// later phase, in their places between joined-stale-rejected and joined-retro-start; each prints
// nothing here.
func (l *tasksLive) joinedCase() {
	l.test.Helper()
	j := l.newJoinedRun()
	l.announceOnce(j.liveTasksRun)
	schema := releaseBeforeSchema(j.t)
	j.note("Dispatch %s, project %s whose default repository is %s: the joined issue %s and the old issue %s, which the release before left in reviewing on a store at migration %d (%s), migrated to this release's schema before the boot; daemon at dispatch_url %s",
		l.dispatch.base, j.cfg.Project, liveRepo, j.joined, j.old, schema.Version, schema.Name, j.cfg.DispatchURL)
	j.check("joined-concurrent", j.concurrent)
	j.check("joined-start-after-own-pass", j.startAfterOwnPass)
	j.check("joined-initial-ancestry", j.initialAncestry)
	j.check("joined-only-a-returned", j.onlyAReturned)
	j.check("joined-fix-ancestry", j.fixAncestry)
	j.check("joined-tester-session", j.testerSession)
	j.check("joined-review-sequence", j.reviewSequence)
	j.check("joined-stale-rejected", j.staleRejected)
	// joined-merge-gated goes here, with INFRA-6539's attestation predicate: it judges what the walk
	// recorded at two points. Once a's and b's own steps passed (startAfterOwnPass), the direct call
	// of the production attestation-validity predicate that merge readiness uses, for a's current
	// implementation commit with its own-step pass and no attestation, which must answer false; and
	// once a's fix passed and before c's corrected test passed (fixAncestry), the production
	// merge-readiness gate on c's task, which must refuse because the earlier join lacks a's fix.
	// Its control joined-own-pass-is-attested is a tasks.sh edit of that predicate's
	// missing-attestation rule alone.
	//
	// joined-post-fix-unattested goes here: an isolated fixture of the same predicate, one
	// otherwise-valid passing certificate at c's first joined head (firstJoined), which must qualify
	// a's pre-fix commit (finalA) and must not qualify a's fixed commit (fixA), every other
	// certificate, task, claim, attempt and verdict condition unchanged. Its control
	// joined-old-pass-attests is a tasks.sh edit of that predicate's head-containment condition.
	//
	// joined-merge-ready goes here: once c's reviewer approved the corrected joined head
	// (reviewSequence), the production gate must admit the merge at that head, with a's fixed
	// commit attested by c's tester and reviewer there, b's earlier tester pass kept at a head
	// holding b's final commit and b's reviewer pass at the corrected head, and c's own tester and
	// reviewer steps passed there. Its control joined-merge-never keeps that gate closed.
	j.check("joined-retro-start", j.retroStart)
	j.check("joined-merger-start", j.mergerStart)
	j.check("joined-restart-replay", j.restartReplay)
	j.check("joined-old-one-task", j.oldOneTask)
	j.d.stop()
}

// newJoinedRun is the joined case's run: the store the release before leaves, seeded with the old
// issue (seedLeftIssueRig, leftInReviewing) and migrated, in a project of its own on the proof's
// Dispatch and broker, on ports and a state directory of its own; the joined issue then created in
// Dispatch and seeded at admitted (seedAdmitted); the daemon booted over the rig's pod (boot); the
// old issue's reviewer and architect met in the sessions the release before recorded (meet), and
// the joined issue's architect, its owner, registered as the four issues' run registers each
// issue's. For the control joined-first-need-only the fake GitHub drops the merge of b's branch into
// c's join branch (dropsMerge).
func (l *tasksLive) newJoinedRun() *joinedRun {
	t := l.test
	t.Helper()
	proof := l.proof
	rebindHeldPorts(t, &proof.cfg)
	proof.cfg.StateDir = shortTempDir(t)
	left := seedLeftIssueRig(t, proof, l.dispatch, leftInReviewing)
	r := left.tasksRig
	old := r.key
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": joinedTitle,
		"spec": "The issue's change, as its owner states it.\n"}, http.StatusCreated, &created)
	if created.PrimaryArtifactID == "" {
		t.Fatalf("Dispatch created %s with no primary document", created.Key)
	}
	issue := created.createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "in_progress", "labels": []string{"legion"}}, http.StatusOK, &issue)
	r.specs[issue.Key] = created.PrimaryArtifactID
	r.issues = append(r.issues, walkIssue{key: issue.Key, title: joinedTitle})
	r.on(issue.Key)
	r.seedAdmitted(issue.Rank, issue.LastSeq)
	if l.runsControl == "joined-first-need-only" {
		join, need := claim.TaskBranch(issue.Key, "c")+claim.JoinBranchSuffix, claim.TaskBranch(issue.Key, "b")
		r.dropsMerge = func(base, head string) bool { return base == join && head == need }
	}
	r.boot()
	r.on(old)
	left.meet(claim.RoleReviewer)
	left.meet(claim.RoleArchitect)
	r.on(issue.Key)
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(issue.Key, architect.session)
	j := &joinedRun{left: left, joined: issue.Key, old: old, root: l.root, boots: 1,
		liveTasksRun: &liveTasksRun{tasksRig: r, variable: tasksControlEnv, controls: tasksControls, control: l.runsControl,
			played: map[string]map[claim.Token]bool{}}}
	if l.runsControl == "joined-first-need-only" {
		j.note("control joined-first-need-only: the fake GitHub answers the merge of %s into %s as one that branch holds already, merging nothing",
			claim.TaskBranch(issue.Key, "b"), claim.TaskBranch(issue.Key, "c")+claim.JoinBranchSuffix)
	}
	j.startWalk(issue.Key, false)
	return j
}

// concurrent is the check joined-concurrent: the joined plan given and the gate opened, a and b both
// run, each step out of the wait for its join and neither waiting for its agent; their first steps
// are taken by two agents, both in a turn at one time, neither task done, in two directories; and
// every launch of the issue went into its one pod, with no other pod asked for (onePodOf).
func (j *joinedRun) concurrent() {
	j.t.Helper()
	j.givePlanText(j.controlled("joined-shared-agent", j.planText(joinedPlan),
		`{#a steps="implementer"}`, `{#a steps="implementer:k"}`, `{#b steps="implementer"}`, `{#b steps="implementer:k"}`))
	j.tasksNow("once its plan was given")
	j.openGate(phase.Implementing)
	tasks := j.waitTasks("a and b running, each step out of the wait for its join,", func(tasks map[string]liveTask) bool {
		for _, task := range []string{"a", "b"} {
			if tasks[task].state != string(record.TaskRunning) || tasks[task].wait == string(record.StepWaitJoin) {
				return false
			}
		}
		return true
	})
	j.tasksNow("once a's and b's steps left the wait for their joins")
	for _, task := range []string{"a", "b"} {
		if tasks[task].wait == string(record.StepWaitAgent) {
			j.t.Fatalf("task %s of %s runs with its step waiting for its agent, which works the other task's step (implementers launched %v, step starts %v): want a and b both running before either completes, each with an agent of its own",
				task, j.key, j.roleLaunches(claim.RoleImplementer), j.stepStarts())
		}
	}
	j.starts = j.takeStartsOf("a", "b")
	tasks = j.tasksNow("once the first steps of a and b were both taken")
	for _, task := range []string{"a", "b"} {
		agent := j.starts[task].agent
		if tasks[task].state != string(record.TaskRunning) {
			j.t.Fatalf("task %s of %s stands %s once its first step was taken, want running", task, j.key, tasks[task].state)
		}
		if state := j.d.claim(agent.token).State; state != string(supervise.StateWorking) {
			j.t.Fatalf("%s, which took task %s's first step, is %s, want working: a's and b's agents each in a turn at one time, before either completes", agent.token, task, state)
		}
	}
	a, b := j.told["a"], j.told["b"]
	if a.dir == "" || b.dir == "" || a.dir == b.dir {
		j.t.Fatalf("the first steps of a and b were told the working copies %+v and %+v, want two directories", a, b)
	}
	if j.starts["a"].agent.token == j.starts["b"].agent.token {
		j.t.Fatalf("a's and b's first steps were both given to %s, want two agents", j.starts["a"].agent.token)
	}
	launches, creates := j.podLaunches()
	j.onePodOf(j.key, launches, creates, j.rt.Calls())
	j.note("a and b run at one time, neither done: a's agent %s in its turn in %s on %s, b's agent %s in its turn in %s on %s",
		j.starts["a"].agent.token, a.dir, a.branch, j.starts["b"].agent.token, b.dir, b.branch)
}

// startAfterOwnPass is the check joined-start-after-own-pass: the daemon restarted while a and b
// both run (restartAt), each implementer commits its work, pushes it and passes its own step; the
// walk then drains the daemon's work (drainUntil) until c's first step is given. a and b must
// not stand done or at their merge, no merger may have started, and c's first step, its tester's,
// must have been given.
func (j *joinedRun) startAfterOwnPass() {
	j.t.Helper()
	j.restartAt("while a and b both run")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(j.starts[task].prompt)
		j.workStep(j.starts[task].agent, step)
	}
	j.finalA, j.finalB = j.lasts["a"], j.lasts["b"]
	j.note("a's implementer passed its own step at %s and b's at %s", j.finalA, j.finalB)
	// joined-merge-gated's direct assertion (phase 2) is made here: with a's own-step pass and no
	// attestation, the production attestation-validity predicate for a's current implementation
	// commit (finalA) must answer false.
	c, step, given := j.drainUntil("the first step of task c", func(s taskStep) bool { return s.task == "c" && s.place == 1 })
	tasks := j.tasksNow("once a's and b's own steps passed and the walk drained the daemon's work")
	var wrong []string
	for _, task := range []string{"a", "b"} {
		switch at := tasks[task]; {
		case at.state == string(record.TaskDone):
			wrong = append(wrong, fmt.Sprintf("task %s stands done at the pass of its own step, before any step of c attests its work", task))
		case at.kind == string(record.PlaceMerge):
			wrong = append(wrong, fmt.Sprintf("task %s stands at its merge", task))
		}
	}
	if merges := j.roleLaunches(claim.RoleMerger); len(merges) > 0 {
		wrong = append(wrong, fmt.Sprintf("the daemon launched the merger %v", merges))
	}
	switch {
	case !given:
		wrong = append(wrong, fmt.Sprintf("c's first step was not given once the daemon had no more work for the issue: c stands %+v with %d step starts",
			tasks["c"], j.startsOf("c")))
	case step.phase != string(phase.Testing):
		wrong = append(wrong, fmt.Sprintf("c's first step is a %s step, want its tester's", step.phase))
	}
	if len(wrong) > 0 {
		j.t.Fatalf("once a's and b's own steps passed on %s: %s; want a and b neither done nor merge-ready and c started", j.key, strings.Join(wrong, "; "))
	}
	j.tester, j.testStep = c, step
	j.note("a and b stand %s and %s, neither done nor at its merge, and c's tester %s was given c's first step on %s in %s",
		tasks["a"].state, tasks["b"].state, c.token, step.branch, step.dir)
}

// initialAncestry is the check joined-initial-ancestry: the head c's tester's working copy stands at
// on its first step, brought up to c's branch as GitHub holds it (copyAt), is c's first joined
// head, and a's and b's final implementation commits are each an ancestor of it.
func (j *joinedRun) initialAncestry() {
	j.t.Helper()
	head := j.copyAt(j.testStep, "")
	if j.finalA == "" || j.finalB == "" || head == "" {
		j.nothingRead("a's final commit %q, b's %q and c's first joined head %q: the walk recorded no such commit", j.finalA, j.finalB, head)
	}
	j.firstJoined = head
	for _, need := range []struct{ task, last string }{{"a", j.finalA}, {"b", j.finalB}} {
		if !j.ancestor(need.last, head) {
			j.t.Fatalf("c's first joined head %s, where its tester's working copy %s on %s stands, does not hold %s's final implementation commit %s",
				head, j.testStep.dir, j.testStep.branch, need.task, need.last)
		}
	}
	made, _ := j.copyOf(j.testStep.branch)
	j.note("c's first joined head %s holds a's final commit %s and b's %s (GitHub holds %s at %s; the adoption made c's working copy at %s)",
		head, j.finalA, j.finalB, j.testStep.branch, j.repo.Head(j.t, j.testStep.branch), made.start)
}

// onlyAReturned is the check joined-only-a-returned: c's tester fails a and passes b (failTest), the
// daemon restarts (restartAt), and the walk drains the daemon's work until an implementer's step is
// given. That step must be a's, given to the claim of a's implementation in its session, telling
// the tester's report; b keeps its place, its pass and its count of starts.
func (j *joinedRun) onlyAReturned() {
	j.t.Helper()
	before := j.tasks()["b"]
	bStarts, bRuns := j.placeStarts("b", string(record.PlaceStep), 1), j.startsLinesOf("b")
	j.firstTest = j.failTest(j.tester, j.testStep)
	j.note("c's tester failed a and passed b at %s: %q", j.firstJoined, joinedReport)
	j.restartAt("after c's failure")
	c, step, given := j.drainUntil("an implementer's step again", func(s taskStep) bool { return s.phase == string(phase.Implementing) })
	tasks := j.tasksNow("once c's tester failed a and passed b and the walk drained the daemon's work")
	a := j.starts["a"].agent
	var wrong []string
	switch {
	case !given:
		wrong = append(wrong, fmt.Sprintf("no implementer's step was given once the daemon had no more work for the issue, so a did not return (a stands %+v, c %+v)", tasks["a"], tasks["c"]))
	case step.task != "a":
		wrong = append(wrong, fmt.Sprintf("task %s's implementer was given its step again, by %s, want a's alone", step.task, c.token))
	default:
		if c.token != a.token {
			wrong = append(wrong, fmt.Sprintf("a's step was given to %s, want %s, the claim of a's implementation", c.token, a.token))
		}
		if held := j.d.claim(c.token).Session; c.session != a.session || held != a.session {
			wrong = append(wrong, fmt.Sprintf("a's step went to the session %s (the daemon holds %s), want a's implementation session %s", c.session, held, a.session))
		}
		if !strings.Contains(step.text, joinedFailure) {
			wrong = append(wrong, fmt.Sprintf("a's step does not tell the tester's report %q: %q", joinedFailure, step.text))
		}
	}
	if starts := j.placeStarts("b", string(record.PlaceStep), 1); starts != bStarts {
		wrong = append(wrong, fmt.Sprintf("b has %d step starts, want %d: b keeps its pass", starts, bStarts))
	}
	if runs := j.startsLinesOf("b"); !slices.Equal(runs, bRuns) {
		wrong = append(wrong, fmt.Sprintf("b's runs read %v, want %v as they stood with its pass", runs, bRuns))
	}
	if after := tasks["b"]; after.state != before.state || after.kind != before.kind || after.position != before.position {
		wrong = append(wrong, fmt.Sprintf("b stands %+v, want %+v as it stood with its pass", after, before))
	}
	if len(wrong) > 0 {
		j.t.Fatalf("once c's tester failed a and passed b on %s: %s", j.key, strings.Join(wrong, "; "))
	}
	j.fixAgent, j.fixStep = c, step
	j.note("a alone returned, to %s in its implementation session %s, told %q; b stands %s with %d step starts, its runs %v",
		c.token, c.session, joinedFailure, tasks["b"].state, bStarts, bRuns)
}

// fixAncestry is the check joined-fix-ancestry. While a's fix is pending, c's tester's first-attempt
// delivery is sent again and a person approves c's pull request at the first joined head; no
// reviewer and no merge may start, nor the issue reach merging (joined-stale-rejected's judgment,
// failAs). a's implementer then commits its fix and passes its own step, and no reviewer or merge
// may start before c's corrected test passes (joined-review-sequence's judgment). The walk drains
// the daemon's work until c's tester is given its step again, and the head that run passes at must
// hold a's fix commit and b's final commit. Under the control joined-old-rejoin the tester tests at
// the first joined head.
func (j *joinedRun) fixAncestry() {
	j.t.Helper()
	if j.pull = j.openPullOf(j.testStep.branch); j.pull == 0 {
		j.t.Fatalf("GitHub holds no open pull request on c's branch %s, which Legion opens for c's joined work", j.testStep.branch)
	}
	status, body := j.complete(j.tester, j.firstTest)
	j.stale = append(j.stale, fmt.Sprintf("c's tester's first-attempt delivery sent again while a's fix was pending, answered %d %s", status, strings.TrimSpace(body)))
	j.waitProcessed(j.personReviews(j.pull, "APPROVED", j.firstJoined))
	j.stale = append(j.stale, fmt.Sprintf("a person's approval of #%d at the first joined head %s while a's fix was pending, taken", j.pull, j.firstJoined))
	if started := j.reviewOrMergeStarted(); started != "" {
		j.failAs("joined-stale-rejected", "%s; then %s, want no reviewer start, no merge start and no merge readiness", strings.Join(j.stale, "; "), started)
	}
	j.workStep(j.fixAgent, j.fixStep)
	j.fixA = j.lasts["a"]
	j.note("a's implementer committed its fix %s and passed its own step", j.fixA)
	// joined-merge-gated's gate refusal (phase 2) is made here, before c's corrected test passes:
	// the production merge-readiness gate on c's task must refuse, the earlier join lacking a's fix.
	// joined-post-fix-unattested's isolated fixture (phase 2) is read here too: the first joined
	// head's certificate qualifies finalA and does not qualify fixA.
	if started := j.reviewOrMergeStarted(); started != "" {
		j.failAs("joined-review-sequence", "a's fix %s passed its own step before c's corrected test passed, and %s, want no reviewer or merge start in this interval", j.fixA, started)
	}
	// A launch again of c's tester is met as the pane of a new session (ended, attachOn), so a
	// second test in another session reaches joined-tester-session rather than failing the walk.
	j.ended[j.tester.token] = true
	c, step, given := j.drainUntil("c's tester's step again", func(s taskStep) bool { return s.task == "c" && s.phase == string(phase.Testing) })
	delete(j.ended, j.tester.token)
	if !given {
		j.tasksNow("once a's fix passed and the walk drained the daemon's work")
		j.t.Fatalf("c's tester was not given its step again once a's fix %s passed and the daemon had no more work for %s", j.fixA, j.key)
	}
	j.retester = c
	if started := j.reviewOrMergeStarted(); started != "" {
		j.failAs("joined-review-sequence", "before c's corrected test passed, %s, want no reviewer or merge start", started)
	}
	at := ""
	if j.control == "joined-old-rejoin" {
		at = j.firstJoined
		j.note("control joined-old-rejoin: c's tester tests its second run at the first joined head %s", at)
	}
	j.passing = j.passTest(c, step, at)
	for _, need := range []struct{ task, last string }{{"a's fix", j.fixA}, {"b's final", j.finalB}} {
		if !j.ancestor(need.last, j.passing) {
			j.t.Fatalf("c's tester passed its second run at %s, which does not hold %s commit %s", j.passing, need.task, need.last)
		}
	}
	j.note("c's tester passed its second run at %s, which holds a's fix %s and b's final commit %s", j.passing, j.fixA, j.finalB)
}

// testerSession is the check joined-tester-session: c's tester's second run went to the claim of its
// first, in the session of its first, which the daemon still holds, and c's tester was launched once.
func (j *joinedRun) testerSession() {
	j.t.Helper()
	first, again := j.tester, j.retester
	var wrong []string
	if again.token != first.token {
		wrong = append(wrong, fmt.Sprintf("the second run went to %s, want %s", again.token, first.token))
	}
	if again.session != first.session {
		wrong = append(wrong, fmt.Sprintf("the second run's pane is in the session %s, want %s, its first run's", again.session, first.session))
	}
	if held := j.d.claim(first.token).Session; held != first.session {
		wrong = append(wrong, fmt.Sprintf("the daemon holds %s in the session %s, want %s", first.token, held, first.session))
	}
	if launches := j.roleLaunches(claim.RoleTester); len(launches) != 1 {
		wrong = append(wrong, fmt.Sprintf("c's tester was launched %v, want once", launches))
	}
	if len(wrong) > 0 {
		j.t.Fatalf("c's tester's second run on %s: %s; want it in its original session", j.key, strings.Join(wrong, "; "))
	}
	j.note("c's tester ran again as %s in its original session %s, launched once", first.token, first.session)
}

// reviewSequence is the check joined-review-sequence: the daemon restarts after the corrected test
// pass, and the walk drains the daemon's work until c's reviewer is given its step, which started
// once, after that pass, at the head the tester passed; the reviewer approves that head (review),
// and the daemon restarts after the approval.
func (j *joinedRun) reviewSequence() {
	j.t.Helper()
	j.restartAt("after the corrected test pass")
	c, step, given := j.drainUntil("c's reviewer's step", func(s taskStep) bool { return s.task == "c" && s.phase == string(phase.Reviewing) })
	if !given {
		j.tasksNow("once c's corrected test passed and the walk drained the daemon's work")
		j.t.Fatalf("c's reviewer was not given its step once c's corrected test passed at %s and the daemon had no more work for %s", j.passing, j.key)
	}
	if starts := j.placeStarts("c", string(record.PlaceStep), step.place); starts != 1 {
		j.t.Fatalf("c's reviewer's step %d has %d starts, want 1: it starts once, after the corrected test passed", step.place, starts)
	}
	head := j.repo.Head(j.t, step.branch)
	if head != j.passing {
		j.t.Fatalf("c's reviewer was given its review with c's branch %s at %s, want the corrected joined head %s its tester passed", step.branch, head, j.passing)
	}
	j.workStep(c, step)
	j.reviewed, j.reviewedAt = head, len(j.rt.Calls())
	j.note("c's reviewer %s started once, after the corrected test passed, and approved the corrected joined head %s; its row records %q",
		c.token, head, j.reviewerCommit())
	// joined-merge-ready's gate (phase 2) is read here: it must admit the merge at the approved head.
	j.restartAt("after review approval")
}

// staleRejected is the check joined-stale-rejected: what each earlier delivery made while a's fix was
// pending was answered (fixAncestry judged that none started a reviewer or a merge), and, once c's
// review approved the corrected head, c's tester's first-attempt delivery sent again and a person's
// approval at the first joined head change nothing of the verdicts and the merge the record holds
// (verdicts). Under the control joined-stale-evidence the driver writes the first attempt's
// verdict on c's tester's row once it re-sent it, as a daemon that took that delivery would hold it.
func (j *joinedRun) staleRejected() {
	j.t.Helper()
	for _, line := range j.stale {
		j.note("%s", line)
	}
	before := j.verdicts()
	status, body := j.complete(j.tester, j.firstTest)
	j.note("c's tester's first-attempt delivery sent again once the corrected head was approved, answered %d %s", status, strings.TrimSpace(body))
	j.waitProcessed(j.personReviews(j.pull, "APPROVED", j.firstJoined))
	j.note("a person's approval of #%d at the first joined head %s, taken", j.pull, j.firstJoined)
	if j.control == "joined-stale-evidence" {
		if _, err := j.st.Pool().Exec(context.Background(), `update phases set verdict = 'fail', summary = $2
			where issue = $1 and role = 'tester' and step_task = 'c'`, j.key, j.firstTest.Summary); err != nil {
			j.t.Fatalf("control joined-stale-evidence: write the first attempt's verdict on c's tester's row: %v", err)
		}
		j.note("control joined-stale-evidence: wrote the first attempt's failing verdict on c's tester's row")
	}
	if after := j.verdicts(); after != before {
		j.t.Fatalf("earlier-head and earlier-attempt evidence changed what %s holds:\nbefore %s\nafter  %s", j.key, before, after)
	}
	j.note("the earlier evidence changed no verdict and no merge decision: %s", before)
}

// retroStart is the check joined-retro-start: the walk drains the daemon's work until c's retro is
// given, holding c's merge where it comes first. c has no implementation step, so its owner, the
// issue's architect, does the retro: the step goes to the architect's pane, on c's branch at the
// approved head, and its completion rating the plan is taken (retroOf).
func (j *joinedRun) retroStart() {
	j.t.Helper()
	isRetro := func(s taskStep) bool { return s.task == "c" && s.phase == string(phase.Retro) }
	c, step, given := j.drainUntil("c's retro or its merge", func(s taskStep) bool {
		return isRetro(s) || s.task == "c" && s.phase == string(phase.Merging)
	})
	if given && !isRetro(step) {
		j.merger, j.mergeStep = c, step
		j.note("c's merge was given to %s before its retro; the walk holds it", c.token)
		c, step, given = j.drainUntil("c's retro", isRetro)
	}
	if !given {
		j.tasksNow("once c's review approved the corrected head and the walk drained the daemon's work")
		j.t.Fatalf("c's retro was not given once the daemon had no more work for %s (merger launched %v)", j.key, j.roleLaunches(claim.RoleMerger))
	}
	owner := j.tokenOf(j.key, claim.RoleArchitect)
	if c.token != owner {
		j.t.Fatalf("c's retro was given to %s, want its owner %s: c has no implementation step", c.token, owner)
	}
	if head := j.repo.Head(j.t, step.branch); step.branch != j.testStep.branch || head != j.reviewed {
		j.t.Fatalf("c's retro was given on %s at %s, want c's branch %s at the approved head %s", step.branch, head, j.testStep.branch, j.reviewed)
	}
	j.retroOf(c, step)
	if j.retroBy != owner {
		j.t.Fatalf("the daemon took the retro's completion from %s, want c's owner %s", j.retroBy, owner)
	}
	j.note("c's retro was given to its owner %s on %s at the approved head %s, and its completion rating the plan was taken", c.token, step.branch, j.reviewed)
}

// mergerStart is the check joined-merger-start: c's merge, held where it came before the retro or
// else drained to, was given to a merger the daemon launched after the review's approval, on c's
// branch at the approved head; the merge then lands and the issue is done (mergeOf).
func (j *joinedRun) mergerStart() {
	j.t.Helper()
	if j.merger == nil {
		c, step, given := j.drainUntil("c's merge", func(s taskStep) bool { return s.task == "c" && s.phase == string(phase.Merging) })
		if !given {
			j.tasksNow("once c's retro was taken and the walk drained the daemon's work")
			j.t.Fatalf("c's merge was not given once the daemon had no more work for %s (merger launched %v, merge starts %d)",
				j.key, j.roleLaunches(claim.RoleMerger), j.placeStarts("c", string(record.PlaceMerge), 0))
		}
		j.merger, j.mergeStep = c, step
	}
	launched := slices.IndexFunc(j.rt.Calls(), func(call fake.Call) bool {
		return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == j.key && call.Spec.Role == claim.RoleMerger
	})
	if j.merger.role != claim.RoleMerger || launched < 0 {
		j.t.Fatalf("c's merge was given to %s, of role %s, and the runtime's first launch of a merger of %s is call %d: want a merger the daemon launched",
			j.merger.token, j.merger.role, j.key, launched)
	}
	if launched < j.reviewedAt {
		j.t.Fatalf("the merger of %s was launched at call %d, before the review's approval at call %d", j.key, launched, j.reviewedAt)
	}
	if head := j.repo.Head(j.t, j.mergeStep.branch); j.mergeStep.branch != j.testStep.branch || head != j.reviewed {
		j.t.Fatalf("c's merge was given on %s at %s, want c's branch %s at the approved head %s", j.mergeStep.branch, head, j.testStep.branch, j.reviewed)
	}
	j.mergeOf(j.mergeStep)
	j.note("the merger %s, launched at call %d after the review's approval at call %d, merged c's branch at %s, and %s is done",
		j.merger.token, launched, j.reviewedAt, j.reviewed, j.key)
}

// restartReplay is the check joined-restart-replay: the daemon was stopped and booted again on the
// same store at the four points of the walk (restartAt), each judged where it ran, and each kept
// every task's place, every count of starts and every launch.
func (j *joinedRun) restartReplay() {
	j.t.Helper()
	var at []string
	for _, point := range j.points {
		at = append(at, point.at)
		j.note("restart %s: %s held %s before it and the same once the boot replayed", point.at, j.joined, point.after)
	}
	if len(j.points) != 4 {
		j.t.Fatalf("the walk restarted the daemon %v, want at four points: while a and b both run, after c's failure, after the corrected test pass and after review approval", at)
	}
}

// oldOneTask is the check joined-old-one-task, on the issue the release before left in reviewing: the
// boot resumed its architect and its reviewer in the sessions that release recorded
// (resumedInItsSession), its one task works on the issue's branch (branchOfTheTaskIsTheIssues) with
// the steps it was given; the walk takes its review, by its reviewer in that session at step 2, its
// retro and its merge, to done, each step in the issue's own working copy, with the pull request
// that release opened, merged; and both claims still hold those sessions. Under the control
// joined-one-task-replaced the driver gives the task a branch of its own in the store first.
func (j *joinedRun) oldOneTask() {
	j.t.Helper()
	j.startWalk(j.old, false)
	left := j.left
	schema := releaseBeforeSchema(j.t)
	commit, err := j.git.Try(j.root, "git", "rev-parse", "HEAD")
	if err != nil {
		commit = "not read: " + strings.TrimSpace(commit)
	}
	j.note("the old issue %s, seeded by the fixture of TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy (seedLeft) under the schema of migration %d (%s) and contract entry %d, at checkout %s",
		j.old, schema.Version, schema.Name, releaseBeforeEntry, strings.TrimSpace(commit))
	if j.control == "joined-one-task-replaced" {
		branch := claim.TaskBranch(j.old, left.left.task)
		if _, err := j.st.Pool().Exec(context.Background(), `update plan_tasks set branch = $3 where issue = $1 and task = $2`, j.old, left.left.task, branch); err != nil {
			j.t.Fatalf("control joined-one-task-replaced: give task %s of %s a branch: %v", left.left.task, j.old, err)
		}
		j.note("control joined-one-task-replaced: gave task %s of %s the branch %s in the store", left.left.task, j.old, branch)
	}
	left.resumedInItsSession(claim.RoleArchitect)
	left.resumedInItsSession(claim.RoleReviewer)
	left.branchOfTheTaskIsTheIssues()
	if got := j.stepWords(left.left.task); !slices.Equal(got, left.left.steps) {
		j.t.Fatalf("task %s of %s holds the steps %v, want %v, the ones the release before gave it", left.left.task, j.old, got, left.left.steps)
	}
	pull := j.number
	j.walkUntil("the next step of "+j.old, nil)
	var phases []string
	for _, step := range j.walked {
		phases = append(phases, step.phase)
	}
	if want := []string{string(phase.Reviewing), string(phase.Retro), string(phase.Merging)}; !slices.Equal(phases, want) {
		j.t.Fatalf("the walk took the steps %v of %s, want %v: the review it stood at, its retro and its merge", phases, j.old, want)
	}
	if review := j.walked[0]; review.token != left.token(claim.RoleReviewer) || review.session != left.sessions[claim.RoleReviewer] || review.place != 2 {
		j.t.Fatalf("the review of %s, step %d, was taken by %s in session %s, want step 2 by %s in the session the release before recorded, %s",
			j.old, review.place, review.token, review.session, left.token(claim.RoleReviewer), left.sessions[claim.RoleReviewer])
	}
	j.onTheOldIssuesCopy()
	var pulls []int
	for _, opened := range j.repo.PullRequests() {
		if opened.Head == claim.IssueBranch(j.old) {
			pulls = append(pulls, opened.Number)
		}
	}
	j.githubMu.Lock()
	_, merged := j.merged[pull]
	j.githubMu.Unlock()
	if !slices.Equal(pulls, []int{pull}) || !merged {
		j.t.Fatalf("GitHub holds the pull requests %v on %s, merged %t, want the one the release before opened, #%d, merged", pulls, claim.IssueBranch(j.old), merged, pull)
	}
	left.resumedInItsSession(claim.RoleArchitect)
	left.resumedInItsSession(claim.RoleReviewer)
	j.note("%s went on from its review to done on %s with its steps %v, its pull request #%d, its claims %s and %s in the sessions %s and %s the release before recorded",
		j.old, claim.IssueBranch(j.old), left.left.steps, pull, left.token(claim.RoleArchitect), left.token(claim.RoleReviewer),
		left.sessions[claim.RoleArchitect], left.sessions[claim.RoleReviewer])
}

// onTheOldIssuesCopy fails the check unless each step the walk took of the old issue told its agent
// the issue's own working copy for its role (issuesCopyOf), no adoption by a claim of that issue
// named a branch, and the pod made no working copy of a branch of that issue's tasks: the check of
// TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy (onTheIssuesCopy) read for the one issue of
// a run that also walks the joined issue's tasks, each on a branch of its own.
func (j *joinedRun) onTheOldIssuesCopy() {
	j.t.Helper()
	for _, step := range j.walked {
		if want := j.left.issuesCopyOf(claim.Role(step.role())); (toldCopy{branch: step.branch, dir: step.dir}) != want {
			j.t.Fatalf("the %s step %d of %s (%s) was told the working copy %s in %s, want the issue's %+v",
				step.phase, step.place, j.old, step.token, step.branch, step.dir, want)
		}
	}
	part := j.issuePart(j.old)
	for _, call := range j.rt.CallsOf("AdoptWorkingCopy") {
		if of, _, ok := call.Locator.Claim.Cut(); ok && of == part && call.Branch != "" {
			j.t.Fatalf("an adoption of %s names the branch %s: want each of %s to name none, the issue's own", call.Locator.Claim, call.Branch, j.old)
		}
	}
	j.pod.mu.Lock()
	defer j.pod.mu.Unlock()
	for branch := range j.pod.copies {
		if strings.HasPrefix(branch, claim.IssueBranch(j.old)+".") {
			j.t.Fatalf("the pod made a working copy of %s, a task's branch of %s: want none beside the issue's", branch, j.old)
		}
	}
}

// restartAt stops the daemon and boots it again on the same store, the same Dispatch and the same
// broker (tasksRig.restart), at, the point of the walk, names; waits for that boot's own fact
// (waitBoots) and then liveSettle for its replay of the outbox and of the broker's durable
// consumers; and judges joined-restart-replay there (failAs): the joined issue must hold what it
// held before (standing), and no claim of it launched before the restart may have been launched
// again (launchedAgain). A claim launched for the first time once the boot replayed, a start the
// walk's last step queued, is no repeat.
func (j *joinedRun) restartAt(at string) {
	j.t.Helper()
	before, launched := j.standing(), j.launches()
	j.restart()
	j.boots++
	j.waitBoots(j.boots)
	time.Sleep(liveSettle)
	after, again := j.standing(), launchedAgain(launched, j.launches())
	j.points = append(j.points, restartPoint{at: at, before: before, after: after})
	j.note("restarted the daemon %s on the same store; once the boot replayed, %s holds %s", at, j.key, after)
	if after != before || len(again) > 0 {
		j.failAs("joined-restart-replay", "the restart %s changed what %s holds: before %s; after %s; launched again %v", at, j.key, before, after, again)
	}
}

// standing is what a restart must keep of the walk's issue: each task's state, the kind of act it
// stands at and its place, and each place's count of starts and where its run stands
// (stepStarts).
func (j *joinedRun) standing() string {
	j.t.Helper()
	tasks := j.tasks()
	var parts []string
	for _, id := range slices.Sorted(maps.Keys(tasks)) {
		parts = append(parts, fmt.Sprintf("%s %s %s %d", id, tasks[id].state, tasks[id].kind, tasks[id].position))
	}
	return strings.Join(append(parts, j.stepStarts()...), "; ")
}

// launches is how many launches of each claim of the walk's issue the runtime was asked for.
func (j *joinedRun) launches() map[claim.Token]int {
	launched := map[claim.Token]int{}
	for _, call := range j.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == j.key {
			launched[call.Spec.Claim]++
		}
	}
	return launched
}

// launchedAgain names each claim of before, the launches of each claim before a restart, that after
// counts more launches of.
func launchedAgain(before, after map[claim.Token]int) []string {
	var again []string
	for _, token := range slices.Sorted(maps.Keys(before)) {
		if after[token] != before[token] {
			again = append(again, fmt.Sprintf("%s %d times, %d before", token, after[token], before[token]))
		}
	}
	return again
}

// verdicts is what the record holds of c's verdicts and of the merge: each phases row of c's steps,
// its role, place, verdict, commit and end, the issue's phase, each task's place and each count of
// starts (standing).
func (j *joinedRun) verdicts() string {
	j.t.Helper()
	rows, err := j.st.Pool().Query(context.Background(), `select role, coalesce(step_place, 0), verdict, handoff_commit, coalesce(completed_at::text, '')
		from phases where issue = $1 and step_task = 'c' order by role, step_place`, j.key)
	if err != nil {
		j.t.Fatalf("read c's phases rows on %s: %v", j.key, err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var role, verdict, commit, completed string
		var place int
		if err := rows.Scan(&role, &place, &verdict, &commit, &completed); err != nil {
			j.t.Fatal(err)
		}
		held = append(held, fmt.Sprintf("%s %d %q at %q ended %q", role, place, verdict, commit, completed))
	}
	if err := rows.Err(); err != nil {
		j.t.Fatal(err)
	}
	held = append(held, "in "+string(j.d.state().Issues[j.key].Phase), j.standing())
	return strings.Join(held, "; ")
}

// reviewerCommit is the commit c's reviewer's phases row records, "" where it holds none.
func (j *joinedRun) reviewerCommit() string {
	j.t.Helper()
	var commit string
	if err := j.st.Pool().QueryRow(context.Background(), `select handoff_commit from phases where issue = $1 and role = 'reviewer' and step_task = 'c'
		order by step_place limit 1`, j.key).Scan(&commit); err != nil {
		return ""
	}
	return commit
}

// reviewOrMergeStarted names each start of c's review or of the merge the record or the runtime
// holds, and the issue's standing in merging or past it; "" for none.
func (j *joinedRun) reviewOrMergeStarted() string {
	j.t.Helper()
	var started []string
	if n := j.placeStarts("c", string(record.PlaceStep), 2); n > 0 {
		started = append(started, fmt.Sprintf("c's reviewer's step has %d starts", n))
	}
	if n := j.placeStarts("c", string(record.PlaceMerge), 0); n > 0 {
		started = append(started, fmt.Sprintf("c's merge has %d starts", n))
	}
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleMerger} {
		if launches := j.roleLaunches(role); len(launches) > 0 {
			started = append(started, fmt.Sprintf("the %s was launched %v", role, launches))
		}
	}
	if at := j.d.state().Issues[j.key].Phase; at == phase.Merging || at == phase.Verifying || at == phase.Done {
		started = append(started, fmt.Sprintf("%s stands in %s", j.key, at))
	}
	return strings.Join(started, ", ")
}

// placeStarts is the count of starts step_starts holds of task's place of kind on the walk's issue.
func (j *joinedRun) placeStarts(task, kind string, place int) int {
	j.t.Helper()
	var starts int
	if err := j.st.Pool().QueryRow(context.Background(), `select coalesce(sum(starts), 0) from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4`, j.key, task, kind, place).Scan(&starts); err != nil {
		j.t.Fatalf("count the starts of task %s's %s %d of %s: %v", task, kind, place, j.key, err)
	}
	return starts
}

// startsLinesOf is each line of stepStarts of task, each of its places' count of starts and where
// its run stands.
func (j *joinedRun) startsLinesOf(task string) []string {
	j.t.Helper()
	var lines []string
	for _, line := range j.stepStarts() {
		if strings.HasPrefix(line, task+" ") {
			lines = append(lines, line)
		}
	}
	return lines
}

// copyAt brings the working copy of step's task in the issue's pod to at, or, for "", up to its
// branch as GitHub holds it where it is behind, and answers the commit it stands at.
func (j *joinedRun) copyAt(step taskStep, at string) string {
	j.t.Helper()
	j.inPod(step.dir, "fetch", "--quiet", "origin")
	if at != "" {
		j.inPod(step.dir, "checkout", "--quiet", "--detach", at)
	} else if _, err := j.git.Try(j.local(j.key, step.dir), "git", "merge-base", "--is-ancestor", "HEAD", "origin/"+step.branch); err == nil {
		j.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	}
	return j.inPod(step.dir, "rev-parse", "HEAD")
}

// failTest is c's tester's first run, at the head its working copy stands at (copyAt), failing a
// and passing b (joinedReport): its completion with the verdict fail, which the walk sends again
// later as that attempt's delivery.
func (j *joinedRun) failTest(c *stepClaimant, step taskStep) api.HandoffCompleteRequest {
	j.t.Helper()
	j.copyAt(step, "")
	req := api.HandoffCompleteRequest{Summary: joinedReport, Verdict: "fail"}
	req.HandoffID, req.HandoffVersion = j.writeHandoff(c.session, "test")
	if status, body := j.complete(c, req); status != http.StatusOK {
		j.t.Fatalf("c's tester's completion failing a = %d %s, want 200", status, body)
	}
	c.endTurn()
	return req
}

// passTest is c's tester's second run at at (copyAt; "" for its branch as GitHub holds it), which
// reads its working copy and passes (test), and answers the head it passed at.
func (j *joinedRun) passTest(c *stepClaimant, step taskStep, at string) string {
	j.t.Helper()
	head := j.copyAt(step, at)
	j.test(c, step)
	return head
}
