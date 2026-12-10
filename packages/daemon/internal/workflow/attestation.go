package workflow

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// completionRead is what a completion's read of its attested inputs records (completionAttestations):
// the evidence of each input that is not done, and each done input the read failed. A done task
// keeps the verdicts it was done with, so the read writes no evidence of it, and its failure is a
// defect of the issue that Legion records (doneFailures), never a return of the task (R7).
type completionRead struct {
	evidence   []record.Attestation
	doneFailed []string
}

// passes says whether the read failed done tasks alone: such a report counts as a pass of its step
// (R7), and the defects of its done tasks are all it leaves of the failure.
func (r completionRead) passes() bool {
	return len(r.doneFailed) > 0 && !slices.ContainsFunc(r.evidence, func(a record.Attestation) bool { return a.Verdict == "fail" })
}

// completionAttestations validates the complete read before handoff writes anything. The proof
// is produced by the route's GitHub read, and is fenced against this transaction's source heads,
// step, entry and join attempt. An unchanged joined read needs no second network operation. The
// fences hold for every input, a done one among them; only the evidence of an input that is not
// done is written, and a done input the read failed is answered apart (completionRead).
func completionAttestations(s TaskScope, row record.PhaseRow, run record.Run, fact intake.HandoffComplete, current bool) (completionRead, *intake.Refusal) {
	if !current || s.plan == nil || !s.plan.TaskAttestations || s.walk.Place.Kind != record.PlaceStep {
		if len(fact.FailedTasks) > 0 {
			return completionRead{}, refused("FAILED_TASKS_UNEXPECTED", "this completion attests no current inputs; nothing was recorded").Refusal
		}
		return completionRead{}, nil
	}
	w := s.walk
	inputs := s.plan.AttestedInputs(w.Task, w.Place.Position)
	fails := fact.Verdict == "fail" || fact.Role == claim.RoleReviewer && (len(fact.FailedTasks) > 0 || row.Decision != nil && row.Decision.State == "changes_requested")
	failed, refusal := intake.AttestationReport(s.plan, w.Task, w.Place.Position, fact.FailedTasks, fails)
	if refusal != nil {
		return completionRead{}, refusal
	}
	if fact.Role == claim.RoleReviewer && len(failed) > 0 && row.Decision != nil && row.Decision.State == "approved" {
		return completionRead{}, refused("FAILED_TASKS_NEED_REJECTION", "an approval cannot report failed implementation inputs; nothing was recorded").Refusal
	}
	step, _ := record.StepAt(w.Steps, w.Place)
	if len(inputs) == 0 && step.Type != plan.TypeImplementation {
		return completionRead{}, nil
	}
	if intake.LateAttestationReport(s.plan, w.Task, w.Place.Position, row, run, fact.Commit) {
		return completionRead{}, nil
	}
	if w.Wait != record.StepWaitNone {
		return completionRead{}, refused("ATTESTATION_WAITING", "This step waits for its inputs or its gate. Nothing was recorded.").Refusal
	}
	task, _ := s.plan.TaskOf(w.Task)
	if refusal := rerunPushRefusal(w, task, fact, fails); refusal != nil {
		return completionRead{}, refusal
	}
	expected, ready := s.plan.CompletionInputs(w.Task, w.Place.Position)
	if !ready {
		return completionRead{}, refused("ATTESTATION_INPUT_RUNNING", "An implementation input has not passed at a recorded head. Nothing was recorded.").Refusal
	}
	proof := fact.AttestationRead
	if proof != nil && (proof.Task != w.Task || proof.Position != w.Place.Position || proof.Entry != run.Entry.Entry || proof.Entry != fact.Entry || proof.Attempt != w.JoinAttempt || proof.Head != fact.Commit || !maps.Equal(proof.Inputs, expected)) {
		return completionRead{}, refused("ATTESTATION_STALE_READ", "the ancestry read belongs to another entry, attempt or source head; nothing was recorded").Refusal
	}
	for id, source := range expected {
		if fact.Commit == "" || !(fact.Commit == source || task.JoinedHead == fact.Commit && task.JoinedInputs[id] == source || proof != nil) {
			return completionRead{}, refused("ATTESTATION_OLD_HEAD", fmt.Sprintf("read head %s has no proof that it contains task %s at %s; nothing was recorded", fact.Commit, id, source)).Refusal
		}
	}
	result := completionRead{evidence: make([]record.Attestation, 0, len(inputs))}
	for _, id := range inputs {
		if taskIsDone(s.plan, id) {
			if slices.Contains(failed, id) {
				result.doneFailed = append(result.doneFailed, id)
			}
			continue
		}
		verdict := "pass"
		if fact.Role == claim.RoleReviewer && !fails {
			verdict = "read"
		}
		if slices.Contains(failed, id) {
			verdict = "fail"
		}
		result.evidence = append(result.evidence, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: id, Attester: w.Task,
			Position: w.Place.Position, Entry: run.Entry.Entry, Attempt: w.JoinAttempt, SourceHead: expected[id], ReadHead: fact.Commit,
			Verdict: verdict, Report: fact.HandoffRecord})
	}
	return result, nil
}

// rerunPushRefusal refuses the report of the step at w, a step of task that runs again for a stale
// pass (record.PlanTask.RerunsStale, rerunStale), where the report fails nothing and names a head
// other than the one task's last step passed at (JoinedHead): such a run only reads what changed up
// to that head and pushes no commit (R24), so Legion refuses its pass at a head it pushed, and the
// refusal records nothing. A report that fails goes back as any failure does.
func rerunPushRefusal(w Walk, task record.PlanTask, fact intake.HandoffComplete, fails bool) *intake.Refusal {
	if !task.RerunsStale || fails || fact.Commit == task.JoinedHead {
		return nil
	}
	return refused("RERUN_COMMIT_PUSHED", fmt.Sprintf("Step %d of task %s runs again only to read what changed up to head %s, and pushes no commit: this report names head %s. "+
		"Nothing was recorded. Report at %s, or report a failure where what changed needs a change of the work.",
		w.Place.Position, task.Task, task.JoinedHead, fact.Commit, task.JoinedHead)).Refusal
}

// taskIsDone says whether task id of stored is done: it keeps the verdicts it was done with, so no
// later read writes its evidence, and a read that fails it records a defect of the issue rather
// than returning it (R7).
func taskIsDone(stored *record.StoredPlan, id string) bool {
	task, _ := stored.TaskOf(id)
	return task.State == record.TaskDone
}

func (e *Engine) keepCompletionAttestations(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.HandoffComplete, evidence []record.Attestation) error {
	for _, a := range evidence {
		if err := e.store.PutAttestation(ctx, tx, a); err != nil {
			return err
		}
	}
	if fact.AttestationRead != nil {
		inputs := maps.Clone(fact.AttestationRead.Inputs)
		delete(inputs, s.walk.Task)
		return e.store.SetJoinedHeads(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, fact.Commit, inputs)
	}
	return nil
}

func evidenceOf(evidence []record.Attestation, task, attester string, position int) (record.Attestation, bool) {
	for _, a := range evidence {
		if a.Task == task && a.Attester == attester && a.Position == position {
			return a, true
		}
	}
	return record.Attestation{}, false
}

// attesterCovered checks all inputs of all the task's attesting steps. In particular, B is not
// final while a later re-read of the same joined work can still return it alongside A. A pass that
// a step gave an input covers it only while no later change of the task's work made the pass stale
// (passStale): the task merges, or is done, and the input is done, only once that step passed
// again (rerunStale). It reads an input's state: an input that passed its own steps while a step of
// it runs again for a stale pass (record.StoredPlan.PassedOwnSteps), which the tasks that need it
// start on, covers no task that attests it until it passed again.
func attesterCovered(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	attester, _ := stored.TaskOf(task)
	for _, step := range stored.Steps[task] {
		for _, id := range stored.AttestedInputs(task, step.Position) {
			input, _ := stored.TaskOf(id)
			a, ok := evidenceOf(evidence, id, task, step.Position)
			if !ok || input.PassedHead == "" || id != task && !input.State.StepsPassed() ||
				a.SourceHead != input.PassedHead || a.Verdict != "pass" || a.ReadHead == "" || passStale(attester, input, a) {
				return false
			}
		}
	}
	return true
}

// passStale says whether a, the pass a step of attester gave input, went stale (R24): attester's
// work changed after the head the pass read. The head that holds that work's latest change is
// attester's joined head (record.PlanTask.JoinedHead): the head of the last read one of its steps
// proved, which the pass of its last step moves to the head that step passed at, and a merge forward
// of that head moves to the head the merge left once that step passed (moveJoinedHeadToLanded).
// A commit of another step that attests, a join of another task's work and a merge of the base each
// move it, and each makes the pass stale, unless every commit after the pass's head is a merge of
// the base that resolved no conflict (cleanMainMerge). attester is input itself where it implements,
// and a task that implements none attests the work of its inputs on its own branch, which its later
// steps' commits change (R26). A pass of an input that is done never goes stale: a done task keeps
// the verdicts it was done with, and no later read writes its evidence (R7).
func passStale(attester, input record.PlanTask, a record.Attestation) bool {
	return input.State != record.TaskDone && attester.JoinedHead != "" && a.ReadHead != attester.JoinedHead &&
		!cleanMainMerge(attester, a.ReadHead, attester.JoinedHead)
}

// cleanMainMerge says whether every commit of task's work after head from, up to head to, is a merge
// of the base into the task that resolved no conflict: such a merge changes none of the work a pass
// read, so it makes no pass stale (R24). Nothing reads that yet, so it answers false, and every later
// commit makes a pass stale, a forward merge of the base among them, which runs its step again. The
// read of the commits between the two heads, of whether each is a merge of the base, and of whether
// that merge resolved a conflict, fills it.
func cleanMainMerge(task record.PlanTask, from, to string) bool {
	return false
}

// staleStepPass is the pass of the first step of task, and of the first input that step attests,
// that went stale (passStale), and false where each such pass stands. Only a pass of an input's work
// as its last implementation passed it counts: a pass of an earlier implementation read other work,
// which no later step's commit changed, and attesterCovered refuses it as a pass of no work that
// stands now.
func staleStepPass(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (record.Attestation, bool) {
	for _, step := range stored.Steps[task.Task] {
		for _, id := range stored.AttestedInputs(task.Task, step.Position) {
			input, _ := stored.TaskOf(id)
			a, ok := evidenceOf(evidence, id, task.Task, step.Position)
			if ok && a.Verdict == "pass" && a.SourceHead == input.PassedHead && passStale(task, input, a) {
				return a, true
			}
		}
	}
	return record.Attestation{}, false
}

// A co-read input remains returnable until every attester of that read's inputs has passed.
// Otherwise B could become done while another attester returns A, after which C must re-read
// A and B and can still discover a failure in B.
func taskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	required := map[string]bool{task: true}
	for grew := true; grew; {
		grew = false
		for _, attester := range stored.Tasks {
			if !slices.ContainsFunc(stored.Steps[attester.Task], record.AttestingStep) {
				continue
			}
			inputs := []string{attester.Task}
			if !stored.Implements(attester.Task) {
				inputs = stored.ImplementationInputs(attester.Task)
			}
			if !slices.ContainsFunc(inputs, func(id string) bool { return required[id] }) {
				continue
			}
			if !attesterCovered(stored, attester.Task, evidence) {
				return false
			}
			for _, id := range inputs {
				if !required[id] {
					required[id], grew = true, true
				}
			}
		}
	}
	return true
}

func inputsDone(stored *record.StoredPlan, task record.PlanTask) bool {
	for _, id := range task.Needs {
		need, ok := stored.TaskOf(id)
		if !ok || need.State != record.TaskDone {
			return false
		}
	}
	return true
}

func joinedCurrent(stored *record.StoredPlan, task record.PlanTask) bool {
	inputs, ready := stored.JoinInputs(task.Task)
	if !ready {
		return false
	}
	for id, head := range inputs {
		if task.JoinedInputs[id] != head && task.JoinedHead != head {
			return false
		}
	}
	return true
}

// ownHeadCovered accepts a trusted ancestry read or the task's recorded merge at its last
// own-step head. The recorded merge still proves that head after GitHub deletes its branch.
func ownHeadCovered(task record.PlanTask, pr *record.PullRequest) bool {
	return task.JoinedHead != "" && (task.JoinedInputs["head:"+task.Task] == task.JoinedHead ||
		pr != nil && pr.State == record.PullRequestMerged && pr.HeadSHA == task.JoinedHead)
}

// A final head is the head of the last own-step pass, not a branch tip an ancestry read found.
func (e *Engine) passedHeadCurrent(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	if task.JoinedHead == "" {
		return false, nil
	}
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return (pr == nil || pr.HeadSHA == task.JoinedHead) && ownHeadCovered(task, pr), err
}

func (e *Engine) finishAttested(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	for {
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil || stored == nil || !stored.TaskAttestations {
			return err
		}
		evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		changed := false
		if err := e.tellAttestedHeads(ctx, tx, issue, stored, evidence); err != nil {
			return err
		}
		for _, task := range stored.Tasks {
			if task.State == record.TaskPassed {
				if err := e.queueAttestationRead(ctx, tx, issue, stored, task, evidence); err != nil {
					return err
				}
			}
			if task.State != record.TaskPassed || !inputsDone(stored, task) || !joinedCurrent(stored, task) ||
				!taskAttested(stored, task.Task, evidence) || !attesterCovered(stored, task.Task, evidence) ||
				!containsAttestationHeads(stored, task, evidence) {
				continue
			}
			current, err := e.passedHeadCurrent(ctx, tx, issue, stored, task)
			if err != nil {
				return err
			}
			if !current {
				continue
			}
			s, _ := scopeOn(issue, stored, task.Task)
			if err := e.moveTask(ctx, tx, &s, phase.Done, task.Place, record.TaskDone); err != nil {
				return err
			}
			if _, err := e.putScope(ctx, tx, &s); err != nil {
				return err
			}
			changed = true
		}
		if !changed {
			return nil
		}
	}
}

// approveAttestation records the final reviewer evidence before transition can open the sink's
// gate. A review of another head is not a read of the joined inputs, even if GitHub moves its
// commit_id. A route-time comparison may prove a changed read, but only on this entry/attempt.
// A done input keeps the evidence it was done with, so the approval neither needs nor writes it.
func (e *Engine) approveAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow) (bool, error) {
	inputs := s.plan.AttestedInputs(s.walk.Task, s.walk.Place.Position)
	if len(inputs) == 0 {
		return true, nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, s.issue.Tree); err != nil || lingers {
		return false, err
	}
	if row.Decision == nil || row.Decision.Head == "" || s.walk.Wait != record.StepWaitNone {
		return false, nil
	}
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, err
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return false, err
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	var approvals []record.Attestation
	for _, id := range inputs {
		if taskIsDone(s.plan, id) {
			continue
		}
		input, _ := s.plan.TaskOf(id)
		head := row.Decision.Head
		a, read := evidenceOf(evidence, id, task.Task, task.Place.Position)
		if read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.Verdict == "fail" {
			return false, nil
		}
		read = read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.SourceHead == input.PassedHead && a.ReadHead == head && a.Verdict == "read"
		constructed := head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[id] == input.PassedHead
		if input.PassedHead == "" || id != task.Task && !s.plan.PassedOwnSteps(input) || !constructed && !read {
			return false, nil
		}
		approvals = append(approvals, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: id, Attester: task.Task,
			Position: task.Place.Position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: "pass", Report: row.HandoffRecord})
	}
	for _, a := range approvals {
		if err := e.store.PutAttestation(ctx, tx, a); err != nil {
			return false, err
		}
	}
	return true, nil
}

func failedInputs(stored *record.StoredPlan, task record.PlanTask, entry int64, evidence []record.Attestation) []string {
	var failed []string
	for _, id := range stored.AttestedInputs(task.Task, task.Place.Position) {
		a, ok := evidenceOf(evidence, id, task.Task, task.Place.Position)
		if ok && a.Verdict == "fail" && a.Entry == entry && a.Attempt == task.JoinAttempt {
			failed = append(failed, id)
		}
	}
	return failed
}

// returnAttested returns each input that s's task, a task that attests its inputs and implements
// none, failed in its step's run (failedInputs), with that step's report, to the input's last
// implementation step (R24), and holds s's task at its step's gate (waitAttestation) until the
// input passed again. An input returns where it passed its own steps
// (record.StoredPlan.PassedOwnSteps): it passed, or it implements and its last step passed while a
// step of it runs again for a stale pass. That rerun's run, unreported, ends at the return as R16
// ends a step (openStaleRerun, endStaleRerun). An input that runs its steps again because another
// return sent it back is not started twice.
func (e *Engine) returnAttested(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow) error {
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return err
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.workPhase()))
	if err != nil {
		return err
	}
	failed := failedInputs(s.plan, task, run.Entry.Entry, evidence)
	if len(failed) == 0 {
		return fmt.Errorf("return inputs of task %s: the failure identifies no failed input", task.Task)
	}
	if err := e.waitAttestation(ctx, tx, s, trigger, row); err != nil {
		return err
	}
	for _, id := range failed {
		a, _ := evidenceOf(evidence, id, task.Task, task.Place.Position)
		if err := e.tellInputHead(ctx, tx, s.issue, s.plan, id, a.SourceHead, "failed", a.ReadHead); err != nil {
			return err
		}
	}
	for _, id := range failed {
		current, err := e.store.Issue(ctx, tx, s.issue.Key)
		if err != nil {
			return err
		}
		stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
		if err != nil {
			return err
		}
		input, _ := stored.TaskOf(id)
		if input.State == record.TaskDone || !stored.PassedOwnSteps(input) {
			// Another attester already returned this input. Never start it twice.
			continue
		}
		step, ok := record.StepOfPlace(stored.Steps[id], record.TaskPlace{Kind: record.PlaceRetro})
		if !ok {
			return fmt.Errorf("return attested task %s: its recorded steps have no implementation", id)
		}
		back, _ := scopeOn(*current, stored, id)
		rerun, reruns, err := e.openStaleRerun(ctx, tx, back)
		if err != nil {
			return err
		}
		pr, err := e.scopePullRequestRow(ctx, tx, back)
		if err != nil {
			return err
		}
		to := plan.RunsAs(step.Role)
		open, _, err := e.childrenHoldingTaskStart(ctx, tx, back, to)
		if err != nil {
			return err
		}
		if err := e.recordPass(ctx, tx, back, s.at(), to, pr, len(open) > 0); err != nil {
			return err
		}
		if trigger == TriggerReviewRejected {
			if err := e.recordRound(ctx, tx, back.issue, back.walk, pr, open); err != nil {
				return err
			}
		}
		why := fmt.Sprintf("task %s step %d failed input %s at %s: %s", task.Task, task.Place.Position, id, input.PassedHead, attestationReport(s.issue, row))
		target := record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
		// The rerun's end is named after the move, which names the end of the step it leaves, and
		// before the start, whose settle writes the end of each run the move left (settleStart).
		if len(open) > 0 {
			if err := e.holdForChildren(ctx, tx, back, TriggerBackward, to, target, row, pr, why, open, back.walk.endingRole(back.at())); err != nil {
				return err
			}
			if reruns {
				if err := e.endStaleRerun(ctx, tx, *current, rerun, target, why); err != nil {
					return err
				}
			}
			continue
		}
		from, _, err := e.arrive(ctx, tx, &back, TriggerBackward, to, target, nil, row, pr, why)
		if err != nil {
			return err
		}
		if reruns {
			if err := e.endStaleRerun(ctx, tx, *current, rerun, target, why); err != nil {
				return err
			}
		}
		if err := e.startMove(ctx, tx, back, pr, moveStart{into: to, role: claim.Role(step.Role),
			start: record.WaitedStart{StepWaitFrom: from, StartMovedBack: true, StartReport: startReport(s.issue, row), StartReason: why}}); err != nil {
			return err
		}
	}
	return nil
}

// rerunEndedSource is the source of the processed mark of each run that ran again for a stale pass
// until a return of its task ended it (endStaleRerun), under the run's key (rerunEndedKey): the mark
// makes the tell of its agent once, and it is what refuses the run's later report
// (rerunEndedRefusal). No sweep removes a processed mark, so the refusal stands for good.
const rerunEndedSource = "rerun-ended"

// rerunEndedKey is the key of the run ref names under rerunEndedSource: its issue, generation, task,
// kind, place and count of starts, which name one run.
func rerunEndedKey(ref record.StepRef) string {
	return fmt.Sprintf("%s:%d:%s:%s:%d:%d", ref.Issue(), ref.Generation(), ref.Place().Task, ref.Kind(), ref.Position(), ref.Starts())
}

// staleRerun is a run of a step of a task that runs again for a stale pass (rerunStale) and has not
// reported: the step the task stands in, and the run open there. A return of the task ends it
// (endStaleRerun).
type staleRerun struct {
	step standing
	run  record.Run
}

// openStaleRerun is the run of the step s's task stands in where that step runs again for a stale
// pass (record.PlanTask.RerunsStale), read before a return moves the task (returnAttested), and
// false where no such run is open: the task runs no step again, or nothing of the step started, as
// for a step that waits for its agent or its join, or whose start the issue's wait on open children
// holds (standingStep). The rerun has not reported: its report moves the task off the step
// (rerunPassed, or a failure's return).
func (e *Engine) openStaleRerun(ctx context.Context, tx pgx.Tx, s TaskScope) (staleRerun, bool, error) {
	if task, _ := s.plan.TaskOf(s.walk.Task); !task.RerunsStale {
		return staleRerun{}, false, nil
	}
	step, ok := standingStep(s)
	if !ok {
		return staleRerun{}, false, nil
	}
	run, found, err := e.store.LatestRun(ctx, tx, s.issue.Key, step.place)
	if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != s.issue.Generation {
		return staleRerun{}, false, err
	}
	return staleRerun{step: step, run: run}, true, nil
}

// endStaleRerun ends rerun, a run of a step of a task of issue that ran again for a stale pass and
// had not reported when a return moved the task to target (returnAttested), as R16 ends a step (root
// R24). The fact's settle writes its end stopped, returning nowhere (nameEnd, which replaces the end
// the return's move named, since that run neither failed nor sent the work back), as it writes a
// stopped task's. Its step keeps the pass it had: that pass went stale, so the step runs again at the
// head that holds the rework once the task's last step passed again (settleAttestations,
// rerunStale). Its agent keeps its process and its session: nothing stops or relaunches it, and a
// start of the run still queued at its claim no longer stands (record.Store.StepStands), so the
// supervisor drops it unsent. The agent is told once, on its own claim, that the run ended and why
// (record.CapPrompt, as tellInputHead tells an agent), and the mark of that tell (rerunEndedSource)
// refuses the run's later report (rerunEndedRefusal). why is the return's reason.
func (e *Engine) endStaleRerun(ctx context.Context, tx pgx.Tx, issue record.Issue, rerun staleRerun, target record.TaskPlace, why string) error {
	if err := e.nameEnd(ctx, issue, rerun.step, stepStopped); err != nil {
		return err
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, rerunEndedSource, rerunEndedKey(rerun.run.Ref))
	if err != nil || !fresh {
		return err
	}
	task := rerun.run.Ref.Place().Task
	body := fmt.Sprintf("Legion ended your run of step %d of task %s of %s, which ran again for a stale pass: task %s returned to step %d, because %s. "+
		"Your session is unchanged. Stop the work of that run: Legion takes no report of it (RERUN_ENDED). "+
		"Your step keeps the pass it had, and runs again at the head that holds the rework once the task's last step passes again.",
		rerun.run.Ref.Position(), task, issue.Key, task, target.Position, why)
	return e.enqueue(ctx, tx, issue.Key, record.CapPrompt{Role: rerun.run.Role, Claim: rerun.run.Claim, Body: body})
}

// rerunEndedRefusal is the 409 RERUN_ENDED refusal of fact, a report of ref, the run its claim runs
// or last ran (reportedRun), where a return of its task ended that run while its step ran again for
// a stale pass (endStaleRerun), and nil for every other report. Legion takes no report of such a run
// (root R24): the refusal moves nothing, and handoff keeps the handoff record the report names as the
// role's last one (spendLateHandoff), so the step's next run writes a handoff of its own. Only a run
// of a step of a run that selects task attestation can be such a run.
func (e *Engine) rerunEndedRefusal(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.HandoffComplete, ref record.StepRef) (*intake.Refusal, error) {
	if ref.Kind() != record.PlaceStep || s.plan == nil || !s.plan.TaskAttestations {
		return nil, nil
	}
	ended, err := e.store.Processed(ctx, tx, rerunEndedSource, rerunEndedKey(ref))
	if err != nil || !ended {
		return nil, err
	}
	task := ref.Place().Task
	message := fmt.Sprintf("Step %d of task %s of %s ran again for a stale pass, and a return of task %s ended that run: Legion takes no report of it. "+
		"This report moved nothing. The step keeps the pass it had, and runs again in this session at the head that holds the rework once the task's last step passes again.",
		ref.Position(), task, s.issue.Key, task)
	if fact.HandoffRecord != "" {
		message += " Its handoff record counts as used, so the next run of this step writes a handoff of its own."
	}
	return &intake.Refusal{Status: 409, Code: "RERUN_ENDED", Message: message}, nil
}

func (e *Engine) waitAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow) error {
	if s.walk.Wait == record.StepWaitAttestation {
		return nil
	}
	if err := e.nameMoveEnd(ctx, s, trigger, stepSite{}, row); err != nil {
		return err
	}
	since := e.now()
	if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitAttestation, &since); err != nil {
		return err
	}
	s.walk.Wait, s.walk.WaitSince = record.StepWaitAttestation, &since
	_, err := e.putScope(ctx, tx, &s)
	return err
}

func passTrigger(w Walk) TriggerKind {
	switch w.placePhase() {
	case phase.Implementing:
		return TriggerImplementationReady
	case phase.Planning:
		return TriggerPlannerCompleted
	case phase.Testing:
		return TriggerTesterPassed
	case phase.Reviewing:
		return TriggerReviewApproved
	case phase.Accepting:
		return TriggerSignOff
	default:
		return TriggerStepPassed
	}
}

// requeueJoin never starts a second session. It uses the normal join/start boundary and carries
// the waiting start unchanged, including its report. A superseded fact starts nothing.
func (e *Engine) requeueJoin(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) error {
	s, _ := scopeOn(issue, stored, task.Task)
	attempt, err := e.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, task.Task, e.now())
	if err != nil {
		return err
	}
	s.walk.Wait, s.walk.JoinAttempt = record.StepWaitJoin, attempt
	return e.start(ctx, tx, s, s.walk.endingRole(s.walk.placePhase()), task.WaitedStart, taskPull{})
}

func firstAttestingPlace(stored *record.StoredPlan, task string) record.TaskPlace {
	for _, step := range stored.Steps[task] {
		if record.AttestingStep(step) {
			return record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
		}
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: 1}
}

// rejoinAttester takes task, a task that attests its inputs and implements none, back to its first
// step that attests, to read again the inputs its last join read: an input that changed since made
// the pass of each of its steps stale, or an input its report failed was repaired. Its start says
// which inputs changed, at the head the join read and the head each stands at now (changedInputs).
func (e *Engine) rejoinAttester(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) error {
	s, _ := scopeOn(issue, stored, task.Task)
	place := firstAttestingPlace(stored, task.Task)
	if stored.Implements(task.Task) {
		return fmt.Errorf("task %s implements its own work and cannot restart for changed inputs", task.Task)
	}
	to := plan.RunsAs(stored.Steps[task.Task][place.Position-1].Role)
	open, pr, err := e.childrenHoldingTaskStart(ctx, tx, s, to)
	if err != nil {
		return err
	}
	counts := task.Counts
	counts.Pass++
	if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task.Task, counts); err != nil {
		return err
	}
	if len(open) > 0 {
		if err := e.holdForChildren(ctx, tx, s, TriggerBackward, to, place, record.PhaseRow{}, pr,
			"read the corrected joined inputs", open, s.walk.endingRole(s.at())); err != nil {
			return err
		}
		_, err := e.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, task.Task, e.now())
		return err
	}
	from, _, err := e.arrive(ctx, tx, &s, TriggerBackward, to, place, nil, record.PhaseRow{}, nil, "read the corrected joined inputs")
	if err != nil {
		return err
	}
	attempt, err := e.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, task.Task, e.now())
	if err != nil {
		return err
	}
	s.walk.Wait, s.walk.JoinAttempt = record.StepWaitJoin, attempt
	reason := "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."
	if changed := changedInputs(stored, task); changed != "" {
		reason = "This step runs again on what changed since its last read: " + changed + ". " + reason
	}
	return e.startMove(ctx, tx, s, nil, moveStart{into: to, role: s.walk.endingRole(to), start: record.WaitedStart{
		StepWaitFrom: from, StartMovedBack: true, StartReason: reason}})
}

// changedInputs says which of the inputs of task, a task that attests, moved since its last join
// (joinedCurrent): each input whose head the join did not read, by the head the join read and the
// head it stands at now, in the order of its key; "" where none moved or an input runs.
func changedInputs(stored *record.StoredPlan, task record.PlanTask) string {
	inputs, ready := stored.JoinInputs(task.Task)
	if !ready {
		return ""
	}
	var changed []string
	for _, id := range slices.Sorted(maps.Keys(inputs)) {
		head := inputs[id]
		if task.JoinedInputs[id] == head || task.JoinedHead == head {
			continue
		}
		name := "task " + id
		if work, ok := strings.CutPrefix(id, "work:"); ok {
			name = "the work of task " + work
		}
		if read := task.JoinedInputs[id]; read != "" {
			changed = append(changed, fmt.Sprintf("%s moved from %s to %s", name, read, head))
		} else {
			changed = append(changed, fmt.Sprintf("%s now stands at %s", name, head))
		}
	}
	return strings.Join(changed, "; ")
}

// rerunStale runs again the step whose pass stale is: the pass a step of task gave an input, task's
// own work where task implements, before a later change of task's work made it stale, found once
// task's last step passed (settleAttestations, R24). A step whose role the deployment no longer
// defines starts no role: the task stops where it stands, naming that step, as a move into such a
// step stops it (stopLostRole). Otherwise the task moves back to that step, a move that is no
// return, so no count of returns moves, and the step's agent, the agent that gave the pass, starts
// it in its own session as each start of the step does (R6). Where the step is the task's last,
// whose pass a merge forward made stale (moveJoinedHeadToLanded), the task stands at it already,
// and its start ends the wait at the gate. The start says what changed: the head the pass read, and
// the head task's work stands at now, which the run reads up to and where it pushes no commit
// (staleRerunReason). The task is marked as standing at such a step (record.PlanTask.RerunsStale),
// so the completion refuses a pass of the run at any other head (completionAttestations) and the
// pass of a step before the last takes the task back to its last step (rerunPassed). An open
// Dispatch child that holds the start holds it as it holds any start (holdForChildren).
func (e *Engine) rerunStale(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, stale record.Attestation) error {
	s, _ := scopeOn(issue, stored, task.Task)
	place := record.TaskPlace{Kind: record.PlaceStep, Position: stale.Position}
	if lost, ok := s.walk.lostAt(place, e.cfg.Deployment); ok {
		return e.stopLostRole(ctx, tx, s, lost, stepStopped)
	}
	if s.walk.Place == place && s.walk.Wait != record.StepWaitNone {
		if err := e.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, task.Task, record.StepWaitNone, nil); err != nil {
			return err
		}
		s.walk.Wait, s.walk.WaitSince = record.StepWaitNone, nil
	}
	to := plan.RunsAs(stored.Steps[task.Task][stale.Position-1].Role)
	reason := staleRerunReason(task, stale)
	open, pr, err := e.childrenHoldingTaskStart(ctx, tx, s, to)
	if err != nil {
		return err
	}
	if len(open) > 0 {
		if err := e.holdForChildren(ctx, tx, s, TriggerStalePass, to, place, record.PhaseRow{}, pr, reason, open, s.walk.endingRole(s.at())); err != nil {
			return err
		}
		return e.store.MarkRerunsStale(ctx, tx, issue.Key, issue.Generation, task.Task)
	}
	from, _, err := e.arrive(ctx, tx, &s, TriggerStalePass, to, place, nil, record.PhaseRow{}, pr, "")
	if err != nil {
		return err
	}
	if err := e.store.MarkRerunsStale(ctx, tx, issue.Key, issue.Generation, task.Task); err != nil {
		return err
	}
	return e.startMove(ctx, tx, s, pr, moveStart{into: to, role: s.walk.endingRole(to), start: record.WaitedStart{
		StepWaitFrom: from, StartMovedBack: true, StartReason: reason}})
}

// staleRerunReason is what the start of the step that gave stale, a pass that went stale, tells its
// agent where the step runs again (rerunStale): that it runs again, the head its pass read and the
// head task's work stands at now, which holds the later change, so it reads what changed between
// the two; and that a run that only reads pushes no commit, a pass at any other head being refused,
// while a change the work needs goes back as a failure (R24, R26).
func staleRerunReason(task record.PlanTask, stale record.Attestation) string {
	return fmt.Sprintf("Step %d of task %s runs again: its pass read head %s, and a later commit of the task's work made that pass stale, "+
		"so read what changed from %s to %s, the head the task's work stands at now. "+
		"A run that only reads what changed pushes no commit, and Legion refuses a pass of this run at any head but %s; "+
		"where what changed needs a change of the work, report a failure",
		stale.Position, task.Task, stale.ReadHead, stale.ReadHead, task.JoinedHead, task.JoinedHead)
}

// moveJoinedHeadToLanded moves the joined head of s's task, the head its work stands at
// (record.PlanTask.JoinedHead), to landed, where a merge forward of that head landed there
// (mergeForwardLanded): asked is that merge forward, which the implementer or the merger made,
// never a commit of a step that only reads. It moves it where the merge changed work that a pass
// read after the task's last step passed (R24): where a step of the task runs again for a stale pass
// (record.PlanTask.RerunsStale), and where the task's last step passed, so the task is passed or
// waits at that step's gate (record.StepWaitAttestation). A task that implements none also waits at
// its step while an input it failed is repaired (returnAttested); its inputs then are not the ones
// it joined (joinedCurrent), and it reads them again from its first step once they pass
// (rejoinAttester), so the merge moves nothing there. The pass of each step read the head the merge
// replaced, so each went stale, the last step's among them, and the fact's settle runs the earliest
// again (settleAttestations, rerunStale) before the task merges, is done, or, where it implements
// none, starts the tasks that need it:
// no step passes a merge that resolved a conflict unread. Until a read of a merge's conflicts fills
// cleanMainMerge, a merge of the base that resolved none makes them stale too. A rerun's report at
// landed then passes, its report at the head the merge replaced is refused as any report of a
// merged-forward head is (mergedForwardRefusal), and a commit of its own above either is still
// refused (rerunPushRefusal). A task in merging stands at no step, so a merge forward that lands
// there moves nothing here.
func (e *Engine) moveJoinedHeadToLanded(ctx context.Context, tx pgx.Tx, s TaskScope, asked record.MergeForward, landed string) error {
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok || !s.plan.TaskAttestations || asked.Head != task.JoinedHead || landed == task.JoinedHead {
		return nil
	}
	lastPassed := task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation &&
		task.Place == record.TaskPlace{Kind: record.PlaceStep, Position: len(s.walk.Steps)} &&
		(s.plan.Implements(task.Task) || joinedCurrent(s.plan, task))
	if !task.RerunsStale && !lastPassed {
		return nil
	}
	return e.store.SetJoinedHeads(ctx, tx, s.issue.Key, s.issue.Generation, task.Task, landed, task.JoinedInputs)
}

// rerunPassed takes s's task, whose step before its last ran again for a stale pass and passed
// (rerunStale), back to its last step, which passed before the rerun, rather than on to the step
// after it: the run read the head the task's work stands at and pushed nothing (rerunPushRefusal),
// so the pass of each later step that read that head still stands. The run ends passed with its
// report (arrive), and the task waits at its last step's gate (waitAttestation), where the fact's
// settle reads it again (settleAttestations): it runs the next step whose pass is stale, or passes
// the last step again, which takes the task to its merge, or to its done where it does not merge,
// once the gate holds.
func (e *Engine) rerunPassed(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, handoff record.PhaseRow, pr *record.PullRequest) error {
	last := record.TaskPlace{Kind: record.PlaceStep, Position: len(s.walk.Steps)}
	if _, _, err := e.arrive(ctx, tx, &s, trigger, record.PhaseAt(s.walk.Line, last, record.TaskRunning), last, nil, handoff, pr, ""); err != nil {
		return err
	}
	return e.waitAttestation(ctx, tx, s, trigger, handoff)
}

// settleAttestations is run for every relevant fact, including boot/replay and late head facts.
// It promotes passed work, re-joins suspended readers, runs again each step of a task whose pass
// went stale once the task's last step passed, and rechecks the sink before any merge move.
func (e *Engine) settleAttestations(ctx context.Context, tx pgx.Tx, keys []string) error {
	for _, key := range keys {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil || !record.InWorkflow(*issue) {
			continue
		}
		lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
		if err != nil {
			return err
		}
		if lingers {
			continue
		}
		if err := e.finishAttested(ctx, tx, *issue); err != nil {
			return err
		}
		stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored == nil || !stored.TaskAttestations {
			continue
		}
		evidence, err := e.store.Attestations(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		for _, task := range stored.Tasks {
			_, inputsReady := stored.JoinInputs(task.Task)
			if !stored.Implements(task.Task) && inputsReady && (task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitNone &&
				len(task.JoinConflicts) == 0 && !task.JoinUnmerged) && !joinedCurrent(stored, task) {
				if err := e.rejoinAttester(ctx, tx, *issue, stored, task); err != nil {
					return err
				}
				continue
			}
			// A task whose last step passed runs each of its steps whose pass a later change of its
			// work made stale again before it merges or is done (R24, R13): the earliest first, in the
			// session of the agent that gave the pass (rerunStale). Its gate holds while one is stale
			// (attesterCovered). A task that implements none and whose inputs moved since its join
			// reads them again from its first step instead (rejoinAttester, above or below).
			if (stored.Implements(task.Task) || joinedCurrent(stored, task)) && (task.State == record.TaskPassed ||
				task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation) {
				if stale, ok := staleStepPass(stored, task, evidence); ok {
					if err := e.rerunStale(ctx, tx, *issue, stored, task, stale); err != nil {
						return err
					}
					continue
				}
			}
			if task.State != record.TaskRunning || task.StepWait != record.StepWaitAttestation || !inputsReady {
				continue
			}
			s, _ := scopeOn(*issue, stored, task.Task)
			if record.StartHeldByChildren(*issue, stored, task.Task, s.walk.placePhase()) {
				continue
			}
			role := s.walk.endingRole(s.walk.placePhase())
			row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, role)
			if err != nil {
				return err
			}
			if row.Role == claim.RoleReviewer && !row.Completed() &&
				(row.Decision == nil || row.Decision.State != "approved" || row.Decision.Person) {
				// Only the reviewer's own approval can precede its report. Rejections keep
				// their entry until the first report is delivered to the returned work.
				continue
			}
			rejected := row.Verdict == "fail" || row.Decision != nil && row.Decision.State == "changes_requested"
			// A report that failed done tasks alone passed its step and returned nothing (R7): it
			// waits here for the merge's barrier as any pass does, its raw failure and an
			// undecided or rejected round notwithstanding.
			passedOnDone := false
			if rejected || role == claim.RoleReviewer {
				done, err := e.passedOnDoneWork(ctx, tx, s, role)
				if err != nil {
					return err
				}
				passedOnDone = len(done) > 0
			}
			if !stored.Implements(task.Task) && (rejected && !passedOnDone || !joinedCurrent(stored, task)) {
				if err := e.rejoinAttester(ctx, tx, *issue, stored, task); err != nil {
					return err
				}
				continue
			}
			pr, err := e.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return err
			}
			if at := s.walk.placePhase(); at == phase.Reviewing && !passedOnDone && e.reviewRound(at, row, pr).outcome != roundApproved {
				continue
			}
			if err := e.transition(ctx, tx, s, passTrigger(s.walk), record.TaskPlace{}, row, pr, ""); err != nil {
				return err
			}
		}
	}
	return nil
}

// mergeAttested runs before arrive: a move can take an already-merged PR and start its retro.
func (e *Engine) mergeAttested(ctx context.Context, tx pgx.Tx, s *TaskScope) (bool, error) {
	if s.plan == nil || !s.plan.TaskAttestations {
		return true, nil
	}
	if err := e.finishAttested(ctx, tx, s.issue); err != nil {
		return false, err
	}
	stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return false, err
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return false, err
	}
	s.plan = stored
	for _, task := range stored.Tasks {
		if task.Task != s.walk.Task && task.State != record.TaskDone {
			return false, nil
		}
	}
	task, _ := stored.TaskOf(s.walk.Task)
	if err := e.queueAttestationRead(ctx, tx, s.issue, stored, task, evidence); err != nil {
		return false, err
	}
	current, err := e.passedHeadCurrent(ctx, tx, s.issue, stored, task)
	return current && inputsDone(stored, task) && joinedCurrent(stored, task) &&
		taskAttested(stored, task.Task, evidence) && attesterCovered(stored, task.Task, evidence) &&
		containsAttestationHeads(stored, task, evidence), err
}

// reviewRejection is what a rejected review of an attesting step comes to (rejectedAttestation).
type reviewRejection int

const (
	// rejectionWaits moves nothing yet: the review names no failed input, or reads another head,
	// or its done-only failure waits for the reviewer's completion that reports it.
	rejectionWaits reviewRejection = iota
	// rejectionReturns returns each failed input that is not done (returnAttested).
	rejectionReturns
	// rejectionPasses passes the step: the review failed done tasks alone (R7). Its failures are
	// the defects of those done tasks (doneFailures), which recordDoneFailures records where no
	// defect records them yet.
	rejectionPasses
)

// rejectedAttestation reads a review of s's task's attesting step that requested changes, row
// being its reviewer's row. A failed input that is not done returns (rejectionReturns). A review
// whose run already failed done tasks alone passed its step (passedOnDoneWork), and passes it
// again (rejectionPasses), as at the merge's barrier. A review of one input that is done fails it
// with no return: once the reviewer completed the read, the review passes the step with that
// failure's defect; before, it waits for the completion, which reports the failure itself
// (handoff). A review of several inputs that names none asks the reviewer to name them
// (clarifyAttestationFailure).
func (e *Engine) rejectedAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow) (reviewRejection, []doneFailure, error) {
	task, _ := s.plan.TaskOf(s.walk.Task)
	inputs := s.plan.AttestedInputs(task.Task, task.Place.Position)
	if len(inputs) == 0 {
		return rejectionReturns, nil, nil
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return rejectionWaits, nil, err
	}
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return rejectionWaits, nil, err
	}
	failed := failedInputs(s.plan, task, run.Entry.Entry, evidence)
	if len(failed) > 0 && row.Decision != nil {
		for _, id := range failed {
			a, _ := evidenceOf(evidence, id, task.Task, task.Place.Position)
			input, _ := s.plan.TaskOf(id)
			if a.ReadHead != row.Decision.Head || a.SourceHead != input.PassedHead {
				return rejectionWaits, nil, nil
			}
		}
		return rejectionReturns, nil, nil
	}
	recorded, err := e.passedOnDoneWork(ctx, tx, s, claim.RoleReviewer)
	if err != nil {
		return rejectionWaits, nil, err
	}
	if len(recorded) > 0 {
		// A review's read names the head of its decision, GitHub's full commit, before the head its
		// completion reported.
		head := row.HandoffCommit
		if row.Decision != nil && row.Decision.Head != "" {
			head = row.Decision.Head
		}
		return rejectionPasses, doneFailures(s.issue, s.plan, task, claim.RoleReviewer, run, head, recorded, row), nil
	}
	if len(inputs) != 1 || row.Decision == nil {
		if row.Decision != nil {
			if err := e.clarifyAttestationFailure(ctx, tx, s, row, inputs); err != nil {
				return rejectionWaits, nil, err
			}
		}
		return rejectionWaits, nil, nil
	}
	input, _ := s.plan.TaskOf(inputs[0])
	head := row.Decision.Head
	if input.PassedHead == "" || !(head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[input.Task] == input.PassedHead) {
		return rejectionWaits, nil, nil
	}
	if taskIsDone(s.plan, input.Task) {
		if !row.Completed() {
			return rejectionWaits, nil, nil
		}
		return rejectionPasses, doneFailures(s.issue, s.plan, task, claim.RoleReviewer, run, head, inputs, row), nil
	}
	err = e.store.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation,
		Task: input.Task, Attester: task.Task, Position: task.Place.Position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt,
		SourceHead: input.PassedHead, ReadHead: head, Verdict: "fail", Report: row.HandoffRecord})
	if err != nil {
		return rejectionWaits, nil, err
	}
	return rejectionReturns, nil, nil
}

// passReviewOfDoneWork passes the review step s's task stands at, whose rejection failed done tasks
// alone (rejectionPasses), as its round's approval would pass it (passTrigger): no review approved
// it, and its rejection stays on the reviewer's row. It first records failures, the defects of the
// rejection's done tasks (recordDoneFailures); where that record is refused (the issue's bound of
// open reported defects, or a head that is no full commit), the step does not pass, nothing of the
// review is recorded, and the architect is told why (tellDoneFailuresRefused). The move's reason
// says why the step passed (doneOnlyPassReason). It answers whether the step moved, as
// settleReview does.
func (e *Engine) passReviewOfDoneWork(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, pr *record.PullRequest, failures []doneFailure, by string) (bool, error) {
	refusal, err := e.recordDoneFailures(ctx, tx, &s, failures)
	if err != nil {
		return false, err
	}
	if refusal != nil {
		return false, e.tellDoneFailuresRefused(ctx, tx, s, refusal, by)
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	targets := make([]string, len(failures))
	for i, failure := range failures {
		targets[i] = failure.target
	}
	return true, e.transition(ctx, tx, s, passTrigger(s.walk), record.TaskPlace{}, row, pr, doneOnlyPassReason(task, claim.RoleReviewer, targets))
}

// doneOnlyPassReason is the reason of the move that passes the step task stands at, which role
// works, on a report that failed done tasks alone, targets (R7): the next step's start names it
// (record.WaitedStart.StartReason), as does the cause of a hold of that start (heldCause), so the
// next role reads the raw verdict the step's row keeps as the failure of done tasks it was.
func doneOnlyPassReason(task record.PlanTask, role claim.Role, targets []string) string {
	return fmt.Sprintf("Task %s's step %d (the %s) failed only tasks that are done (%s): they keep the verdicts they were done with, so the report counts as a pass of its step (R7), and Legion recorded each failure as a defect of the issue.",
		task.Task, task.Place.Position, role, strings.Join(targets, ", "))
}

// tellDoneFailuresRefused tells the architect, once for the reviewer's run and join attempt, in the
// notice of a stuck review round, that the review of s's task failed done tasks alone and that the
// record of their defects was refused (refusal, recordDoneFailures): the step waits, recording
// nothing of the review, until a review of the head decides the round again with that record taken.
func (e *Engine) tellDoneFailuresRefused(ctx context.Context, tx pgx.Tx, s TaskScope, refusal *intake.Refusal, by string) error {
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d", s.issue.Key, s.issue.Generation, s.walk.Task, run.Entry.Entry, s.walk.JoinAttempt)
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-done-failure-refused", key)
	if err != nil || !fresh {
		return err
	}
	reason := fmt.Sprintf("the review of task %s fails only tasks that are done, which is a defect of the issue and no return, and the record of that defect was refused (%s): %s The review step passes once that defect is recorded, at the next review of the head that decides its round",
		s.walk.Task, refusal.Code, refusal.Message)
	return e.tellStuckReview(ctx, tx, s, round{outcome: roundStuck, reason: reason}, by)
}

// doneFailure is the defect one read makes of target, a done task it failed: key, the first
// sentence of its text (doneFailureKey), names the read's run and the task, so a read records one
// defect of each done task it failed, whichever report of the read, or replay of one, comes first.
type doneFailure struct {
	target string
	key    string
	defect record.Defect
}

// doneFailures is the defect of each done task of failed that the read of the step task stands at
// failed: run is the read's run, which role works, head the head it read and row its report as the
// step's row holds it, which the defect names (startReport, the review's decision and the handoff
// record). A done task keeps the verdicts it was done with (R7), so the defect is the whole of the
// failure: the target, the reading step, role and run, the head read, the head the task was done
// at, and the report.
func doneFailures(issue record.Issue, stored *record.StoredPlan, task record.PlanTask, role claim.Role, run record.Run, head string, failed []string, row record.PhaseRow) []doneFailure {
	// The report is named, not quoted: a review's body has no bound, and close-wait.md renders
	// every open defect whole.
	report := startReport(issue, row)
	if row.Decision != nil && row.Decision.State != "" {
		report += fmt.Sprintf(" Review: %s at head %s.", row.Decision.State, row.Decision.Head)
	}
	if row.HandoffRecord != "" {
		report += fmt.Sprintf(" Handoff record %s.", row.HandoffRecord)
	}
	failures := make([]doneFailure, 0, len(failed))
	for _, id := range failed {
		input, _ := stored.TaskOf(id)
		key := doneFailureKey(task, role, run.Entry.Entry, id)
		text := fmt.Sprintf("%s It read head %s, and task %s was done at implementation head %s: a done task keeps the verdicts it was done with, so this failure is a defect of the issue, and task %s does not return.%s",
			key, head, id, input.PassedHead, id, report)
		failures = append(failures, doneFailure{target: id, key: key, defect: record.Defect{Issue: issue.Key, Generation: issue.Generation,
			Kind: record.DefectKindDefect, Text: text, Role: role, Head: head}})
	}
	return failures
}

// doneFailureKey is the first sentence of the defect a read of task's step makes of input, a done
// task it failed: the reading task, step, role, run entry and join attempt, and the input.
func doneFailureKey(task record.PlanTask, role claim.Role, entry int64, input string) string {
	return fmt.Sprintf("Task %s's step %d (the %s, run entry %d, join attempt %d) failed task %s, which is done.",
		task.Task, task.Place.Position, role, entry, task.JoinAttempt, input)
}

// doneFailureRecorded says whether defects, an issue's defects of every state, hold the defect of
// generation whose text opens with key (doneFailureKey): a withdrawal or a merged change that
// carried it ends it, and the read records it no second time.
func doneFailureRecorded(defects []record.Defect, generation uint64, key string) bool {
	return slices.ContainsFunc(defects, func(d record.Defect) bool {
		return d.Kind == record.DefectKindDefect && d.Generation == generation && strings.HasPrefix(d.Text, key)
	})
}

// defectHeadForm is the head a reported defect records (the defects table's check, and
// report_defect's own rule): a full commit id, 40 lowercase hex.
var defectHeadForm = regexp.MustCompile(`^[0-9a-f]{40}$`)

// recordDoneFailures records failures as reported defects of s's issue, each that no defect of the
// issue records already (doneFailureRecorded), through the one path of a reported defect
// (putDefects: the stored wait close-wait.md renders, and the architect's notice), and reads s's
// issue again, which that path can write. Legion records them, so no caller's permission to report
// a defect is asked (defectReport's). It answers a refusal and writes nothing where it records none:
// DEFECT_HEAD_REQUIRED where the head a failure's read names is no full commit, which a reported
// defect records (defectHeadForm), and DEFECT_LIMIT_REACHED where the issue's open reported defects
// leave no room for them (defectLimitRefusal).
func (e *Engine) recordDoneFailures(ctx context.Context, tx pgx.Tx, s *TaskScope, failures []doneFailure) (*intake.Refusal, error) {
	if len(failures) == 0 {
		return nil, nil
	}
	defects, err := e.store.Defects(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	var fresh []record.Defect
	for _, failure := range failures {
		if !doneFailureRecorded(defects, s.issue.Generation, failure.key) {
			fresh = append(fresh, failure.defect)
		}
	}
	if len(fresh) == 0 {
		return nil, nil
	}
	for _, defect := range fresh {
		if !defectHeadForm.MatchString(defect.Head) {
			return refused("DEFECT_HEAD_REQUIRED", fmt.Sprintf(
				"the report fails a task that is done at head %q, and the defect Legion records of it names the full commit the report read: report the 40 lowercase hex of that commit; nothing was recorded",
				defect.Head)).Refusal, nil
		}
	}
	open := slices.DeleteFunc(defects, func(d record.Defect) bool { return !d.Open() })
	if refusal := defectLimitRefusal(s.issue, open, len(fresh)); refusal != nil {
		return refusal, nil
	}
	if _, err := e.putDefects(ctx, tx, s.issue, fresh); err != nil {
		return nil, err
	}
	issue, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	if issue == nil {
		return nil, fmt.Errorf("record the failures of done tasks of %s: the record holds no such issue", s.issue.Key)
	}
	s.issue = *issue
	return nil, nil
}

// passedOnDoneWork is each done input whose failure the report of the step s's task stands at, read
// by role, recorded, where that report failed done tasks alone and so passed that step (R7): no
// input that is not done failed in its run's entry (failedInputs), and a defect of the issue
// records that run's failure of each (doneFailureKey). None where the report passed no step so.
func (e *Engine) passedOnDoneWork(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) ([]string, error) {
	task, _ := s.plan.TaskOf(s.walk.Task)
	inputs := s.plan.AttestedInputs(task.Task, task.Place.Position)
	if !slices.ContainsFunc(inputs, func(id string) bool { return taskIsDone(s.plan, id) }) {
		return nil, nil
	}
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, role)
	if err != nil {
		return nil, err
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil || len(failedInputs(s.plan, task, run.Entry.Entry, evidence)) > 0 {
		return nil, err
	}
	defects, err := e.store.Defects(ctx, tx, s.issue.Key)
	if err != nil {
		return nil, err
	}
	var recorded []string
	for _, id := range inputs {
		if taskIsDone(s.plan, id) && doneFailureRecorded(defects, s.issue.Generation, doneFailureKey(task, role, run.Entry.Entry, id)) {
			recorded = append(recorded, id)
		}
	}
	return recorded, nil
}

func containsAttestationHeads(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) bool {
	for key, head := range stored.NeededAttestationHeads(task.Task, evidence) {
		if task.JoinedHead != head && task.JoinedInputs[key] != head {
			return false
		}
	}
	return true
}

func (e *Engine) queueAttestationRead(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) error {
	if !inputsDone(stored, task) {
		return nil
	}
	if task.JoinedHead != "" && joinedCurrent(stored, task) && containsAttestationHeads(stored, task, evidence) {
		if ownHeadCovered(task, nil) {
			return nil
		}
		s, _ := scopeOn(issue, stored, task.Task)
		pr, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil || ownHeadCovered(task, pr) {
			return err
		}
	}
	run, found, err := e.store.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
	if err != nil {
		return err
	}
	if !found || run.Ref.Task() != task.ID {
		return fmt.Errorf("read the attestation entry of task %s: its current run is not stored", task.Task)
	}
	read := record.TaskBranch{Generation: issue.Generation, Task: task.Task, Attempt: task.JoinAttempt,
		ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
	queued, err := e.store.TaskAttestationReadQueued(ctx, tx, issue.Key, read)
	if err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, read)
}

func (e *Engine) attestationJoined(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, fact intake.TaskJoined) (intake.Result, error) {
	if !stored.TaskAttestations || task.JoinAttempt != fact.Attempt || task.BranchOf(issue.Key) != fact.Branch ||
		!slices.Equal(task.Needs, fact.Needs) || fact.Head == "" ||
		!(task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitAttestation) {
		return intake.Result{}, nil
	}
	run, found, err := e.store.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
	if err != nil {
		return intake.Result{}, err
	}
	if !found || !task.ReadsRun(run, fact.AttestationPosition, fact.AttestationEntry) {
		return intake.Result{}, nil
	}
	if fact.Head != task.JoinedHead {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "The branch head has no last-step pass. Nothing was recorded.").Refusal, Unspent: true}, nil
	}
	evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	expected, ready := stored.JoinInputs(task.Task)
	if !ready {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "an input is running").Refusal, Unspent: true}, nil
	}
	maps.Copy(expected, stored.NeededAttestationHeads(task.Task, evidence))
	if !maps.Equal(expected, fact.SourceHeads) {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the inputs changed during the ancestry read").Refusal, Unspent: true}, nil
	}
	for id, head := range fact.Inputs {
		if id == "head:"+task.Task && head == task.JoinedHead {
			continue
		}
		if expected[id] != head {
			return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the read contains another source head").Refusal, Unspent: true}, nil
		}
	}
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	if pr != nil && pr.HeadSHA != fact.Head {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the pull request moved during the ancestry read").Refusal, Unspent: true}, nil
	}
	covered := maps.Clone(task.JoinedInputs)
	if covered == nil {
		covered = map[string]string{}
	}
	maps.Copy(covered, fact.Inputs)
	if err := e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, task.Task, task.JoinedHead, covered); err != nil {
		return intake.Result{}, err
	}
	_, err = e.putScope(ctx, tx, &s)
	return intake.Result{}, err
}

func attestationReport(issue record.Issue, row record.PhaseRow) string {
	var text strings.Builder
	text.WriteString(startReport(issue, row))
	if row.Decision != nil {
		if row.HandoffCommit == "" && row.Decision.Head != "" {
			fmt.Fprintf(&text, " Review head: %s.", row.Decision.Head)
		}
		if row.Decision.Body != "" {
			fmt.Fprintf(&text, " Review requested changes: %s", row.Decision.Body)
		}
	}
	if row.Summary != "" {
		fmt.Fprintf(&text, " Report: %s", row.Summary)
	}
	return text.String()
}

// Input news uses the existing exact-claim kept message. The processed mark and the outbox
// row commit together, so boot/replay keeps both the recipient and the delivery's retry key.
func (e *Engine) tellInputHead(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, input, source, verdict, head string) error {
	runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for _, id := range tasksWaitingOn(stored, input) {
		task, _ := stored.TaskOf(id)
		if !stored.Implements(id) || !task.Place.Started() ||
			!(task.State.RunningOrHeld() || task.State == record.TaskPassed || task.State == record.TaskStopped) {
			continue
		}
		place := task.Place
		if task.State == record.TaskPassed || task.StepWait == record.StepWaitAttestation {
			step, ok := record.StepOfPlace(stored.Steps[id], record.TaskPlace{Kind: record.PlaceRetro})
			if !ok {
				return fmt.Errorf("notify task %s: no recorded implementation agent", id)
			}
			place = record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
		}
		var recipient record.Run
		found := false
		for _, run := range runs {
			if run.Ref.Task() != task.ID || run.Ref.Kind() != record.PlaceStep ||
				run.Ref.Position() > place.Position || run.Entry.Task == "" {
				continue
			}
			if !found || run.Ref.Position() > recipient.Ref.Position() {
				recipient, found = run, true
			}
		}
		if !found {
			continue
		}
		key := fmt.Sprintf("%s:%d:%s:%s:%s:%s:%s", issue.Key, issue.Generation, id, input, source, verdict, head)
		fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-input-told", key)
		if err != nil {
			return err
		}
		if !fresh {
			continue
		}
		body := fmt.Sprintf("Task %s of %s %s attestation at head %s (implementation head %s). Task %s needs its work. "+
			"Your step and session are unchanged. Decide when to take this head. Preserve your own commits.", input, issue.Key, verdict, head, source, id)
		if err := e.enqueue(ctx, tx, issue.Key, record.CapPrompt{Role: recipient.Role, Claim: recipient.Claim, Body: body}); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) tellAttestedHeads(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, evidence []record.Attestation) error {
	for _, task := range stored.Tasks {
		if !stored.Implements(task.Task) || !task.State.StepsPassed() {
			continue
		}
		for _, a := range evidence {
			if a.Task != task.Task || a.SourceHead != task.PassedHead || a.Verdict != "pass" {
				continue
			}
			if err := e.tellInputHead(ctx, tx, issue, stored, task.Task, task.PassedHead, "passed", a.ReadHead); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) clarifyAttestationFailure(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, inputs []string) error {
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	token, err := entryWorker(s, claim.RoleReviewer, run)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d:%s", s.issue.Key, s.issue.Generation, s.walk.Task, run.Entry.Entry, s.walk.JoinAttempt, row.Decision.Head)
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-clarification", key)
	if err != nil || !fresh {
		return err
	}
	body := fmt.Sprintf("Your review of task %s at head %s requested changes. It reads implementation tasks %v. "+
		"Complete the review with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. "+
		"No input returned because the failure identifies no tasks.", s.walk.Task, row.Decision.Head, inputs)
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}

func (e *Engine) deliverLateAttestationReport(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, ref record.StepRef) error {
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return err
	}
	run, found, err := e.store.Run(ctx, tx, ref)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("deliver the late attestation report: its original run is not stored")
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	for _, id := range failedInputs(s.plan, task, run.Entry.Entry, evidence) {
		back, _ := scopeOn(s.issue, s.plan, id)
		step, ok := record.StepOfPlace(back.walk.Steps, record.TaskPlace{Kind: record.PlaceRetro})
		if !ok {
			return fmt.Errorf("deliver the late review report to task %s: no implementation step", id)
		}
		previous, ran, err := e.store.LastRunOfRole(ctx, tx, s.issue.Key, s.issue.Generation, id, claim.Role(step.Role))
		if err != nil {
			return err
		}
		if !ran {
			return fmt.Errorf("deliver the late review report to task %s: its implementation run is not stored", id)
		}
		token := previous.Claim
		if err := e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.Role(step.Role), Claim: token,
			Body: fmt.Sprintf("Task %s's rejected review now has its handoff report.%s", s.walk.Task, attestationReport(s.issue, row))}); err != nil {
			return err
		}
	}
	return e.reportEndedStep(ctx, tx, s, ref, row.HandoffRecord)
}
