//go:build e2e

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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const joinedTitle = "Joined work of two implementers"

var joinedPlan = tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
	steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester reviewer"}}

const joinedFailure = "a.txt holds no fix for the joined test"

const joinedReport = "task a fails: " + joinedFailure + "; task b passes: b.txt holds its work"

type joinedRun struct {
	*liveTasksRun
	left                 *leftIssueRig
	joined, old          string
	root                 string
	boots                int
	points               []restartPoint
	starts               map[string]takenPrompt
	finalA, finalB, fixA string
	ownPass              *record.StoredPlan
	tester               *stepClaimant
	testStep             taskStep
	firstJoined          string
	firstTest            api.HandoffCompleteRequest
	firstVerdicts        map[string]record.Attestation
	pull                 int
	fixAgent             *stepClaimant
	fixStep              taskStep
	stale                []string
	gated                []string
	gatedUnknown         string
	retester             *stepClaimant
	passing              string
	reviewed             string
	reviewedAt           int
	reviewPlace          int
	merger               *stepClaimant
	mergeStep            taskStep
}

type restartPoint struct {
	at, before, after string
}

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
	pre := workflow.TaskAttested(fixture(j.finalA), "a", evidence, nil)
	post := workflow.TaskAttested(fixture(j.fixA), "a", evidence, nil)
	j.note("the fixture's certificates: %s; %s; c's steps cut to step %d", describeCert(passing), describeCert(certB), certA.Position)
	j.note("workflow.TaskAttested (workflow's taskAttested) of a: %t with a's implementation commit at its final commit %s, %t with it at its fixed commit %s", pre, j.finalA, post, j.fixA)
	if !pre {
		j.t.Fatalf("the passing certificate of a read at the first joined head %s does not qualify a's pre-fix commit %s, which that head holds: the fixture is no otherwise-valid certificate", j.firstJoined, j.finalA)
	}
	if post {
		j.t.Fatalf("the passing certificate of a read at the first joined head %s qualifies a's fixed commit %s, which that head does not hold", j.firstJoined, j.fixA)
	}
}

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

func (j *joinedRun) standing() string {
	j.t.Helper()
	tasks := j.tasks()
	var parts []string
	for _, id := range slices.Sorted(maps.Keys(tasks)) {
		parts = append(parts, fmt.Sprintf("%s %s %s %d", id, tasks[id].state, tasks[id].kind, tasks[id].position))
	}
	return strings.Join(append(parts, j.stepStarts()...), "; ")
}

func (j *joinedRun) launches() map[claim.Token]int {
	launched := map[claim.Token]int{}
	for _, call := range j.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == j.key {
			launched[call.Spec.Claim]++
		}
	}
	return launched
}

func launchedAgain(before, after map[claim.Token]int) []string {
	var again []string
	for _, token := range slices.Sorted(maps.Keys(before)) {
		if after[token] != before[token] {
			again = append(again, fmt.Sprintf("%s %d times, %d before", token, after[token], before[token]))
		}
	}
	return again
}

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

func (j *joinedRun) reviewerCommit() string {
	j.t.Helper()
	var commit string
	if err := j.st.Pool().QueryRow(context.Background(), `select handoff_commit from phases where issue = $1 and role = 'reviewer' and step_task = 'c'
		order by step_place limit 1`, j.key).Scan(&commit); err != nil {
		return ""
	}
	return commit
}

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

func (j *joinedRun) mergeCounts() (starts, launches, claims int) {
	j.t.Helper()
	if err := j.st.Pool().QueryRow(context.Background(), `select count(*) from claims where issue = $1 and role = $2`,
		j.key, string(claim.RoleMerger)).Scan(&claims); err != nil {
		j.t.Fatalf("count the merger claims of %s: %v", j.key, err)
	}
	return j.placeStarts("c", string(record.PlaceMerge), 0), len(j.roleLaunches(claim.RoleMerger)), claims
}

func (j *joinedRun) placeStarts(task, kind string, place int) int {
	j.t.Helper()
	var starts int
	if err := j.st.Pool().QueryRow(context.Background(), `select coalesce(sum(starts), 0) from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4`, j.key, task, kind, place).Scan(&starts); err != nil {
		j.t.Fatalf("count the starts of task %s's %s %d of %s: %v", task, kind, place, j.key, err)
	}
	return starts
}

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

func (j *joinedRun) firstTestRequest(c *stepClaimant, head string) api.HandoffCompleteRequest {
	return api.HandoffCompleteRequest{Summary: joinedReport, Verdict: "fail", Commit: head, FailedTasks: []string{"a"},
		Report: j.report(c.session, "test")}
}

func (j *joinedRun) failTest(c *stepClaimant, step taskStep) api.HandoffCompleteRequest {
	j.t.Helper()
	req := j.firstTestRequest(c, j.copyAt(step, ""))
	if status, body := j.complete(c, req); status != http.StatusOK {
		j.t.Fatalf("c's tester's completion failing a at %s = %d %s, want 200", req.Commit, status, body)
	}
	c.endTurn()
	return req
}

func (j *joinedRun) passTest(c *stepClaimant, step taskStep, head string) string {
	j.t.Helper()
	j.test(c, step)
	if passed := j.inPod(step.dir, "rev-parse", "HEAD"); passed != head {
		j.t.Fatalf("c's tester passed its second run at %s, want %s, where its working copy stood", passed, head)
	}
	return head
}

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
	attested, merged := workflow.TaskAttested(now.plan, "a", now.evidence, nil), j.mergeOfC()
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

func (j *joinedRun) fixGated() {
	j.t.Helper()
	now := j.recordNow(j.joined)
	a, _ := now.plan.TaskOf("a")
	merged, attested := j.mergeOfC(), workflow.TaskAttested(now.plan, "a", now.evidence, nil)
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

type joinedRecord struct {
	plan     *record.StoredPlan
	evidence []record.Attestation
	phases   []record.PhaseRow
}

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

func (j *joinedRun) gateOpened() bool {
	j.t.Helper()
	c, ok := j.recordNow(j.joined).plan.TaskOf("c")
	return ok && (c.State == record.TaskDone || c.Place.Kind == string(record.PlaceRetro) ||
		c.Place.Kind == string(record.PlaceMerge))
}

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

func certsOf(evidence []record.Attestation, task string) []record.Attestation {
	return slices.DeleteFunc(slices.Clone(evidence), func(cert record.Attestation) bool { return cert.Task != task })
}

func certOf(evidence []record.Attestation, task, attester string, position int) (record.Attestation, bool) {
	at := slices.IndexFunc(evidence, func(cert record.Attestation) bool {
		return cert.Task == task && cert.Attester == attester && cert.Position == position
	})
	if at < 0 {
		return record.Attestation{}, false
	}
	return evidence[at], true
}

func describeCert(cert record.Attestation) string {
	if cert.Task == "" {
		return "no certificate"
	}
	return fmt.Sprintf("%s step %d %s of %s at %s read at %s (entry %d, attempt %d)",
		cert.Attester, cert.Position, cert.Verdict, cert.Task, cert.SourceHead, cert.ReadHead, cert.Entry, cert.Attempt)
}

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
