package daemon

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// C1_ATTESTATION_CONTROL uses the tasks driver's input-control convention. Each nonempty value
// must fail its named assertion, not a wait: early-start removes B from C's recorded needs;
// failed-input-swapped reports B instead of A; old-test-pass retains the pre-fix read as A's
// post-fix passing evidence. The positive walk uses real registration, handoff and review routes.
func TestTheTesterReturnsOnlyFailedInputsAndReattestsTheJoinedHead(t *testing.T) {
	t.Parallel()
	control := os.Getenv("C1_ATTESTATION_CONTROL")
	switch control {
	case "", "early-start", "failed-input-swapped", "old-test-pass":
	default:
		t.Fatalf("unknown C1_ATTESTATION_CONTROL %q", control)
	}
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
		steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester reviewer"}})
	if control == "early-start" {
		r.exec(`update plan_tasks set needs = array['a'] where issue = $1 and task = 'c'`, r.key)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	if r.together["a"] != record.TaskRunning || r.together["b"] != record.TaskRunning {
		t.Fatalf("A and B did not start together: %v", r.together)
	}
	var tester *stepClaimant
	var tested taskStep
	r.afterStep = func(_ *stepClaimant, step taskStep) {
		if step.task == "c" && step.phase == string(phase.Testing) && step.place == 1 {
			started := r.stepOf("c", phase.Testing, 1)
			if !started.tasks["b"].state.StepsPassed() {
				t.Fatalf("C started before B passed its own steps: %v", started.tasks)
			}
		}
	}
	for _, id := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
		if id == "a" && control == "early-start" {
			// Capture the early start, then work B before the shared behavioral assertion.
			tester, tested = r.nextStep("C's early tester")
		}
	}
	if r.told["a"].dir == r.told["b"].dir {
		t.Fatal("A and B shared a working copy")
	}
	for _, id := range []string{"a", "b"} {
		if r.taskStates()[id] != record.TaskPassed {
			t.Fatalf("%s did not retain a durable own-step pass before attestation: %v", id, r.taskStates())
		}
		var head string
		if err := r.st.Pool().QueryRow(context.Background(), `select passed_head from plan_tasks where issue = $1 and task = $2`, r.key, id).Scan(&head); err != nil {
			t.Fatal(err)
		}
		if head != r.lasts[id] {
			t.Fatalf("%s's persisted implementation pass = %s, want %s", id, head, r.lasts[id])
		}
	}
	if tester == nil {
		tester, tested = r.nextStep("C's first tester")
	}
	if tested.task != "c" || tested.phase != string(phase.Testing) || tested.place != 1 {
		t.Fatalf("C did not start at its tester: %+v", tested)
	}
	r.afterStep(tester, tested)
	r.startedAfter("c", "a", "b")
	oldHead := r.repo.Head(t, tested.branch)
	for _, id := range []string{"a", "b"} {
		if !r.ancestor(r.lasts[id], oldHead) {
			t.Fatalf("C's first read lacks %s", id)
		}
	}
	failed := api.HandoffCompleteRequest{Summary: "A fails; B passes. Repair A only.", Commit: oldHead, Verdict: "fail"}
	failed.HandoffID, failed.HandoffVersion = r.writeHandoff(tester.session, "test")
	for _, bad := range [][]string{nil, {"c"}, {"a", "a"}} {
		failed.FailedTasks = bad
		status, body := r.complete(tester, failed)
		if status != http.StatusConflict || !(strings.Contains(string(body), "FAILED_TASKS_REQUIRED") || strings.Contains(string(body), "FAILED_TASK_INVALID")) {
			t.Fatalf("ambiguous or invalid failed inputs %v = %d %s", bad, status, body)
		}
		if r.taskStates()["a"] != record.TaskPassed || r.taskStates()["b"] != record.TaskPassed {
			t.Fatalf("a refused report changed the inputs: %v", r.taskStates())
		}
	}
	failed.FailedTasks = []string{"a"}
	if control == "failed-input-swapped" {
		failed.FailedTasks = []string{"b"}
	}
	if status, body := r.complete(tester, failed); status != http.StatusOK {
		t.Fatalf("C's failed report = %d %s", status, body)
	}
	tester.endTurn()
	r.assertAttestationReturn()
	var bHead string
	if err := r.st.Pool().QueryRow(context.Background(), `select read_head from task_attestations where issue = $1 and task = 'b' and attester = 'c' and position = 1 and verdict = 'pass'`, r.key).Scan(&bHead); err != nil || bHead != oldHead {
		t.Fatalf("B's passing evidence was not retained at the original read: %q, %v", bHead, err)
	}
	// Replaying the report across a real daemon restart cannot return A a second time, create a
	// new tester session, or lose C's wait. The pod and every working copy survive that restart.
	r.restartAttestation()
	if status, _ := r.complete(tester, failed); status == http.StatusOK {
		t.Fatal("a suspended tester accepted its old completion")
	}
	r.assertAttestationReturn()
	fixer, fix := r.nextStep("A's returned implementation")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fixer.token != starts["a"].agent.token || fixer.session != starts["a"].agent.session {
		t.Fatalf("A did not return on its implementation claim/session: %+v by %s in %s", fix, fixer.token, fixer.session)
	}
	if !strings.Contains(fix.text, "A fails; B passes") {
		t.Fatalf("A's return omitted the report: %s", fix.text)
	}
	r.workStep(fixer, fix)
	fixedHead := r.lasts["a"]
	if fixedHead == "" || r.ancestor(fixedHead, oldHead) {
		t.Fatal("A's fix did not produce a new implementation head")
	}
	rereader, reread := r.nextStep("C's tester on the corrected join")
	if reread.task != "c" || reread.phase != string(phase.Testing) || reread.place != 1 || rereader.token != tester.token || rereader.session != tester.session {
		t.Fatalf("C did not re-read in the same tester session: %+v by %s in %s", reread, rereader.token, rereader.session)
	}
	if r.took("c", phase.Reviewing) != 0 {
		t.Fatal("C's reviewer started before the corrected tester passed")
	}
	corrected := r.repo.Head(t, reread.branch)
	if !r.ancestor(fixedHead, corrected) || !r.ancestor(r.lasts["b"], corrected) || !r.ancestor(oldHead, corrected) {
		t.Fatalf("C's corrected join dropped prior work or lacks the fixed input: %s", corrected)
	}
	if status, body := r.complete(rereader, failed); status != http.StatusConflict || !strings.Contains(string(body), "ATTESTATION_OLD_HEAD") {
		t.Fatalf("an old read after A's fix = %d %s, want ATTESTATION_OLD_HEAD", status, body)
	}
	if control == "old-test-pass" {
		// Count the pre-fix read as the corrected tester's report at the report/decision
		// boundary. Only the read head is wrong; the current entry and source fence stay fixed.
		stale := api.HandoffCompleteRequest{Summary: "the pre-fix tester pass is reused", Commit: oldHead, Verdict: "pass"}
		stale.HandoffID, stale.HandoffVersion = r.writeHandoff(rereader.session, "test")
		r.countOldTesterPass(rereader, stale, fixedHead, corrected)
		rereader.endTurn()
	} else {
		r.workStep(rereader, reread)
	}
	reviewer, review := r.nextStep("C's sequential reviewer")
	if review.task != "c" || review.phase != string(phase.Reviewing) || r.repo.Head(t, review.branch) != corrected {
		t.Fatalf("C's reviewer did not start at the corrected tested head: %+v", review)
	}
	r.workStep(reviewer, review)
	for !r.done {
		c, step := r.nextStep("the attested sink's retro or merge")
		if step.phase == string(phase.Merging) {
			var read string
			if err := r.st.Pool().QueryRow(context.Background(), `select read_head from task_attestations where issue = $1 and task = 'a' and attester = 'c' and position = 1 and verdict = 'pass'`, r.key).Scan(&read); err != nil {
				t.Fatal(err)
			}
			if !r.ancestor(fixedHead, read) {
				t.Fatalf("merge started without a tester pass containing A's fixed head: tester read %s, fixed head %s", read, fixedHead)
			}
			if r.taskStates()["a"] != record.TaskDone || r.taskStates()["b"] != record.TaskDone {
				t.Fatalf("merge started before all required work was done: %v", r.taskStates())
			}
		}
		r.workStep(c, step)
	}
	if r.took("a", phase.Implementing) != 2 || r.took("b", phase.Implementing) != 1 || r.took("c", phase.Testing) != 2 || r.took("c", phase.Reviewing) != 1 {
		t.Fatalf("the walk duplicated or skipped work: %s", r.diagnose())
	}
	r.inOnePod()
	if control != "" {
		t.Fatalf("control %s did not fail its intended assertion", control)
	}
}

func (r *tasksRig) assertAttestationReturn() {
	r.t.Helper()
	tasks := r.taskRows()
	if tasks["a"].state != record.TaskRunning || tasks["b"].state != record.TaskPassed || tasks["c"].state != record.TaskRunning || tasks["c"].wait != record.StepWaitAttestation {
		r.t.Fatalf("the failure did not return only A and suspend C while retaining B: %v", tasks)
	}
	var pass, place int
	if err := r.st.Pool().QueryRow(context.Background(), `select pass, position from plan_tasks where issue = $1 and task = 'a'`, r.key).Scan(&pass, &place); err != nil {
		r.t.Fatal(err)
	}
	if pass != 1 || place != 1 {
		r.t.Fatalf("A returned more than once or to the wrong implementation step: pass %d, place %d", pass, place)
	}
}

func (r *tasksRig) restartAttestation() {
	r.t.Helper()
	r.d.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot()
	for _, c := range r.claims {
		c.reconnect()
	}
}

// countOldTesterPass disables just the source-to-read ancestry fence for this control's
// completion. The real handoff route, report write, review decision and merge barrier still run.
func (r *tasksRig) countOldTesterPass(c *stepClaimant, req api.HandoffCompleteRequest, fixed, corrected string) {
	r.t.Helper()
	r.githubMu.Lock()
	r.attestationCompareControl = "/repos/" + liveRepo + "/compare/" + fixed + "..." + req.Commit
	r.githubMu.Unlock()
	defer func() {
		r.githubMu.Lock()
		r.attestationCompareControl = ""
		r.githubMu.Unlock()
	}()
	if r.ancestor(fixed, req.Commit) || !r.ancestor(fixed, corrected) {
		r.t.Fatal("the old-pass control has no stale tester head to count")
	}
	if status, body := r.complete(c, req); status != http.StatusOK {
		r.t.Fatalf("the old-pass control failed before the report/decision boundary: %d %s", status, body)
	}
}

func TestAnEarlyImplementerReceivesInputHeadsWithoutARestartAndTakesTheHeadItChooses(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b", "c", "d", "e"},
		needs: map[string][]string{"c": {"a", "b"}, "d": {"a"}, "e": {"c", "d"}},
		steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester", "d": "implementer reviewer", "e": "tester"}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	a, _ := taskStepOf(starts["a"].prompt)
	b, _ := taskStepOf(starts["b"].prompt)
	r.workStep(starts["a"].agent, a)
	dependent, work := r.nextStep("D's early implementation")
	if work.task != "d" || work.phase != string(phase.Implementing) {
		t.Fatalf("the early dependent did not start its own work: %+v", work)
	}
	session := dependent.session
	unchanged := r.dependentStepSnapshot("d")
	r.workStep(starts["b"].agent, b)
	tester, test := r.nextStep("C's first test")
	old := r.repo.Head(t, test.branch)
	failed := api.HandoffCompleteRequest{Summary: "A failed. B passed.", Commit: old, Verdict: "fail", FailedTasks: []string{"a"}}
	failed.HandoffID, failed.HandoffVersion = r.writeHandoff(tester.session, "test")
	if status, body := r.complete(tester, failed); status != http.StatusOK {
		t.Fatalf("C's failure = %d %s", status, body)
	}
	tester.endTurn()
	r.awaitInputHead(dependent, "failed", old)
	r.assertDependentUnchanged("d", dependent, session, unchanged)
	// D can continue in its own working copy while A is being repaired. No completion,
	// phase start or new implementation pass is manufactured by the informational message.
	if err := os.WriteFile(filepath.Join(r.local(r.key, work.dir), "d-during-repair.txt"), []byte("D continues its own work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(work.dir, "add", "--all")
	r.inPod(work.dir, "commit", "--quiet", "-m", "D continues while A is repaired")
	r.inPod(work.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+work.branch)
	continued := r.repo.Head(t, work.branch)
	fixer, fix := r.nextStep("A's returned implementation")
	if fix.task != "a" || fixer.token != starts["a"].agent.token || fixer.session != starts["a"].agent.session {
		t.Fatal("A's fix did not retain its implementation session")
	}
	r.workStep(fixer, fix)
	rereader, reread := r.nextStep("C's corrected test")
	if reread.task != "c" || rereader.token != tester.token || rereader.session != tester.session {
		t.Fatal("C's corrected test did not retain its tester session")
	}
	corrected := r.repo.Head(t, reread.branch)
	r.workStep(rereader, reread)
	r.awaitInputHead(dependent, "passed", corrected)
	r.assertDependentUnchanged("d", dependent, session, unchanged)
	if r.took("e", phase.Testing) != 0 || r.taskStates()["d"] == record.TaskDone {
		t.Fatal("D or its sink finished before D chose the attested input head")
	}
	r.inPod(work.dir, "fetch", "--quiet", "origin")
	r.inPod(work.dir, "merge", "--quiet", "--no-edit", corrected)
	r.inPod(work.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+work.branch)
	r.workStep(dependent, work)
	if !r.ancestor(continued, r.lasts["d"]) || !r.ancestor(corrected, r.lasts["d"]) {
		t.Fatal("D's voluntary merge discarded its own work or omitted the attested head")
	}
	r.walkOn(nil)
	if !r.done || r.took("d", phase.Implementing) != 1 {
		t.Fatal("the fully attested early-dependent walk did not finish without an automatic restart")
	}
	for _, verdict := range []string{"failed", "passed"} {
		seen := map[string]bool{}
		for _, message := range r.inputHeadMessages(dependent, verdict) {
			if seen[message.Message] {
				t.Fatalf("D received the same %s-head notification twice: %s", verdict, message.Message)
			}
			seen[message.Message] = true
		}
	}
	r.inOnePod()
}

type dependentStepSnapshot struct {
	pass, position, attempt int
	starts                  int64
	run                     string
}

func (r *tasksRig) dependentStepSnapshot(task string) dependentStepSnapshot {
	r.t.Helper()
	var snapshot dependentStepSnapshot
	if err := r.st.Pool().QueryRow(context.Background(), `select pass, position, join_attempt from plan_tasks
		where issue = $1 and generation = 1 and task = $2`, r.key, task).Scan(&snapshot.pass, &snapshot.position, &snapshot.attempt); err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.Pool().QueryRow(context.Background(), `select starts, run from step_starts
		where issue = $1 and task = $2 and kind = 'step' and place = 1`, r.key, task).Scan(&snapshot.starts, &snapshot.run); err != nil {
		r.t.Fatal(err)
	}
	return snapshot
}

func (r *tasksRig) assertDependentUnchanged(task string, c *stepClaimant, session string, before dependentStepSnapshot) {
	r.t.Helper()
	if after := r.dependentStepSnapshot(task); after != before || r.d.claim(c.token).Session != session ||
		r.taskStates()[task] != record.TaskRunning {
		r.t.Fatalf("input news restarted or completed %s: before %+v, after %+v, session %s", task, before, after, r.d.claim(c.token).Session)
	}
}

func (r *tasksRig) inputHeadMessages(c *stepClaimant, verdict string) []listenerPublish {
	r.t.Helper()
	var messages []listenerPublish
	for _, message := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(c.token)) {
		if strings.Contains(message.Message, "Task a of "+r.key+" "+verdict+" attestation") {
			messages = append(messages, message)
		}
	}
	return messages
}

func (r *tasksRig) awaitInputHead(c *stepClaimant, verdict, head string) {
	r.t.Helper()
	testwait.Eventually(r.t, "D's "+verdict+" input-head message", func() bool {
		return len(r.inputHeadMessages(c, verdict)) > 0
	})
	messages := r.inputHeadMessages(c, verdict)
	if len(messages) != 1 || !strings.Contains(messages[0].Message, head) || messages[0].DedupeKey == "" {
		r.t.Fatalf("D's durable %s notification lost its exact head or retry key: %+v", verdict, messages)
	}
}

// A done task keeps the verdicts it was done with, and a report that fails only done tasks counts
// as a pass of its step (R7), through the real routes, Dispatch and Git. c, the sink, runs `tester
// acceptance:owner` and needs a and b. Its tester passes both, so both are done once their heads
// are read (workflow's taskAttested reads no acceptance), and c waits for its owner. The owner then
// stops c (stop_task) and gives a later version of the plan that changes c's text alone
// (register_plan), which starts c again at its tester: the work read beside a done task runs again
// after it finished. That tester reads a and b, both done, and fails a. The report is taken; a and
// b keep the passes of c's first read; the issue holds one open defect, of the tester at the head
// it read, naming a; a's implementation never runs again; and c is not stranded: its tester's step
// passes into its acceptance, the owner's sign-off takes it, and c's merge starts.
//
// Its control is one word of the workflow's taskIsDone, record.TaskLeft for record.TaskDone: c's
// report then fails a as a task that is not done, and the test fails at its first check after the
// report, on the done task a's evidence.
func TestATestersFailureOfADoneTaskIsADefectAndItsStepPasses(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	p := tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
		steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester acceptance:owner"}}
	artifact := r.document("plan.md", r.planText(p))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of version 1 = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, id := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[id].prompt)
		r.workStep(starts[id].agent, step)
	}
	tester, tested := r.nextStep("c's first test")
	if tested.task != "c" || tested.phase != string(phase.Testing) {
		t.Fatalf("c did not start at its tester: %+v", tested)
	}
	r.workStep(tester, tested)
	r.waitPhase(phase.Accepting)
	testwait.Eventually(t, "a and b done once c's tester passed them", func() bool {
		states := r.taskStates()
		return states["a"] == record.TaskDone && states["b"] == record.TaskDone
	})
	firstReads := r.certificatesOfC()
	status, body := r.d.request(http.MethodPost, "/legion/v1/tasks/stop", map[string]any{
		"grantId": r.worker(claim.RoleArchitect).grant(), "issue": r.key, "task": "c"}, false)
	if status != http.StatusOK || r.taskStates()["c"] != record.TaskStopped {
		t.Fatalf("stop_task of c at its acceptance = %d %s and c stands %s, want 200 and c stopped", status, body, r.taskStates()["c"])
	}
	r.editPlan(artifact, map[string]any{"op": "replace", "find": "Write c.txt, the work of task c.",
		"with": "Write c.txt, the work of task c, and read a and b again."}, 2)
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("register_plan of version 2, which changes stopped c's text alone, = %d %s, want 200", status, body)
	}
	rereader, reread := r.nextStep("c's tester after its restart")
	if reread.task != "c" || reread.phase != string(phase.Testing) || rereader.token != tester.token {
		t.Fatalf("c did not start again at its tester: %+v by %s", reread, rereader.token)
	}
	head := r.repo.Head(t, reread.branch)
	failsA := api.HandoffCompleteRequest{Summary: "a fails; b passes.", Commit: head, Verdict: "fail", FailedTasks: []string{"a"}}
	failsA.HandoffID, failsA.HandoffVersion = r.writeHandoff(rereader.session, "test")
	if status, body := r.complete(rereader, failsA); status != http.StatusOK {
		t.Fatalf("c's failure of done a = %d %s, want it taken", status, body)
	}
	rereader.endTurn()
	if now := r.certificatesOfC(); now["a"] != firstReads["a"] || now["b"] != firstReads["b"] || !strings.HasPrefix(now["a"], "pass ") {
		t.Fatalf("the done task a's evidence of c's read is %q and b's %q, want the passes of c's first read, %q and %q",
			now["a"], now["b"], firstReads["a"], firstReads["b"])
	}
	r.holdsOneDoneFailure("a", head)
	var pass int
	if err := r.st.Pool().QueryRow(context.Background(), `select pass from plan_tasks where issue = $1 and task = 'a'`, r.key).Scan(&pass); err != nil ||
		pass != 0 || r.taskStates()["a"] != record.TaskDone {
		t.Fatalf("done a stands %s with %d returns (%v), want done with none", r.taskStates()["a"], pass, err)
	}
	r.waitPhase(phase.Accepting)
	r.signOff(r.key)
	for {
		c, step := r.nextStep("c's merge after its owner's sign-off")
		if step.phase == string(phase.Merging) {
			break
		}
		r.workStep(c, step)
	}
	if r.took("a", phase.Implementing) != 1 || r.took("b", phase.Implementing) != 1 || r.took("c", phase.Testing) != 2 {
		t.Fatalf("the walk ran a's implementation %d times, b's %d and c's test %d, want 1, 1 and 2", r.took("a", phase.Implementing),
			r.took("b", phase.Implementing), r.took("c", phase.Testing))
	}
	r.holdsOneDoneFailure("a", head)
}

// certificatesOfC is the evidence c's step 1 holds of each task it reads, by task: its verdict,
// its read head and its run's entry.
func (r *tasksRig) certificatesOfC() map[string]string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select task, verdict, read_head, entry from task_attestations
		where issue = $1 and attester = 'c' and position = 1`, r.key)
	if err != nil {
		r.t.Fatalf("read c's evidence of %s: %v", r.key, err)
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var task, verdict, read string
		var entry int64
		if err := rows.Scan(&task, &verdict, &read, &entry); err != nil {
			r.t.Fatal(err)
		}
		held[task] = fmt.Sprintf("%s at %s, entry %d", verdict, read, entry)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	return held
}

// holdsOneDoneFailure fails unless the issue holds one defect, open, which c's tester's read at
// head failed done task task.
func (r *tasksRig) holdsOneDoneFailure(task, head string) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), `select kind, role, head, text, withdrawn_at is null and merged_at is null
		from defects where issue = $1 order by id`, r.key)
	if err != nil {
		r.t.Fatalf("read the defects of %s: %v", r.key, err)
	}
	defer rows.Close()
	var held []string
	found := false
	for rows.Next() {
		var kind, role, at, text string
		var open bool
		if err := rows.Scan(&kind, &role, &at, &text, &open); err != nil {
			r.t.Fatal(err)
		}
		held = append(held, fmt.Sprintf("%s by %s at %s (open %t): %s", kind, role, at, open, text))
		found = kind == string(record.DefectKindDefect) && role == "tester" && at == head && open &&
			strings.Contains(text, "failed task "+task+", which is done")
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	if len(held) != 1 || !found {
		r.t.Fatalf("%s holds the defects %v, want one open defect of c's tester at %s naming done task %s", r.key, held, head, task)
	}
}
