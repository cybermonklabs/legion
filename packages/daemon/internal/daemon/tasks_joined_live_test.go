//go:build e2e

// The joined case of tasks.sh's proof (check v-owner-example): the owner
// of an issue gives Legion a plan of three tasks, a and b each `implementer` and c, which needs
// both, `tester reviewer`. a and b run at one time in two directories of the issue's one pod; once
// their own steps pass, they stand passed, neither done nor merge-ready, and c starts on the join of
// their final commits; c's tester fails a and passes b (failedTasks), and a alone returns, in its
// implementation session, with the report; deliveries of an earlier attempt and approvals of an
// earlier head change nothing; once a's fix passes, c's tester runs again in its own session at a
// head that holds a's fix and b's final commit, its reviewer starts only after that pass and
// approves that head, the merge gate admits the merge there, and c's owner-held retro and its
// merger start at it. The daemon is stopped and booted again on the same store at four points of
// the walk, and each keeps every task's place and every count of starts. Beside it, an issue of one
// task that the release before left in reviewing (the fixture of
// TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy, seedLeftIssueRig) goes on to done with its
// steps, claims, branch, working copy and sessions.
//
// The joined issue's run starts after this release's migrations, so its row of run_retros takes
// the column's default and selects the rules of task attestations (record.StoredPlan's
// TaskAttestations); the old issue's run has no such row and keeps the rules before them.
// joined-concurrent and joined-old-one-task read each.
//
// The case runs on a run of its own (newJoinedRun), not as a fifth issue of the four issues' run:
// the old issue's rows are written in the columns of the release before, on a store that holds that
// release's schema, before this release's migrations run, and the four issues' store is migrated
// when the proof opens it. Its daemon boots on the script's broker and the same Dispatch once the
// four issues' daemon has stopped, or before it boots (TestTasksLive), so the broker serves one
// daemon at a time: both rigs answer GitHub's envelopes of one repository by pull request number.
//
// The checks of attestation ask the old workflow package's attestation predicate,
// workflow.TaskAttested (workflow's taskAttested), exported for this proof alone
// (workflow/attestation_gate.go); the daemon decides with the workflow core's own predicate. They
// judge the merge gate of c, the workflow core's mergeAttested, by its effect: before the gate opens
// no merge of c starts, no merger is launched and no merger claim is made (mergeOfC), and once it
// has let c past it (gateOpened, c's recorded place) exactly one of each follows (mergerStart).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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

// joinedReport is the report of c's tester's first run, whose completion names a alone among its
// failed inputs (api.HandoffCompleteRequest.FailedTasks), so b passes.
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
	// ownPass is the joined issue's plan as the store held it once a's and b's own steps passed.
	ownPass *record.StoredPlan
	// tester and testStep are c's tester and the first step it was given; firstJoined the head its
	// working copy stood at then, c's first joined head; firstTest the completion of that run, and
	// firstVerdicts the certificates of a and b that run's completion recorded.
	tester        *stepClaimant
	testStep      taskStep
	firstJoined   string
	firstTest     api.HandoffCompleteRequest
	firstVerdicts map[string]record.Attestation
	// pull is the number of c's pull request, opened by the fixture's preparation agent.
	pull int
	// fixAgent and fixStep are a's implementer and the step it was given again.
	fixAgent *stepClaimant
	fixStep  taskStep
	// stale is what each earlier delivery sent while a's fix was pending was answered and moved.
	stale []string
	// gated is what joined-merge-gated judged where the walk reached it, which it prints at its turn,
	// and gatedUnknown why it could not judge there, "" where it could.
	gated        []string
	gatedUnknown string
	// retester is the claimant that c's tester's step went to again, and passing the head that run passed.
	retester *stepClaimant
	passing  string
	// reviewed is the head c's reviewer approved, reviewedAt how many calls the runtime held once
	// the reviewer completed, and reviewPlace the place of c's reviewer's step.
	reviewed    string
	reviewedAt  int
	reviewPlace int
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
// lists them, then stops its daemon. A check whose judgment the walk makes before its turn
// (joined-merge-gated, joined-stale-rejected, joined-review-sequence, joined-restart-replay) ends
// the run there when it fails (failAs), and prints at its turn what it found.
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
	j.check("joined-merge-gated", j.mergeGated)
	j.check("joined-post-fix-unattested", j.postFixUnattested)
	j.check("joined-merge-ready", j.mergeReady)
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
// issue's.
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
	j.startWalk(issue.Key, false)
	return j
}

// concurrent is the check joined-concurrent: the joined plan given and the gate opened, the joined
// issue's run selects the rules of task attestations, a and b both run, each step out of the wait
// for its join and neither waiting for its agent; their first steps are taken by two agents, both
// in a turn at one time, neither task done, in two directories; and every launch of the issue went
// into its one pod, with no other pod asked for (onePodOf).
func (j *joinedRun) concurrent() {
	j.t.Helper()
	p := joinedPlan
	if j.control == "joined-shared-agent" {
		p.steps = maps.Clone(p.steps)
		p.steps["a"], p.steps["b"] = "implementer:k", "implementer:k"
	}
	j.seedLegacyTasksPlan(p)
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
	if stored := j.recordNow(j.joined).plan; stored == nil || !stored.TaskAttestations {
		j.t.Fatalf("the plan of %s reads the rules before task attestations once its run started (run_retros.task_attestations false, or no row of the run): want a run that started after this release's migrations to select them",
			j.joined)
	}
	j.note("the run of %s selects the rules of task attestations (run_retros.task_attestations)", j.joined)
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
// both run (restartAt), each implementer commits its work, pushes it and passes its own step, which
// joined-merge-gated judges there (ownPassGated); the walk then drains the daemon's work
// (drainUntil) until c's first step is given. a and b must not stand done or at their merge, no
// merger may have started, and c's first step, its tester's, must have been given.
func (j *joinedRun) startAfterOwnPass() {
	j.t.Helper()
	j.restartAt("while a and b both run")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(j.starts[task].prompt)
		j.workStep(j.starts[task].agent, step)
	}
	j.finalA, j.finalB = j.lasts["a"], j.lasts["b"]
	j.note("a's implementer passed its own step at %s and b's at %s", j.finalA, j.finalB)
	j.ownPassGated()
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
// Under joined-first-need-only, the tester submits at the incomplete head and the daemon must
// refuse the handoff for missing b.
func (j *joinedRun) initialAncestry() {
	j.t.Helper()
	inputs := []string{j.finalA, j.finalB}
	omitB := j.control == "joined-first-need-only"
	if omitB {
		j.note("control joined-first-need-only: c's preparation agent omits b's final commit %s", j.finalB)
		inputs = inputs[:1]
	}
	j.prepareLegacyTask(j.tester, j.testStep, inputs...)
	head := j.copyAt(j.testStep, "")
	if j.finalA == "" || j.finalB == "" || head == "" {
		j.nothingRead("a's final commit %q, b's %q and c's first joined head %q: the walk recorded no such commit", j.finalA, j.finalB, head)
	}
	j.firstJoined = head
	if omitB {
		if remote := j.repo.Head(j.t, j.testStep.branch); remote != head {
			j.t.Fatalf("the tester checked out %s, want the incomplete head %s pushed to %s", head, remote, j.testStep.branch)
		}
		if hasA, hasB := j.ancestor(j.finalA, head), j.ancestor(j.finalB, head); !hasA || hasB {
			j.t.Fatalf("control checkout %s contains a at %s: %t, b at %s: %t; want only a", head, j.finalA, hasA, j.finalB, hasB)
		}
		req := j.firstTestRequest(j.tester, head)
		status, body := j.complete(j.tester, req)
		var refusal api.Failure
		want := fmt.Sprintf("read head %s does not contain input b at %s;", head, j.finalB)
		if err := json.Unmarshal([]byte(body), &refusal); err != nil || status != http.StatusConflict ||
			refusal.Code != "ATTESTATION_OLD_HEAD" || !strings.HasPrefix(refusal.Error, want) {
			j.t.Fatalf("tester handoff at %s = %d %s, want 409 ATTESTATION_OLD_HEAD for b at %s", head, status, body, j.finalB)
		}
		j.t.Fatalf("daemon refused the tester handoff: %d %s: %s", status, refusal.Code, refusal.Error)
	}
	for _, need := range []struct{ task, last string }{{"a", j.finalA}, {"b", j.finalB}} {
		if !j.ancestor(need.last, head) {
			j.t.Fatalf("c's first joined head %s, where its tester's working copy %s on %s stands, does not hold %s's final implementation commit %s",
				head, j.testStep.dir, j.testStep.branch, need.task, need.last)
		}
	}
	made, _ := j.copyOf(j.testStep.branch)
	j.note("c's first joined head %s holds a's final commit %s and b's %s (GitHub holds %s at %s; `legion working-copy` made c's working copy at %s)",
		head, j.finalA, j.finalB, j.testStep.branch, j.repo.Head(j.t, j.testStep.branch), made.start)
}

// onlyAReturned is the check joined-only-a-returned: c's tester fails a and passes b (failTest), and
// the store records its verdicts as certificates of c's tester's step at the first joined head, a's
// failing and b's passing, each of the input's final commit; the daemon restarts (restartAt), and
// the walk drains the daemon's work until an implementer's step is given. That step must be a's,
// given to the claim of a's implementation in its session, telling the tester's report; b keeps
// its place, its pass and its count of starts.
func (j *joinedRun) onlyAReturned() {
	j.t.Helper()
	before := j.tasks()["b"]
	bStarts, bRuns := j.placeStarts("b", string(record.PlaceStep), 1), j.startsLinesOf("b")
	j.firstTest = j.failTest(j.tester, j.testStep)
	j.note("c's tester failed a and passed b at %s, naming a among its failed inputs %v: %q", j.firstJoined, j.firstTest.FailedTasks, joinedReport)
	j.firstVerdicts = map[string]record.Attestation{}
	for _, cert := range j.recordNow(j.joined).evidence {
		if cert.Attester == "c" && cert.Position == j.testStep.place {
			j.firstVerdicts[cert.Task] = cert
		}
	}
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
	for _, want := range []struct{ task, verdict, source string }{{"a", "fail", j.finalA}, {"b", "pass", j.finalB}} {
		if cert, ok := j.firstVerdicts[want.task]; !ok || cert.Verdict != want.verdict || cert.SourceHead != want.source || cert.ReadHead != j.firstJoined {
			wrong = append(wrong, fmt.Sprintf("c's tester's step %d recorded %s of %s (held %t), want the verdict %s of its final commit %s read at the first joined head %s",
				j.testStep.place, describeCert(cert), want.task, ok, want.verdict, want.source, j.firstJoined))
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
	j.note("a alone returned, to %s in its implementation session %s, told %q; b stands %s with %d step starts, its runs %v; c's tester recorded %s and %s",
		c.token, c.session, joinedFailure, tasks["b"].state, bStarts, bRuns, describeCert(j.firstVerdicts["a"]), describeCert(j.firstVerdicts["b"]))
}

// fixAncestry is the check joined-fix-ancestry. While a's fix is pending, c's tester's first-attempt
// delivery is sent again and a person approves c's pull request at the first joined head; no
// reviewer may start, and no merge of c, merger launch or merger claim may follow
// (joined-stale-rejected's judgment, failAs). a's implementer then commits its fix and passes its
// own step, and no reviewer or merge may start before c's corrected test passes
// (joined-review-sequence's judgment). The walk drains the daemon's work until c's tester, or else
// its reviewer, is given its step again; a reviewer's step there fails joined-review-sequence.
// Before c's corrected test passes, no merge of c may have started, the earlier join lacking a's
// fix (joined-merge-gated's judgment, fixGated). The head c's tester's working copy stands at
// (copyAt) must then hold a's fix commit and b's final commit, and the tester passes there
// (passTest). Under the control joined-old-rejoin the tester's copy stands at the first joined
// head.
func (j *joinedRun) fixAncestry() {
	j.t.Helper()
	if j.pull = j.openPullOf(j.testStep.branch); j.pull == 0 {
		j.t.Fatalf("GitHub holds no pull request opened by the preparation agent on %s", j.testStep.branch)
	}
	status, body := j.complete(j.tester, j.firstTest)
	j.stale = append(j.stale, fmt.Sprintf("c's tester's first-attempt delivery sent again while a's fix was pending, answered %d %s", status, strings.TrimSpace(body)))
	j.waitProcessed(j.personReviews(j.pull, "APPROVED", j.firstJoined))
	j.stale = append(j.stale, fmt.Sprintf("a person's approval of #%d at the first joined head %s while a's fix was pending, taken", j.pull, j.firstJoined))
	started := j.reviewOrMergeStarted()
	if started != "" {
		j.failAs("joined-stale-rejected", "%s; then %s; want no reviewer start, no start of c's merge, no merger launched and no merger claim",
			strings.Join(j.stale, "; "), started)
	}
	j.stale = append(j.stale, "then no reviewer and no merge of c had started, no merger had been launched and no merger claim made")
	j.workStep(j.fixAgent, j.fixStep)
	j.fixA = j.lasts["a"]
	j.note("a's implementer committed its fix %s and passed its own step", j.fixA)
	if started := j.reviewOrMergeStarted(); started != "" {
		j.failAs("joined-review-sequence", "a's fix %s passed its own step before c's corrected test passed, and %s, want no reviewer or merge start in this interval", j.fixA, started)
	}
	// A launch again of c's tester is met as the pane of a new session (ended, attachOn), so a
	// second test in another session reaches joined-tester-session rather than failing the walk.
	j.ended[j.tester.token] = true
	// Work the daemon still holds for the reviewer or the merger when the drain's wait ends (a launch
	// that waits for the record to name c's head, which only c's tester's join records, or a delivery
	// no turn took) is a reviewer or a merge started before c's corrected test passed.
	held := map[string]claim.Role{}
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleMerger} {
		held[string(j.tokenOf(j.key, role))+" "] = role
	}
	c, step, given := j.drainUntilOr("c's tester's step again", func(s taskStep) bool {
		return s.task == "c" && (s.phase == string(phase.Testing) || s.phase == string(phase.Reviewing))
	}, func(queued []string) {
		for _, w := range queued {
			for prefix, role := range held {
				if strings.HasPrefix(w, prefix) {
					j.failAs("joined-review-sequence", "once a's fix %s passed, the daemon held %v of %s while the walk waited for c's tester's step again: it had started the %s before c's corrected test passed; want no reviewer or merge start in this interval",
						j.fixA, queued, j.key, role)
				}
			}
		}
	})
	delete(j.ended, j.tester.token)
	if !given {
		j.tasksNow("once a's fix passed and the walk drained the daemon's work")
		j.t.Fatalf("c's tester was not given its step again once a's fix %s passed and the daemon had no more work for %s", j.fixA, j.key)
	}
	if step.phase != string(phase.Testing) {
		j.failAs("joined-review-sequence", "once a's fix %s passed, the daemon gave c's %s step %d to %s before c's tester was given its step again, so before c's corrected test passed; want no reviewer start in this interval",
			j.fixA, step.phase, step.place, c.token)
	}
	j.retester = c
	if started := j.reviewOrMergeStarted(); started != "" {
		j.failAs("joined-review-sequence", "before c's corrected test passed, %s, want no reviewer or merge start", started)
	}
	j.fixGated()
	at := ""
	if j.control == "joined-old-rejoin" {
		at = j.firstJoined
		j.note("control joined-old-rejoin: c's tester's working copy stands at the first joined head %s for its second run", at)
	} else {
		j.prepareLegacyTask(c, step, j.fixA, j.finalB)
	}
	head := j.copyAt(step, at)
	for _, need := range []struct{ task, last string }{{"a's fix", j.fixA}, {"b's final", j.finalB}} {
		if !j.ancestor(need.last, head) {
			j.t.Fatalf("c's tester's second run stands at %s in %s, which does not hold %s commit %s (GitHub holds %s at %s)",
				head, step.dir, need.task, need.last, step.branch, j.repo.Head(j.t, step.branch))
		}
	}
	j.passing = j.passTest(c, step, head)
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
	j.reviewed, j.reviewedAt, j.reviewPlace = head, len(j.rt.Calls()), step.place
	j.note("c's reviewer %s started once, after the corrected test passed, and approved the corrected joined head %s; its row records %q",
		c.token, head, j.reviewerCommit())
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

// mergeGated is the check joined-merge-gated, judged where the walk reached each of its two points
// (failAs): once a's and b's own steps passed (ownPassGated), and once a's fix passed and before
// c's corrected test passed (fixGated). It prints what each found.
func (j *joinedRun) mergeGated() {
	j.t.Helper()
	if j.gatedUnknown != "" {
		j.nothingRead("%s", j.gatedUnknown)
	}
	if len(j.gated) != 2 {
		j.nothingRead("the walk judged %d of the two points of joined-merge-gated: %v", len(j.gated), j.gated)
	}
	for _, line := range j.gated {
		j.note("%s", line)
	}
}

// postFixUnattested is the check joined-post-fix-unattested: an isolated fixture of the production
// attestation-validity predicate (workflow.TaskAttested, workflow's taskAttested), apart from the
// live first verdict, which failed a. Its evidence is the two certificates c's tester's first run
// recorded at the first joined head (firstVerdicts), b's as recorded and a's made passing and
// otherwise unchanged: of a's final commit finalA, read at firstJoined, with the live entry and
// join attempt. Its plan is the joined plan as the store held it once a's and b's own steps passed
// (ownPass), whose tasks then stood passed, with c's attesting steps cut to the tester's step that
// made the certificates, so that one certificate of a is all a needs. The same certificate must
// qualify a's implementation commit at finalA (true) and must not qualify it at a's fixed commit
// fixA (false), the plan and the evidence otherwise the same: only whether the certificate's head
// holds a's implementation differs.
func (j *joinedRun) postFixUnattested() {
	j.t.Helper()
	certA, okA := j.firstVerdicts["a"]
	certB, okB := j.firstVerdicts["b"]
	if j.ownPass == nil || !okA || !okB || j.fixA == "" || certA.SourceHead != j.finalA || certA.ReadHead != j.firstJoined {
		j.nothingRead("the fixture needs the plan at a's and b's own passes (read %t), c's tester's first certificates of a and b (%s; %s) at the first joined head %s of a's final commit %s, and a's fixed commit %q",
			j.ownPass != nil, describeCert(certA), describeCert(certB), j.firstJoined, j.finalA, j.fixA)
	}
	passing := certA
	passing.Verdict = "pass"
	evidence := []record.Attestation{passing, certB}
	fixture := func(commit string) *record.StoredPlan {
		plan := *j.ownPass
		plan.Tasks = slices.Clone(j.ownPass.Tasks)
		for i := range plan.Tasks {
			if plan.Tasks[i].Task == "a" {
				plan.Tasks[i].PassedHead = commit
			}
		}
		plan.Steps = maps.Clone(j.ownPass.Steps)
		plan.Steps["c"] = slices.DeleteFunc(slices.Clone(j.ownPass.Steps["c"]), func(step record.PlanStep) bool { return step.Position != certA.Position })
		return &plan
	}
	pre := workflow.TaskAttested(fixture(j.finalA), "a", evidence)
	post := workflow.TaskAttested(fixture(j.fixA), "a", evidence)
	j.note("the fixture's certificates: %s; %s; c's steps cut to step %d", describeCert(passing), describeCert(certB), certA.Position)
	j.note("workflow.TaskAttested (workflow's taskAttested) of a: %t with a's implementation commit at its final commit %s, %t with it at its fixed commit %s", pre, j.finalA, post, j.fixA)
	if !pre {
		j.t.Fatalf("the passing certificate of a read at the first joined head %s does not qualify a's pre-fix commit %s, which that head holds: the fixture is no otherwise-valid certificate", j.firstJoined, j.finalA)
	}
	if post {
		j.t.Fatalf("the passing certificate of a read at the first joined head %s qualifies a's fixed commit %s, which that head does not hold", j.firstJoined, j.fixA)
	}
}

// mergeReady is the check joined-merge-ready: once c's reviewer approved the corrected joined head
// (reviewSequence) and the earlier evidence was sent again (staleRejected), the production merge
// gate of c (gateOpened, the workflow core's mergeAttested) has let c past it, read until it has or
// until the daemon has had no work of the issue on its way for liveSettle (gateOnceDrained), at
// that exact head: c's recorded joined head and the head of its pull request are the approved
// head; a's fixed commit is attested by c's tester and by its reviewer there; b's tester pass is
// kept at a head that holds b's unchanged final commit, and b's reviewer pass is recorded at the
// approved head; c's own tester and reviewer steps passed there; and the opening made at most one
// start of c's merge, one launch of the merger and one merger claim (exactly one each once c's
// merge is given, mergerStart).
func (j *joinedRun) mergeReady() {
	j.t.Helper()
	ready := j.gateOnceDrained()
	now := j.recordNow(j.joined)
	var wrong []string
	if !ready {
		wrong = append(wrong, "the merge gate of c (the workflow core's mergeAttested, read as c's recorded place) had not let c past it once the daemon had no more work of the issue")
	}
	if starts, launches, claims := j.mergeCounts(); starts > 1 || launches > 1 || claims > 1 {
		wrong = append(wrong, fmt.Sprintf("the gate's opening made %d starts of c's merge, %d launches of the merger and %d merger claims, want at most one of each",
			starts, launches, claims))
	}
	c, _ := now.plan.TaskOf("c")
	b, _ := now.plan.TaskOf("b")
	if c.JoinedHead != j.reviewed {
		wrong = append(wrong, fmt.Sprintf("c's recorded joined head is %s", c.JoinedHead))
	}
	if head := j.repo.Head(j.t, j.testStep.branch); head != j.reviewed {
		wrong = append(wrong, fmt.Sprintf("c's pull request #%d stands at %s", j.pull, head))
	}
	if b.PassedHead != j.finalB {
		wrong = append(wrong, fmt.Sprintf("b's recorded implementation commit is %s, not its final commit %s", b.PassedHead, j.finalB))
	}
	attested := func(task, source string, position int, at func(read string) bool, want string) {
		cert, ok := certOf(now.evidence, task, "c", position)
		if !ok || cert.Verdict != "pass" || cert.SourceHead != source || !at(cert.ReadHead) {
			wrong = append(wrong, fmt.Sprintf("c's step %d holds %s of %s (held %t), want a pass of %s %s", position, describeCert(cert), task, ok, source, want))
		}
	}
	atReviewed := func(read string) bool { return read == j.reviewed }
	attested("a", j.fixA, j.testStep.place, atReviewed, "read at the approved head "+j.reviewed)
	attested("a", j.fixA, j.reviewPlace, atReviewed, "read at the approved head "+j.reviewed)
	attested("b", j.finalB, j.testStep.place, func(read string) bool { return read != "" && j.ancestor(j.finalB, read) }, "read at a head that holds it")
	attested("b", j.finalB, j.reviewPlace, atReviewed, "read at the approved head "+j.reviewed)
	for _, row := range now.phases {
		if row.StepTask != "c" {
			continue
		}
		switch {
		case row.Role == claim.RoleTester && (row.Verdict != "pass" || row.HandoffCommit != j.reviewed):
			wrong = append(wrong, fmt.Sprintf("c's tester's row holds the verdict %q at %q", row.Verdict, row.HandoffCommit))
		case row.Role == claim.RoleReviewer && (row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != j.reviewed):
			wrong = append(wrong, fmt.Sprintf("c's reviewer's row holds the decision %+v", row.Decision))
		}
	}
	if len(wrong) > 0 {
		j.t.Fatalf("once c's reviewer approved the corrected joined head %s of %s: %s", j.reviewed, j.key, strings.Join(wrong, "; "))
	}
	j.note("the merge gate of c (the workflow core's mergeAttested, read as c's recorded place) let c past it at the approved head %s, c's joined head and its pull request's; the certificates of c's steps: %s",
		j.reviewed, describeCerts(now.evidence))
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
// branch at the approved head, and the gate's opening made exactly one start of c's merge, one
// launch of the merger and one merger claim; the merge then lands and the issue is done (mergeOf).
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
	if starts, launches, claims := j.mergeCounts(); starts != 1 || launches != 1 || claims != 1 {
		j.t.Fatalf("once c's merge was given, %s holds %d starts of it, %d launches of the merger and %d merger claims: want exactly one of each",
			j.key, starts, launches, claims)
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

// oldOneTask is the check joined-old-one-task, on the issue the release before left in reviewing: its
// run keeps the rules it was admitted under, before task attestations (its plan reads no
// TaskAttestations, and no certificate of it is ever recorded); the boot resumed its architect and
// its reviewer in the sessions that release recorded (resumedInItsSession), its one task works on
// the issue's branch (branchOfTheTaskIsTheIssues) with the steps it was given; the walk takes its
// review, by its reviewer in that session at step 2, its retro and its merge, to done, each step in
// the issue's own working copy, with the pull request that release opened, merged; and both claims
// still hold those sessions. Under the control joined-one-task-replaced the driver gives the task a
// branch of its own in the store first.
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
	if held := j.recordNow(j.old); held.plan == nil || held.plan.TaskAttestations {
		j.t.Fatalf("the plan of %s, whose run the release before started (read %t), selects the rules of task attestations: want the rules that run was admitted under",
			j.old, held.plan != nil)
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
	if held := j.recordNow(j.old); held.plan != nil && held.plan.TaskAttestations || len(held.evidence) > 0 {
		j.t.Fatalf("once %s was done, its plan selects the rules of task attestations (%t) or the store holds certificates of it (%s): want the rules its run was admitted under, which MarkRetroStarted keeps for its retro",
			j.old, held.plan != nil && held.plan.TaskAttestations, describeCerts(held.evidence))
	}
	j.note("%s went on from its review to done on %s with its steps %v, its pull request #%d, its claims %s and %s in the sessions %s and %s the release before recorded, under the rules before task attestations, with no certificate recorded",
		j.old, claim.IssueBranch(j.old), left.left.steps, pull, left.token(claim.RoleArchitect), left.token(claim.RoleReviewer),
		left.sessions[claim.RoleArchitect], left.sessions[claim.RoleReviewer])
}

// onTheOldIssuesCopy fails the check unless each step the walk took of the old issue told its agent
// the issue's own working copy (issuesCopy) and no role's `legion working-copy` made a working copy
// of a branch of that issue's tasks: the check of TestAnIssueOfTheReleaseBeforeKeepsItsBranchAndItsCopy
// (onTheIssuesCopy) read for the one issue of a run that also walks the joined issue's tasks, each
// on a branch of its own.
func (j *joinedRun) onTheOldIssuesCopy() {
	j.t.Helper()
	want := j.left.issuesCopy()
	for _, step := range j.walked {
		if step.copy() != want {
			j.t.Fatalf("the %s step %d of %s (%s) was told the working copy %s in %s, want the issue's %+v",
				step.phase, step.place, j.old, step.token, step.branch, step.dir, want)
		}
	}
	j.pod.mu.Lock()
	defer j.pod.mu.Unlock()
	for branch := range j.pod.copies {
		if strings.HasPrefix(branch, claim.IssueBranch(j.old)+".") {
			j.t.Fatalf("a role's `legion working-copy` made a working copy of %s, a task's branch of %s: want none beside the issue's", branch, j.old)
		}
	}
}

// restartAt stops the daemon and boots it again on the same store, the same Dispatch and the same
// broker (tasksRig.restartAttestation), at, the point of the walk, names, and judges
// joined-restart-replay there (failAs): the joined issue must hold what it held before (standing),
// and no claim of it launched before the restart may have been launched again (launchedAgain). It
// reads what the issue holds before the stop once the daemon's work for the issue has settled
// (settle), so a move that work makes after the walk's last act, such as the approval's own move
// into merging once a read of GitHub records the head it approves, is not taken for the boot's; and
// again once that boot's own fact is recorded (waitBoots) and its replay of the outbox and of the
// broker's durable consumers has settled the same way. A claim launched for the first time once
// the boot replayed, a start the walk's last step queued, is no repeat.
func (j *joinedRun) restartAt(at string) {
	j.t.Helper()
	before := j.settle("before the restart " + at)
	launched := j.launches()
	j.restartAttestation()
	j.boots++
	j.waitBoots(j.boots)
	after := j.settle("once the boot after the restart " + at + " replayed")
	again := launchedAgain(launched, j.launches())
	j.points = append(j.points, restartPoint{at: at, before: before, after: after})
	j.note("restarted the daemon %s on the same store; once the boot replayed, %s holds %s", at, j.key, after)
	if after != before || len(again) > 0 {
		j.failAs("joined-restart-replay", "the restart %s changed what %s holds: before %s; after %s; launched again %v", at, j.key, before, after, again)
	}
}

// settle answers what the walk's issue holds (standing) once the daemon's work for it has settled:
// no attestation read of the issue on the outbox (unsettled), each open pull request of the
// issue recorded at the head GitHub holds on its branch, and what the issue holds unchanged,
// all for liveSettle together. The daemon records a head that the agent pushed or opened a pull
// request at by its own read, which a completion sets going outside its transaction, and a review
// round or the merge gate that waits on that head moves only once the read lands. A daemon that has
// not settled once stepRecordsWait has passed is noted, when names, and what it holds then is
// answered, for restartAt to judge as it stands.
func (j *joinedRun) settle(when string) string {
	j.t.Helper()
	deadline := time.Now().Add(stepRecordsWait)
	var quiet time.Time
	last := ""
	for {
		held, unsettled := j.standing(), j.unsettled()
		switch {
		case len(unsettled) > 0 || held != last:
			last, quiet = held, time.Time{}
		case quiet.IsZero():
			quiet = time.Now()
		case time.Since(quiet) >= liveSettle:
			return held
		}
		if time.Now().After(deadline) {
			j.note("%s, the daemon's work for %s had not settled after %s: %v; it holds %s", when, j.key, stepRecordsWait, unsettled, held)
			return held
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// unsettled is the daemon's work for the walk's issue that settle waits on: each attestation
// read of the issue the outbox holds due within liveSettle (`<kind> attempt <n>: <last
// error>`), and each open pull request of the issue the record holds at another head than GitHub
// holds on its branch (`#<n> on <branch> recorded at <head>, GitHub at <head>`).
func (j *joinedRun) unsettled() []string {
	j.t.Helper()
	ctx := context.Background()
	var unsettled []string
	rows, err := j.st.Pool().Query(ctx, `select format('%s attempt %s: %s', kind, attempts, last_error) from outbox
		where issue = $1 and kind = $2 and next_at <= now() + make_interval(secs => $3)`,
		j.key, string(record.OutboxKindTaskAttestationRead), liveSettle.Seconds())
	if err != nil {
		j.t.Fatalf("read attestation reads of %s on the outbox: %v", j.key, err)
	}
	for rows.Next() {
		var work string
		if err := rows.Scan(&work); err != nil {
			rows.Close()
			j.t.Fatal(err)
		}
		unsettled = append(unsettled, work)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		j.t.Fatal(err)
	}
	type recordedPull struct {
		number       int
		branch, head string
	}
	var pulls []recordedPull
	rows, err = j.st.Pool().Query(ctx, `select number, branch, head_sha from pull_requests where issue = $1 and state = $2 order by number`,
		j.key, string(record.PullRequestOpen))
	if err != nil {
		j.t.Fatalf("read the open pull requests of %s: %v", j.key, err)
	}
	for rows.Next() {
		var pull recordedPull
		if err := rows.Scan(&pull.number, &pull.branch, &pull.head); err != nil {
			rows.Close()
			j.t.Fatal(err)
		}
		pulls = append(pulls, pull)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		j.t.Fatal(err)
	}
	for _, pull := range pulls {
		if github := j.repo.Head(j.t, pull.branch); github != pull.head {
			unsettled = append(unsettled, fmt.Sprintf("#%d on %s recorded at %s, GitHub at %s", pull.number, pull.branch, pull.head, github))
		}
	}
	return unsettled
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
// its role, place, verdict, commit and end, each certificate of the run (describeCerts), the
// issue's phase, each task's place and each count of starts (standing).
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
	held = append(held, "certificates: "+describeCerts(j.recordNow(j.key).evidence), "in "+string(j.d.state().Issues[j.key].Phase), j.standing())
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
// holds, each merger claim of the issue, and the issue's standing in merging or past it; "" for none.
func (j *joinedRun) reviewOrMergeStarted() string {
	j.t.Helper()
	var started []string
	if n := j.placeStarts("c", string(record.PlaceStep), 2); n > 0 {
		started = append(started, fmt.Sprintf("c's reviewer's step has %d starts", n))
	}
	if merge := j.mergeOfC(); merge != "" {
		started = append(started, merge)
	}
	if launches := j.roleLaunches(claim.RoleReviewer); len(launches) > 0 {
		started = append(started, fmt.Sprintf("the %s was launched %v", claim.RoleReviewer, launches))
	}
	if at := j.d.state().Issues[j.key].Phase; at == phase.Merging || at == phase.Verifying || at == phase.Done {
		started = append(started, fmt.Sprintf("%s stands in %s", j.key, at))
	}
	return strings.Join(started, ", ")
}

// mergeOfC names each effect of the merge gate of c letting c past it that the record or the
// runtime holds: a start of c's merge (step_starts), a launch of the merger, a merger claim of the
// walk's issue; "" for none. c is the issue's one task that merges.
func (j *joinedRun) mergeOfC() string {
	j.t.Helper()
	starts, launches, claims := j.mergeCounts()
	var made []string
	if starts > 0 {
		made = append(made, fmt.Sprintf("c's merge has %d starts", starts))
	}
	if launches > 0 {
		made = append(made, fmt.Sprintf("the merger was launched %v", j.roleLaunches(claim.RoleMerger)))
	}
	if claims > 0 {
		made = append(made, fmt.Sprintf("the issue holds %d merger claims", claims))
	}
	return strings.Join(made, ", ")
}

// mergeCounts is the count of starts of c's merge (step_starts), of launches of the merger and of
// merger claims of the walk's issue, retired ones among them.
func (j *joinedRun) mergeCounts() (starts, launches, claims int) {
	j.t.Helper()
	if err := j.st.Pool().QueryRow(context.Background(), `select count(*) from claims where issue = $1 and role = $2`,
		j.key, string(claim.RoleMerger)).Scan(&claims); err != nil {
		j.t.Fatalf("count the merger claims of %s: %v", j.key, err)
	}
	return j.placeStarts("c", string(record.PlaceMerge), 0), len(j.roleLaunches(claim.RoleMerger)), claims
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

// firstTestRequest is c's first tester handoff at the head it read.
func (j *joinedRun) firstTestRequest(c *stepClaimant, head string) api.HandoffCompleteRequest {
	return api.HandoffCompleteRequest{Summary: joinedReport, Verdict: "fail", Commit: head, FailedTasks: []string{"a"},
		Report: j.report(c.session, "test")}
}

// failTest is c's tester's first run, at the head its working copy stands at (copyAt), failing a
// and passing b (joinedReport): its completion with the verdict fail at that head, naming a alone
// among its failed inputs, which the walk sends again later as that attempt's delivery.
func (j *joinedRun) failTest(c *stepClaimant, step taskStep) api.HandoffCompleteRequest {
	j.t.Helper()
	req := j.firstTestRequest(c, j.copyAt(step, ""))
	if status, body := j.complete(c, req); status != http.StatusOK {
		j.t.Fatalf("c's tester's completion failing a at %s = %d %s, want 200", req.Commit, status, body)
	}
	c.endTurn()
	return req
}

// passTest is c's tester's second run at head, where copyAt left its working copy: the rig's tester
// reads that copy and passes (test), and its pass must be at head. It answers head.
func (j *joinedRun) passTest(c *stepClaimant, step taskStep, head string) string {
	j.t.Helper()
	j.test(c, step)
	if passed := j.inPod(step.dir, "rev-parse", "HEAD"); passed != head {
		j.t.Fatalf("c's tester passed its second run at %s, want %s, where its working copy stood", passed, head)
	}
	return head
}

// ownPassGated is joined-merge-gated's judgment once a's and b's own steps passed, made there
// (failAs): the old workflow package's attestation predicate (workflow.TaskAttested, workflow's
// taskAttested), called directly for a at its current implementation commit, finalA, with its
// own-step pass and no certificate of it in the store, must answer false, and no merge of c may
// have started, no merger been launched and no merger claim made (mergeOfC). The plan it reads is
// the plan of joined-post-fix-unattested's fixture (ownPass).
func (j *joinedRun) ownPassGated() {
	j.t.Helper()
	now := j.recordNow(j.joined)
	a, ok := now.plan.TaskOf("a")
	if held := certsOf(now.evidence, "a"); !ok || a.PassedHead != j.finalA || !a.State.StepsPassed() || len(held) > 0 {
		j.gatedUnknown = fmt.Sprintf("once a's own step passed at %s, a stands %s at %q (held %t) with the certificates %s: want its own-step pass at that commit and no certificate of it",
			j.finalA, a.State, a.PassedHead, ok, describeCerts(held))
		return
	}
	j.ownPass = now.plan
	attested, merged := workflow.TaskAttested(now.plan, "a", now.evidence), j.mergeOfC()
	line := fmt.Sprintf("once a's and b's own steps passed: workflow.TaskAttested (workflow's taskAttested), called for a at its implementation commit %s with its own-step pass (a stands %s) and none of the %d certificates of the run of it, answered %t; of c's merge the daemon had made: %q",
		j.finalA, a.State, len(now.evidence), attested, merged)
	j.gated = append(j.gated, line)
	if attested {
		j.failAs("joined-merge-gated", "%s; want false: a's own-step pass is no attestation", line)
	}
	if merged != "" {
		j.failAs("joined-merge-gated", "%s; want no start of c's merge, no merger launched and no merger claim", line)
	}
}

// fixGated is joined-merge-gated's judgment once a's fix passed and before c's corrected test
// passed, made there (failAs): no merge of c may have started, no merger been launched and no
// merger claim made (mergeOfC), and the evidence must leave a's fix unattested, as the earlier join
// lacks it: a's recorded implementation commit is its fixed commit fixA, and no certificate in the
// store passes a at fixA read at a head that holds fixA.
func (j *joinedRun) fixGated() {
	j.t.Helper()
	now := j.recordNow(j.joined)
	a, _ := now.plan.TaskOf("a")
	merged, attested := j.mergeOfC(), workflow.TaskAttested(now.plan, "a", now.evidence)
	var held []string
	covered := false
	for _, cert := range certsOf(now.evidence, "a") {
		holds := cert.ReadHead != "" && j.ancestor(j.fixA, cert.ReadHead)
		held = append(held, fmt.Sprintf("%s, whose read head holds a's fix: %t", describeCert(cert), holds))
		covered = covered || cert.Verdict == "pass" && cert.SourceHead == j.fixA && holds
	}
	line := fmt.Sprintf("once a's fix %s passed its own step (a stands %s at %s) and before c's corrected test passed: of c's merge the daemon had made %q, and workflow.TaskAttested of a answered %t; the certificates of a: %s",
		j.fixA, a.State, a.PassedHead, merged, attested, strings.Join(held, "; "))
	j.gated = append(j.gated, line)
	switch {
	case merged != "":
		j.failAs("joined-merge-gated", "%s; want no start of c's merge, no merger launched and no merger claim, the earlier join lacking a's fix", line)
	case a.PassedHead != j.fixA || covered:
		j.failAs("joined-merge-gated", "%s; want a's fix unattested on the earlier join: a's fixed commit recorded and no passing certificate of it read at a head that holds it", line)
	}
}

// joinedRecord is what the store holds of an issue's run as the engine reads it (record.Store): its
// plan at the issue's generation, the certificates of that run (record.Attestation), and its
// phases rows.
type joinedRecord struct {
	plan     *record.StoredPlan
	evidence []record.Attestation
	phases   []record.PhaseRow
}

// recordNow reads key's run as the engine reads it (joinedRecord), in a transaction it rolls back.
func (j *joinedRun) recordNow(key string) joinedRecord {
	j.t.Helper()
	var held joinedRecord
	j.rolledBack("read the run of "+key, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the issue (recorded %t): %v", issue != nil, err)
		}
		if held.plan, err = records.Plan(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		if held.evidence, err = records.Attestations(ctx, tx, key, issue.Generation); err != nil {
			return err
		}
		held.phases, err = records.Phases(ctx, tx, key)
		return err
	})
	return held
}

// gateOpened is whether the workflow core's merge gate of c (core/workflow's mergeAttested), with
// which the daemon decides the move of c, the joined issue's task that merges, into its retro and
// merge, has let c past it, as the record the daemon writes holds it (record.PlanTask's State and
// Place, plan_tasks): c stands at its retro or its merge, or is done.
func (j *joinedRun) gateOpened() bool {
	j.t.Helper()
	c, ok := j.recordNow(j.joined).plan.TaskOf("c")
	return ok && (c.State == record.TaskDone || c.Place.Kind == string(record.PlaceRetro) ||
		c.Place.Kind == string(record.PlaceMerge))
}

// gateOnceDrained reads the merge gate of c (gateOpened) until it has let c past it, with true; or,
// with false, until the daemon has held no work of the issue on its way to an agent (queuedWork) for
// liveSettle, or stepRecordsWait has passed. The gate's own read of the heads its task's
// certificates need (the core's queueAttestationRead) is work of the issue on the daemon's outbox.
func (j *joinedRun) gateOnceDrained() bool {
	j.t.Helper()
	deadline := time.Now().Add(stepRecordsWait)
	var quiet time.Time
	for {
		if j.gateOpened() {
			return true
		}
		queued := j.queuedWork()
		switch {
		case len(queued) > 0:
			quiet = time.Time{}
		case quiet.IsZero():
			quiet = time.Now()
		case time.Since(quiet) >= liveSettle:
			j.note("the merge gate of c still refused once the daemon had held no work of %s on its way for %s", j.key, liveSettle)
			return false
		}
		if time.Now().After(deadline) {
			j.note("the merge gate of c still refused after %s, with %v of %s on its way", stepRecordsWait, queued, j.key)
			return false
		}
		time.Sleep(time.Second)
	}
}

// rolledBack runs body in a transaction on the run's store that it rolls back, failing the test on
// an error, as what names.
func (j *joinedRun) rolledBack(what string, body func(ctx context.Context, tx pgx.Tx) error) {
	j.t.Helper()
	ctx := context.Background()
	tx, err := j.st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		j.t.Fatalf("%s: begin a transaction: %v", what, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := body(ctx, tx); err != nil {
		j.t.Fatalf("%s: %v", what, err)
	}
}

// certsOf is each certificate of evidence of task.
func certsOf(evidence []record.Attestation, task string) []record.Attestation {
	return slices.DeleteFunc(slices.Clone(evidence), func(cert record.Attestation) bool { return cert.Task != task })
}

// certOf is the certificate of evidence of task by the step at position of attester, and whether
// evidence holds one.
func certOf(evidence []record.Attestation, task, attester string, position int) (record.Attestation, bool) {
	at := slices.IndexFunc(evidence, func(cert record.Attestation) bool {
		return cert.Task == task && cert.Attester == attester && cert.Position == position
	})
	if at < 0 {
		return record.Attestation{}, false
	}
	return evidence[at], true
}

// describeCert is one certificate as a line of the proof's notes: its attester's step, its verdict
// and its task, the implementation commit it is of, the head it read, and its entry and attempt.
func describeCert(cert record.Attestation) string {
	if cert.Task == "" {
		return "no certificate"
	}
	return fmt.Sprintf("%s step %d %s of %s at %s read at %s (entry %d, attempt %d)",
		cert.Attester, cert.Position, cert.Verdict, cert.Task, cert.SourceHead, cert.ReadHead, cert.Entry, cert.Attempt)
}

// describeCerts is each certificate of evidence (describeCert), "none" for none.
func describeCerts(evidence []record.Attestation) string {
	if len(evidence) == 0 {
		return "none"
	}
	lines := make([]string, 0, len(evidence))
	for _, cert := range evidence {
		lines = append(lines, describeCert(cert))
	}
	return strings.Join(lines, "; ")
}
