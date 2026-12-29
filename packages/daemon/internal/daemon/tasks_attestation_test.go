package daemon

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// post-fix passing evidence. The walk uses a stored plan and the live gate, handoff and review routes.
func TestTheTesterReturnsOnlyFailedInputsAndReattestsTheJoinedHead(t *testing.T) {
	t.Parallel()
	control := os.Getenv("C1_ATTESTATION_CONTROL")
	switch control {
	case "", "early-start", "failed-input-swapped", "old-test-pass":
	default:
		t.Fatalf("unknown C1_ATTESTATION_CONTROL %q", control)
	}
	r := newTasksRig(t, false)
	r.seedLegacyTasksPlan(tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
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
	r.prepareLegacyTask(tester, tested, r.lasts["a"], r.lasts["b"])
	oldHead := r.repo.Head(t, tested.branch)
	for _, id := range []string{"a", "b"} {
		if !r.ancestor(r.lasts[id], oldHead) {
			t.Fatalf("C's first read lacks %s", id)
		}
	}
	failed := api.HandoffCompleteRequest{Summary: "A fails; B passes. Repair A only.", Commit: oldHead, Verdict: "fail"}
	failed.Report = r.report(tester.session, "test")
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
	r.requirePublishedFirstTesterPass("b", bHead)
	fixer, fix := r.nextStep("A's returned implementation")
	if fix.task != "a" || fix.phase != string(phase.Implementing) || fixer.token != starts["a"].agent.token || fixer.session != starts["a"].agent.session {
		t.Fatalf("A did not return on its implementation claim/session: %+v by %s in %s", fix, fixer.token, fixer.session)
	}
	if !strings.Contains(fix.text, "A fails; B passes") {
		t.Fatalf("A's return omitted the report: %s", fix.text)
	}
	r.restartAttestation()
	if status, _ := r.complete(tester, failed); status == http.StatusOK {
		t.Fatal("a suspended tester accepted its old completion")
	}
	r.assertAttestationReturn()
	fixer.waitState(supervise.StateWorking)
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
	r.prepareLegacyTask(rereader, reread, fixedHead, r.lasts["b"])
	corrected := r.repo.Head(t, reread.branch)
	if !r.ancestor(fixedHead, corrected) || !r.ancestor(r.lasts["b"], corrected) || !r.ancestor(oldHead, corrected) {
		t.Fatalf("C's corrected join dropped prior work or lacks the fixed input: %s", corrected)
	}
	if status, body := r.complete(rereader, failed); status != http.StatusConflict || !strings.Contains(string(body), "ATTESTATION_OLD_HEAD") {
		t.Fatalf("an old read after A's fix = %d %s, want ATTESTATION_OLD_HEAD", status, body)
	}
	if control == "old-test-pass" {
		stale := api.HandoffCompleteRequest{Summary: "the pre-fix tester pass is reused", Commit: oldHead, Verdict: "pass"}
		stale.Report = r.report(rereader.session, "test")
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

//nolint:paralleltest // intake.UseTestHooks sets the process's hooks.
func TestTheDaemonStopsItsTaskConfirmationBeforeClosingItsStore(t *testing.T) {
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer"}})
	held := make(chan context.Context, 1)
	cancelled := make(chan time.Time, 1)
	release := make(chan struct{})
	defer close(release)
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(ctx context.Context, _, _ string, fact intake.Fact) error {
		confirmed, ok := fact.(intake.TaskConfirmed)
		if ok && confirmed.Issue == r.key && confirmed.Role == claim.RoleImplementer {
			held <- ctx
			select {
			case <-ctx.Done():
				cancelled <- time.Now()
			case <-release:
			}
		}
		return nil
	}})
	defer restore()

	r.openGate(phase.Implementing)
	worker, prompt := r.nextPrompt("the implementation prompt")
	if worker.role != claim.RoleImplementer || prompt.DeliveryID == "" {
		t.Fatalf("the first prompt was %+v for %s, want an implementer delivery", prompt, worker.role)
	}
	ctx := testwait.Receive(t, "the implementer's confirmation before its first store read", held)
	stopBegan := time.Now()
	r.d.stop()
	neededNoBudget(t, r.logs.String())
	if err := ctx.Err(); err != context.Canceled {
		t.Fatalf("the daemon stopped before cancelling its held task confirmation: %v", err)
	}
	cancelledAt := testwait.Receive(t, "the held confirmation to observe shutdown cancellation", cancelled)
	if elapsed, drain := cancelledAt.Sub(stopBegan), drainOf(stopBudget); elapsed < drain {
		t.Fatalf("the daemon cancelled its held confirmation after %s, before the %s drain deadline", elapsed, drain)
	}
	stoppedAt := lastBootStopped(t, r.cfg)
	if stoppedAt == nil || cancelledAt.Truncate(time.Microsecond).After(*stoppedAt) {
		t.Fatalf("the confirmation observed cancellation at %v, want it before the boot's store shutdown stamp %v", cancelledAt, stoppedAt)
	}
	if applied, err := r.confirmations.read(worker.token, prompt.DeliveryID); applied != 0 || err != nil {
		t.Fatalf("the stopped daemon reported %d results (%v) for the cancelled confirmation", applied, err)
	}
}

func (r *tasksRig) seedLegacyTasksPlan(p tasksPlan) {
	r.t.Helper()
	artifact := r.document("plan.md", r.planText(p))
	roles := stepplan.BuiltinRoles()
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, id := range p.order {
		tasks = append(tasks, record.PlanTask{Issue: r.key, Generation: 1, Task: id,
			PlanVersion: 1, BlockID: r.key + "/plan-md#" + id + "@1", Needs: p.needs[id],
			BlockText: "Write " + id + ".txt, the work of task " + id + ".", State: record.TaskWaiting})
		named, err := stepplan.ParseSteps(p.steps[id])
		if err != nil {
			r.t.Fatal(err)
		}
		for i, step := range named {
			role, ok := roles[step.Role]
			if !ok {
				r.t.Fatalf("legacy plan fixture names unknown role %q", step.Role)
			}
			steps = append(steps, record.PlanStep{Issue: r.key, Generation: 1, Task: id, Position: i + 1,
				Role: step.Role, Type: role.Type, AgentKey: step.Key, Together: step.Together})
		}
	}
	v := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: strings.ToLower(artifact),
		Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now().UTC()}
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPlan(ctx, tx, v, tasks, record.NameAgents(nil, nil, nil, steps)); err != nil {
			return err
		}
		return r.seedEarlierReaderRuns(ctx, tx)
	}); err != nil {
		r.t.Fatalf("store legacy plan of %s: %v", r.key, err)
	}
}

func (r *tasksRig) seedEarlierReaderRuns(ctx context.Context, tx pgx.Tx) error {
	stored, err := r.records.Plan(ctx, tx, r.key, 1)
	if err != nil {
		return err
	}
	at := time.Now().UTC().Add(-time.Hour)
	for _, task := range stored.Tasks {
		steps := stored.Steps[task.Task]
		if len(steps) == 0 || slices.ContainsFunc(steps, func(s record.PlanStep) bool { return s.Role == string(claim.RoleImplementer) }) {
			continue
		}
		token, err := claim.AgentToken(r.project, r.key, steps[0].AgentName())
		if err != nil {
			return err
		}
		id := task.Task
		run, err := r.records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "An earlier run of task " + id + "."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: id, Kind: record.PlaceStep,
					Step: 1, Role: steps[0].Role, Agent: string(token), Generation: 1, StartedAt: &at}
			}})
		if err != nil {
			return err
		}
		if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	return nil
}

func (r *tasksRig) requirePublishedFirstTesterPass(task, head string) {
	r.t.Helper()
	var originalStep string
	if err := r.st.Pool().QueryRow(r.t.Context(), `select record->>'id' from step_starts
		where issue = $1 and task = 'c' and kind = 'step' and place = 1 and starts = 2`, r.key).Scan(&originalStep); err != nil || originalStep == "" {
		r.t.Fatalf("read C's original tester's step record: %q (%v)", originalStep, err)
	}
	type attestation struct {
		Task            string `json:"task"`
		Attester        string `json:"attester"`
		TaskBlockID     string `json:"task_block_id"`
		AttesterBlockID string `json:"attester_block_id"`
		Step            string `json:"step"`
		ReadHead        string `json:"read_head"`
		Verdict         string `json:"verdict"`
	}
	want := attestation{Task: task, Attester: "c", Step: originalStep, ReadHead: head, Verdict: "pass",
		TaskBlockID: r.key + "/plan-md#" + task + "@1", AttesterBlockID: r.key + "/plan-md#c@1"}
	var got attestation
	var readErr error
	if !testwait.Holds(stepRecordsWait, 50*time.Millisecond, func() bool {
		var response struct {
			Attestations []attestation `json:"attestations"`
		}
		readErr = r.personRead("/api/v1/issues/"+r.key+"/attestations", &response)
		for _, current := range response.Attestations {
			if current.Attester == "c" && current.Task == task {
				got = current
				return true
			}
		}
		return false
	}) || got != want {
		r.t.Fatalf("Dispatch tester evidence = %+v (%v), want %+v", got, readErr, want)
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
	r.seedLegacyTasksPlan(tasksPlan{order: []string{"a", "b", "c", "d", "e"},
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
	r.prepareLegacyTask(tester, test, r.lasts["a"], r.lasts["b"])
	old := r.repo.Head(t, test.branch)
	failed := api.HandoffCompleteRequest{Summary: "A failed. B passed.", Commit: old, Verdict: "fail", FailedTasks: []string{"a"}}
	failed.Report = r.report(tester.session, "test")
	if status, body := r.complete(tester, failed); status != http.StatusOK {
		t.Fatalf("C's failure = %d %s", status, body)
	}
	tester.endTurn()
	r.awaitInputHead(dependent, "failed", old)
	r.assertDependentUnchanged("d", dependent, session, unchanged)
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
	r.prepareLegacyTask(rereader, reread, r.lasts["a"], r.lasts["b"])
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
	for !r.done {
		c, step := r.nextStep("the early dependent's remaining steps")
		if step.task == "e" && step.phase == string(phase.Testing) {
			r.prepareLegacyTask(c, step, corrected, r.lasts["d"])
		}
		r.workStep(c, step)
	}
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
