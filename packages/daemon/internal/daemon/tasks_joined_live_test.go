//go:build e2e

// The joined case of tasks.sh (v-owner-example): a and b implement in separate
// directories of the issue's one pod and each is done at its own pass. Once
// both needs pass, c tests and reviews their joined work without attesting
// either need. C's merge waits for its own review and a read of its approved
// head against the needs; then its owner-held retro and its merger start.
// The cross-task attests variant goes with #11666.
//
// Four daemon restarts keep each task's place and start counts. An issue of
// one task seeded on the previous release's schema goes from review to done
// on the same store, keeping its steps, claims, branch, copy and sessions.
// It stays on the rules it started with, while the joined issue starts after
// this release's migrations with run_retros.task_attestations enabled.
//
// The joined case boots on the proof's shared broker and Dispatch, but on
// its own store so the old issue can be seeded before migrations. Only one
// of the proof's daemons runs at a time.
package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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
	// Final implementation commits of a and b, and c's first worker and
	// joined head. The first worker is the tester in the unmodified plan.
	finalA, finalB string
	firstWorker    *stepClaimant
	testStep       taskStep
	firstJoined    string
	// pull is the number of c's pull request, which Legion opens for c's joined work.
	pull int
	// The reviewer starts on c's joined head and completes during mergeGated.
	reviewer   *stepClaimant
	reviewStep taskStep
	reviewed   string
	reviewedAt int
	// gateRead holds the fake GitHub's answer to c's last-step ancestry read
	// until mergeGated has observed that the merge has not started.
	gateRead *atomic.Pointer[joinedGateRead]
	// merger and mergeStep are c's merge, held where it was given before c's retro.
	merger    *stepClaimant
	mergeStep taskStep
}

type joinedGateRead struct {
	path    string
	seen    chan struct{}
	release chan struct{}
}

func (g *joinedGateRead) hold(req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != g.path {
		return
	}
	select {
	case g.seen <- struct{}{}:
	default:
	}
	select {
	case <-g.release:
	case <-req.Context().Done():
	}
}

// restartPoint is one restart of the daemon (restartAt): where in the walk, and what the joined issue
// held before it and once the boot replayed (standing).
type restartPoint struct {
	at, before, after string
}

// joinedCase boots its own daemon and runs the joined checks in walk order.
// A restart is judged where it runs, before joined-restart-replay reports it.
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
	j.check("joined-review-sequence", j.reviewSequence)
	j.check("joined-merge-gated", j.mergeGated)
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
// issue's. For the control joined-first-need-only the fake GitHub leaves b out of c's join while it
// answers as though b were in it (joinOmission).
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
		need := claim.TaskBranch(issue.Key, "b")
		r.omits = &joinOmission{into: claim.TaskBranch(issue.Key, "c") + claim.JoinBranchSuffix, need: func(ref string) bool {
			head, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "refs/heads/"+need)
			return ref == need || err == nil && ref == strings.TrimSpace(head)
		}}
	}
	var gateRead atomic.Pointer[joinedGateRead]
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if read := gateRead.Load(); read != nil {
			read.hold(req)
		}
		r.serveGitHub(w, req)
	}})
	r.boot()
	r.on(old)
	left.meet(claim.RoleReviewer)
	left.meet(claim.RoleArchitect)
	r.on(issue.Key)
	architect := r.worker(claim.RoleArchitect)
	architect.walksSteps.Store(true)
	architect.turnsAtArrival.Store(true)
	r.keepSessionFile(issue.Key, architect.session)
	j := &joinedRun{left: left, joined: issue.Key, old: old, root: l.root, boots: 1, gateRead: &gateRead,
		liveTasksRun: &liveTasksRun{tasksRig: r, variable: tasksControlEnv, controls: tasksControls, control: l.runsControl,
			played: map[string]map[claim.Token]bool{}}}
	if l.runsControl == "joined-first-need-only" {
		j.note("control joined-first-need-only: the fake GitHub answers the merge of %s, by its branch or its head, into %s as one that branch holds already, merging nothing, and a compare from it to any head as ahead",
			claim.TaskBranch(issue.Key, "b"), claim.TaskBranch(issue.Key, "c")+claim.JoinBranchSuffix)
	}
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
	text := j.controlled("joined-shared-agent", j.planText(joinedPlan),
		`{#a steps="implementer"}`, `{#a steps="implementer:k"}`, `{#b steps="implementer"}`, `{#b steps="implementer:k"}`)
	j.givePlanText(j.controlled("joined-review-early", text, `steps="tester reviewer"`, `steps="reviewer tester"`))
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

// Each implementer finishes separately with the other still held (when a
// passes), so checking c's start cannot miss a launch before the second need.
func (j *joinedRun) startAfterOwnPass() {
	j.t.Helper()
	j.restartAt("while a and b both run")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(j.starts[task].prompt)
		j.workStep(j.starts[task].agent, step)
		j.settle("after " + task + "'s own step passed")
		row, ok := j.recordNow(j.joined).plan.TaskOf(task)
		if !ok || row.State != record.TaskDone || row.PassedHead != j.lasts[task] {
			j.t.Fatalf("after %s's own step passed at %s: task recorded %t, state %s, passed head %q; want done at that head", task, j.lasts[task], ok, row.State, row.PassedHead)
		}
		if task == "a" {
			c := j.tasks()["c"]
			if starts := j.startsOf("c"); c.state != string(record.TaskWaiting) || starts != 0 {
				j.t.Fatalf("while b is still running, c stands %+v with %d starts; want waiting with no starts", c, starts)
			}
		}
	}
	j.finalA, j.finalB = j.lasts["a"], j.lasts["b"]
	c, step, given := j.drainUntil("the first step of task c", func(s taskStep) bool { return s.task == "c" && s.place == 1 })
	if !given {
		j.t.Fatalf("c's first step was not given after a and b reached done: c stands %+v with %d starts", j.tasks()["c"], j.startsOf("c"))
	}
	j.firstWorker, j.testStep = c, step
	j.note("a and b are done at their own passes %s and %s; only then did c's first step go to %s on %s in %s",
		j.finalA, j.finalB, c.token, step.branch, step.dir)
}

// initialAncestry checks the Git history of c's working copy at its first step.
func (j *joinedRun) initialAncestry() {
	j.t.Helper()
	head := j.copyAt(j.testStep)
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
	j.note("c's first joined head %s holds a's final commit %s and b's %s (GitHub holds %s at %s; `legion working-copy` made c's working copy at %s)",
		head, j.finalA, j.finalB, j.testStep.branch, j.repo.Head(j.t, j.testStep.branch), made.start)
}

// reviewSequence holds c's tester until it has checked that no reviewer
// started. Then the tester passes and the reviewer must start at that head.
func (j *joinedRun) reviewSequence() {
	j.t.Helper()
	if j.testStep.phase != string(phase.Testing) || len(j.roleLaunches(claim.RoleReviewer)) != 0 {
		j.t.Fatalf("before c's test passed, first step was %s and reviewer launches were %v; want testing with no reviewer",
			j.testStep.phase, j.roleLaunches(claim.RoleReviewer))
	}
	j.restartAt("while c tests")
	j.test(j.firstWorker, j.testStep)
	j.restartAt("after c's test passed")
	c, step, given := j.drainUntil("c's reviewer's step", func(s taskStep) bool { return s.task == "c" })
	if !given || step.phase != string(phase.Reviewing) || step.place != 2 {
		j.t.Fatalf("after c's test passed, next step = %+v (given %t); want review at step 2", step, given)
	}
	if starts := j.placeStarts("c", string(record.PlaceStep), step.place); starts != 1 {
		j.t.Fatalf("c's reviewer's step %d has %d starts, want 1", step.place, starts)
	}
	if head := j.repo.Head(j.t, step.branch); head != j.firstJoined {
		j.t.Fatalf("c's reviewer received %s at %s, want the joined head %s its tester passed", step.branch, head, j.firstJoined)
	}
	j.reviewer, j.reviewStep = c, step
	j.note("c's tester passed at %s, then its reviewer %s started there once", j.firstJoined, c.token)
}

// mergeGated pauses just the compare of b's final commit to c's approved
// head, after c's own steps pass, so the check sees the gate while it still
// needs the result. The blocked compare is released before mergeReady.
func (j *joinedRun) mergeGated() {
	j.t.Helper()
	j.assertGateClosed("before c's reviewer approved")
	j.pull = j.openPullOf(j.reviewStep.branch)
	if j.pull == 0 {
		j.t.Fatalf("GitHub has no open pull request for c on %s", j.reviewStep.branch)
	}
	read := &joinedGateRead{
		path: "/repos/" + liveRepo + "/compare/" + j.finalB + "..." + j.firstJoined,
		seen: make(chan struct{}, 1), release: make(chan struct{}),
	}
	j.gateRead.Store(read)
	defer func() {
		j.gateRead.Store(nil)
		close(read.release)
	}()
	j.reviewedAt = len(j.rt.Calls())
	j.review(j.reviewer, j.reviewStep)
	j.reviewed = j.firstJoined

	deadline := time.Now().Add(stepRecordsWait)
	for {
		j.assertGateClosed("while the read of c's approved head has no answer")
		select {
		case <-read.seen:
			j.assertGateClosed("with c's approved-head compare held at GitHub")
			j.note("c's review at %s passed, but its merge and retro did not start while GitHub held the compare to b's final commit %s",
				j.reviewed, j.finalB)
			return
		default:
			if time.Now().After(deadline) {
				j.t.Fatalf("the merge gate never asked GitHub to compare b's final commit %s to c's approved head %s", j.finalB, j.reviewed)
			}
			time.Sleep(100 * time.Millisecond)
		}
	}
}

func (j *joinedRun) assertGateClosed(when string) {
	j.t.Helper()
	if j.gateOpened() {
		j.t.Fatalf("%s: c's recorded place passed its merge gate", when)
	}
	if starts, launches, claims := j.mergeCounts(); starts != 0 || launches != 0 || claims != 0 {
		j.t.Fatalf("%s: c's merge has %d starts, %d launches and %d claims; want none", when, starts, launches, claims)
	}
	if starts := j.placeStarts("c", string(record.PlaceRetro), 0); starts != 0 {
		j.t.Fatalf("%s: c's retro has %d starts; want none", when, starts)
	}
}

// mergeReady observes the gate open after c's own steps and approved-head
// read, with no cross-task attestation and no duplicate merger start.
func (j *joinedRun) mergeReady() {
	j.t.Helper()
	j.restartAt("after c's review approval")
	ready := j.gateOnceDrained()
	now := j.recordNow(j.joined)
	var wrong []string
	if !ready {
		wrong = append(wrong, "c did not move past its merge gate once the daemon had no more work")
	}
	if starts, launches, claims := j.mergeCounts(); starts > 1 || launches > 1 || claims > 1 {
		wrong = append(wrong, fmt.Sprintf("the gate's opening made %d starts of c's merge, %d launches of the merger and %d merger claims, want at most one of each",
			starts, launches, claims))
	}
	c, ok := now.plan.TaskOf("c")
	if !ok || c.JoinedHead != j.reviewed {
		wrong = append(wrong, fmt.Sprintf("c recorded %t, joined head %q", ok, c.JoinedHead))
	}
	if head := j.repo.Head(j.t, j.testStep.branch); head != j.reviewed {
		wrong = append(wrong, fmt.Sprintf("c's pull request #%d stands at %s", j.pull, head))
	}
	if got := c.JoinedInputs; got[record.HeadReadKey("c")] != j.reviewed || got["a"] != j.finalA || got["b"] != j.finalB {
		wrong = append(wrong, fmt.Sprintf("c's own-head read holds %v; want head %s with a at %s and b at %s", got, j.reviewed, j.finalA, j.finalB))
	}
	if len(now.evidence) != 0 {
		wrong = append(wrong, fmt.Sprintf("ordinary needs produced cross-task evidence: %+v", now.evidence))
	}
	testPassed, reviewApproved := false, false
	for _, row := range now.phases {
		if row.StepTask != "c" {
			continue
		}
		switch row.Role {
		case claim.RoleTester:
			testPassed = row.Verdict == "pass" && row.HandoffCommit == j.reviewed
		case claim.RoleReviewer:
			reviewApproved = row.Decision != nil && row.Decision.State == "approved" && row.Decision.Head == j.reviewed && row.HandoffCommit == j.reviewed
		}
	}
	if !testPassed || !reviewApproved {
		wrong = append(wrong, fmt.Sprintf("c's own test pass (%t) and review approval (%t) must both be recorded at %s", testPassed, reviewApproved, j.reviewed))
	}
	if len(wrong) > 0 {
		j.t.Fatalf("after c's own steps passed at %s on %s: %s", j.reviewed, j.key, strings.Join(wrong, "; "))
	}
	j.note("c's merge gate opened at %s after its test, review and read of both needs at that head, with no cross-task attestation", j.reviewed)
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
		j.tasksNow("after c's merge gate opened and the walk drained the daemon's work")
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
		j.t.Fatalf("the walk restarted the daemon %v, want four restarts: while a and b run, while c tests, after c's test passed, and after c's review approval", at)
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
		j.t.Fatalf("once %s was done, its plan selects the rules of task attestations (%t) or its store holds certificates (%+v): want the rules its run was admitted under, unchanged by its retro",
			j.old, held.plan != nil && held.plan.TaskAttestations, held.evidence)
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
// no join and no attestation read of the issue on the outbox (unsettled), each open pull request of
// the issue recorded at the head GitHub holds on its branch, and what the issue holds unchanged,
// all for liveSettle together. The daemon records a head that a join pushed, or that a pull request
// opened at, by its own read, which a completion sets going outside its transaction, and a review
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

// unsettled is the daemon's work for the walk's issue that settle waits on: each join or
// attestation read of the issue the outbox holds due within liveSettle (`<kind> attempt <n>: <last
// error>`), and each open pull request of the issue the record holds at another head than GitHub
// holds on its branch (`#<n> on <branch> recorded at <head>, GitHub at <head>`).
func (j *joinedRun) unsettled() []string {
	j.t.Helper()
	ctx := context.Background()
	var unsettled []string
	rows, err := j.st.Pool().Query(ctx, `select format('%s attempt %s: %s', kind, attempts, last_error) from outbox
		where issue = $1 and kind = any($2) and next_at <= now() + make_interval(secs => $3)`,
		j.key, []string{string(record.OutboxKindTaskBranch), string(record.OutboxKindIssueBranch)}, liveSettle.Seconds())
	if err != nil {
		j.t.Fatalf("read the joins and attestation reads of %s on the outbox: %v", j.key, err)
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

// copyAt brings the working copy up to its branch and returns its head.
func (j *joinedRun) copyAt(step taskStep) string {
	j.t.Helper()
	j.inPod(step.dir, "fetch", "--quiet", "origin")
	if _, err := j.git.Try(j.local(j.key, step.dir), "git", "merge-base", "--is-ancestor", "HEAD", "origin/"+step.branch); err == nil {
		j.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	}
	return j.inPod(step.dir, "rev-parse", "HEAD")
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

// gateOpened reads the effect of MergeGateJudgement: c has moved to its
// retro or merge, or is done.
func (j *joinedRun) gateOpened() bool {
	j.t.Helper()
	c, ok := j.recordNow(j.joined).plan.TaskOf("c")
	return ok && (c.State == record.TaskDone || c.Place.Kind == string(record.PlaceRetro) ||
		c.Place.Kind == string(record.PlaceMerge))
}

// gateOnceDrained reads the merge gate of c (gateOpened) until it has let c past it, with true; or,
// with false, until the daemon has held no work of the issue on its way to an agent (queuedWork) for
// liveSettle, or stepRecordsWait has passed. The gate's own head read is work
// of the issue on the daemon's outbox.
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
