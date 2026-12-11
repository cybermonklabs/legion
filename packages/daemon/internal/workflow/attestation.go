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
// done is written, and a done input the read failed is answered apart (completionRead). rows are
// the issue's phases rows as handoff read them, where a step between two implementation steps of its
// task reads the head of the one before it (record.StoredPlan.CompletionInputs).
func completionAttestations(s TaskScope, row record.PhaseRow, rows []record.PhaseRow, run record.Run, fact intake.HandoffComplete, current bool) (completionRead, *intake.Refusal) {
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
	if refusal := rerunPushRefusal(w, task, run, fact, fails); refusal != nil {
		return completionRead{}, refusal
	}
	expected, ready := s.plan.CompletionInputs(w.Task, w.Place.Position, rows)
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
// pass, where the report fails nothing and names a head other than the one it reads up to: before
// the merge, a run of a step the task stands at again (record.PlanTask.RerunsStale, rerunStale),
// which reads up to the head task's last step passed at (JoinedHead); beside the merge, run, a run
// that runs its step again there (record.Run.Rerun, startMergeRerun), which reads up to the head it
// names. Such a run only reads what changed up to that head and pushes no commit (R24), so Legion
// refuses its pass at a head it pushed, and the refusal records nothing. A report that fails goes
// back as any failure does.
func rerunPushRefusal(w Walk, task record.PlanTask, run record.Run, fact intake.HandoffComplete, fails bool) *intake.Refusal {
	reruns, head := task.RerunsStale, task.JoinedHead
	if run.Rerun != nil {
		reruns, head = true, run.Rerun.Head
	}
	if !reruns || fails || fact.Commit == head {
		return nil
	}
	return refused("RERUN_COMMIT_PUSHED", fmt.Sprintf("Step %d of task %s runs again to read the work at head %s, and pushes no commit: this report names head %s. "+
		"Nothing was recorded. Report at %s, or report a failure where the work needs a change.",
		w.Place.Position, task.Task, head, fact.Commit, head)).Refusal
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
// start on, covers no task that attests it until it passed again. A pass covers the input's work as
// its last implementation step passed it (PassedHead), and a pass of the task's own work by a step
// between two of its implementation steps covers it where it read the head the task stands at
// (readsEarlierHead).
func attesterCovered(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	attester, _ := stored.TaskOf(task)
	for _, step := range stored.Steps[task] {
		for _, id := range stored.AttestedInputs(task, step.Position) {
			input, _ := stored.TaskOf(id)
			a, ok := evidenceOf(evidence, id, task, step.Position)
			if !ok || input.PassedHead == "" || id != task && !input.State.StepsPassed() ||
				a.SourceHead != input.PassedHead && !readsEarlierHead(stored, task, id, step.Position) ||
				a.Verdict != "pass" || a.ReadHead == "" || passStale(attester, input, a) {
				return false
			}
		}
	}
	return true
}

// readsEarlierHead says whether a pass that the step at position of task gave input in its place
// may name a head of input other than its PassedHead: input is task's own work, and
// record.StoredPlan.OwnReadOf, asked with rerun false, selects the prepared head or the head of the
// implementation step before it. It asks of what a run in the step's place read, whatever the
// task's mark of a run again says now: a pass that a run again gave names PassedHead, which the
// caller's own clause takes. A later implementation commit makes such a pass stale (passStale).
func readsEarlierHead(stored *record.StoredPlan, task, input string, position int) bool {
	if input != task {
		return false
	}
	read, _ := stored.OwnReadOf(task, position, false)
	return read != record.OwnReadPassed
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

// staleStepPass finds the earliest step to run again after the last step passed:
// an own attester that failed with no implementation step before it, or a step
// whose pass a later change made stale. An old implementation's pass counts only
// where it read earlier work of this task (readsEarlierHead).
func staleStepPass(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (record.Attestation, bool) {
	for _, step := range stored.Steps[task.Task] {
		for _, id := range stored.AttestedInputs(task.Task, step.Position) {
			input, _ := stored.TaskOf(id)
			a, ok := evidenceOf(evidence, id, task.Task, step.Position)
			if ok && id == task.Task && a.Verdict == "fail" && stored.BeforeImplementation(task.Task, step.Position) {
				return a, true
			}
			if ok && a.Verdict == "pass" && (a.SourceHead == input.PassedHead || readsEarlierHead(stored, task.Task, id, step.Position)) &&
				passStale(task, input, a) {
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
// Each input is read at the head the step reads it at (sourceHead), which the approval names.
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
		source, err := e.sourceHead(ctx, tx, s, task, input)
		if err != nil {
			return false, err
		}
		head := row.Decision.Head
		a, read := evidenceOf(evidence, id, task.Task, task.Place.Position)
		if read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.Verdict == "fail" {
			return false, nil
		}
		read = read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.SourceHead == source && a.ReadHead == head && a.Verdict == "read"
		constructed := head == source || task.JoinedHead == head && task.JoinedInputs[id] == source
		if source == "" || id != task.Task && !s.plan.PassedOwnSteps(input) || !constructed && !read {
			return false, nil
		}
		approvals = append(approvals, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: id, Attester: task.Task,
			Position: task.Place.Position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt, SourceHead: source, ReadHead: head, Verdict: "pass", Report: row.HandoffRecord})
	}
	for _, a := range approvals {
		if err := e.store.PutAttestation(ctx, tx, a); err != nil {
			return false, err
		}
	}
	return true, nil
}

// sourceHead is the head of input's implementation that the step task stands at reads, as its
// completion reads it (record.StoredPlan.CompletionInputs), and that its approval names: for task's
// own work where record.StoredPlan.OwnReadOf selects record.OwnReadEarlier, the commit of the
// implementation step before it (record.EarlierHead), the one case that reads the issue's phases
// rows; input's PassedHead otherwise. No approval reaches record.OwnReadPrepared: settleReview
// approves only a round reviewRound approves in phase.Reviewing, which plan.RunsAs gives the
// built-in reviewer alone, and plan's stepReasons refuses that reviewer before its task's
// implementer (readsBeforeImplementer).
func (e *Engine) sourceHead(ctx context.Context, tx pgx.Tx, s TaskScope, task, input record.PlanTask) (string, error) {
	if input.Task != task.Task {
		return input.PassedHead, nil
	}
	if read, earlier := s.plan.OwnReadOf(task.Task, task.Place.Position, task.RerunsStale); read == record.OwnReadEarlier {
		rows, err := e.store.Phases(ctx, tx, s.issue.Key)
		if err != nil {
			return "", err
		}
		return record.EarlierHead(rows, task.Task, earlier), nil
	}
	return input.PassedHead, nil
}

// failedInput matches id's failure by task's step at its run entry and join attempt.
func failedInput(evidence []record.Attestation, task record.PlanTask, entry int64, id string) bool {
	a, ok := evidenceOf(evidence, id, task.Task, task.Place.Position)
	return ok && a.Verdict == "fail" && a.Entry == entry && a.Attempt == task.JoinAttempt
}

func failedInputs(stored *record.StoredPlan, task record.PlanTask, entry int64, evidence []record.Attestation) []string {
	var failed []string
	for _, id := range stored.AttestedInputs(task.Task, task.Place.Position) {
		if failedInput(evidence, task, entry, id) {
			failed = append(failed, id)
		}
	}
	return failed
}

// pendingFailure is the entry of s's step's run and whether that run failed an input keep accepts
// whose report has not been given (reportGivenSource), on evidence the caller read in this
// transaction. keep is required and is applied before any report-given read. It stops at the first
// pending failure, because each caller needs only whether one exists.
func (e *Engine) pendingFailure(ctx context.Context, tx pgx.Tx, s TaskScope, task record.PlanTask, evidence []record.Attestation, keep func(string) bool) (int64, bool, error) {
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.workPhase()))
	if err != nil {
		return 0, false, err
	}
	entry := run.Entry.Entry
	for _, id := range s.plan.AttestedInputs(task.Task, task.Place.Position) {
		if !keep(id) {
			continue
		}
		if !failedInput(evidence, task, entry, id) {
			continue
		}
		given, err := e.store.Processed(ctx, tx, reportGivenSource, reportGivenKey(s.issue, task, entry, id))
		if err != nil {
			return 0, false, err
		}
		if !given {
			return entry, true, nil
		}
	}
	return entry, false, nil
}

// returnAttested gives each input that s's task, a task that attests its inputs and implements
// none, failed in its step's run (failedInputs), that step's report, and holds s's task at its
// step's gate (waitAttestation) until the input passed again (R24). The failure is of the head the
// step read, whatever the input did since (record.StoredPlan.CompletionInputs). Each failure is
// given once (reportGivenSource), and a failure of a done input is none (completionAttestations):
//   - An input whose earlier return's rework stands at or before its last implementation step
//     shares that rework: Legion starts no second return of it and counts none, and gives the
//     report to the agent of the step doing the rework, on its Envoy role topic (shareRework).
//   - An input that passed its own steps (record.StoredPlan.PassedOwnSteps), or that passed its
//     last implementation step again since an earlier return and runs a later step now
//     (passedSinceReturn), returns to its last implementation step with the report, counting one
//     more return (R7): that rework is no longer under way, so the failure shares nothing. Where a
//     step of it runs again after its own pass went stale at the head the failure read, and its
//     agent started that run, the run holds the return, which waits for its report (holdsReturn):
//     its own failure's return carries this report (heldReturnReports), and its pass lets the settle
//     make this return (returnHeld). Any other unreported run of a step whose own pass went stale
//     ends at the return as R16 ends a step (openStaleRerun, endStaleRerun), and each failure it
//     held shares this return's rework (shareHeld).
//
// Every other input, one that stands stopped, is left as it stands. entry and evidence are the
// step's run entry and attestations its caller read in this transaction, before any return.
func (e *Engine) returnAttested(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow, entry int64, evidence []record.Attestation) error {
	task, _ := s.plan.TaskOf(s.walk.Task)
	failed := failedInputs(s.plan, task, entry, evidence)
	if len(failed) == 0 {
		return fmt.Errorf("return inputs of task %s: the failure identifies no failed input", task.Task)
	}
	if err := e.waitAttestation(ctx, tx, &s, trigger, row); err != nil {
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
		step, ok := record.StepOfPlace(stored.Steps[id], record.TaskPlace{Kind: record.PlaceRetro})
		if input.State == record.TaskDone || !ok {
			continue
		}
		given := reportGivenKey(*current, task, entry, id)
		a, _ := evidenceOf(evidence, id, task.Task, task.Place.Position)
		if !stored.PassedOwnSteps(input) && !passedSinceReturn(input, step) {
			if input.State.RunningOrHeld() && input.Place.Kind == record.PlaceStep && input.Place.Position <= step.Position {
				if err := e.shareRework(ctx, tx, *current, stored, input, task, given, row, a); err != nil {
					return err
				}
			}
			continue
		}
		if done, err := e.store.Processed(ctx, tx, reportGivenSource, given); err != nil || done {
			if err != nil {
				return err
			}
			continue
		}
		back, _ := scopeOn(*current, stored, id)
		rerun, reruns, err := e.openStaleRerun(ctx, tx, back, evidence)
		if err != nil {
			return err
		}
		var ended *staleRerun
		if reruns {
			held, err := e.holdsReturn(ctx, tx, *current, rerun, task, input)
			if err != nil {
				return err
			}
			if held {
				continue
			}
			ended = &rerun
		}
		if _, err := e.store.MarkProcessed(ctx, tx, reportGivenSource, given); err != nil {
			return err
		}
		if err := e.returnInput(ctx, tx, s, trigger, row, back, step, a, ended, "", record.PhaseRow{}); err != nil {
			return err
		}
	}
	return nil
}

// returnInput makes the return of back's task, an input that s's task, a task that attests its
// inputs and implements none, failed at the head a read (a, its evidence), with the report of row,
// the row of s's task's step, to step, back's task's last implementation step (returnAttested):
// it counts one return (recordPass), and a review round where trigger is a review's request for
// changes (recordRound); it moves the task to step, or holds that move where open Dispatch children
// hold its start (holdForChildren); it ends rerun, the unreported run again of the step the task
// stood in, when rerun is not nil (endStaleRerun); and it starts step's role with the report and the
// return's reason. carried, where not "", is the reports of the other failures the return carries,
// which its reason names after its own (returnHeldReports). own, where it names a role, is the
// report of the run again of back's step that failed while it held this return (returnHeldReports):
// that run reported, so it ends failed with own's report and returns nowhere.
func (e *Engine) returnInput(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow, back TaskScope,
	step record.PlanStep, a record.Attestation, rerun *staleRerun, carried string, own record.PhaseRow) error {
	task, _ := s.plan.TaskOf(s.walk.Task)
	current, id, stood := back.issue, back.walk.Task, back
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
	why := fmt.Sprintf("task %s step %d failed input %s at %s: %s", task.Task, task.Place.Position, id, a.SourceHead, attestationReport(s.issue, row))
	if carried != "" {
		why += " The return carries the reports of the other failures of task " + id + " that its run again held: " + carried
	}
	target := record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
	// The rerun's end is named after the move, which names the end of the step it leaves, and
	// before the start, whose settle writes the end of each run the move left (settleStart).
	var from phase.Phase
	if len(open) > 0 {
		err = e.holdForChildren(ctx, tx, back, TriggerBackward, to, target, row, pr, why, open, back.walk.endingRole(back.at()))
	} else {
		from, _, err = e.arrive(ctx, tx, &back, TriggerBackward, to, target, nil, row, pr, why)
	}
	if err != nil {
		return err
	}
	if own.Role != "" {
		// It replaces the end the move named for the step it leaves, before the start's settle
		// writes that end (settleStart).
		if err := e.nameMoveEnd(ctx, stood, TriggerStepFailed, stepSite{}, own); err != nil {
			return err
		}
	}
	if rerun != nil {
		if err := e.endStaleRerun(ctx, tx, current, *rerun, target, why); err != nil {
			return err
		}
	}
	if len(open) > 0 {
		return nil
	}
	return e.startMove(ctx, tx, back, pr, moveStart{into: to, role: claim.Role(step.Role),
		start: record.WaitedStart{StepWaitFrom: from, StartMovedBack: true, StartReport: startReport(s.issue, row), StartReason: why}})
}

// passedSinceReturn says whether input, a task that implements and has not passed its own steps
// (record.StoredPlan.PassedOwnSteps), passed last, its last implementation step, again since the
// latest return that sent it back: the rework of that return is no longer under way, so a failure
// that lands now shares nothing and returns the task again (R24). The record of it is the task's
// place as the store holds it, read in returnAttested's own transaction: a return moves the task to
// last, or to an implementation step before it, and only the pass of last moves it past last, so a
// task that stands, running or held, at a step after last passed last since, and one that stands at
// or before last has not (shareRework). The heads the failure read tell nothing of it: a task that
// passed last at a new head and then returned again stands in that later return's rework, though
// its last implementation head is no longer the one the failure read. A stopped task runs nothing
// until a later version of its plan starts it, so neither holds for it.
func passedSinceReturn(input record.PlanTask, last record.PlanStep) bool {
	return input.State.RunningOrHeld() && input.Place.Kind == record.PlaceStep && input.Place.Position > last.Position
}

// rerunEndedSource marks a run again that a return ended, under rerunEndedKey.
// It makes the tell once and refuses the run's later reports (rerunEndedRefusal).
// An additional key ending ":no-pass" records that this was a failed-step rerun;
// later evidence cannot turn its refusal into a claim that it had a stale pass.
const rerunEndedSource = "rerun-ended"

// rerunEndedKey is the key of the run ref names under rerunEndedSource: its issue, generation, task,
// kind, place and count of starts, which name one run.
func rerunEndedKey(ref record.StepRef) string {
	return fmt.Sprintf("%s:%d:%s:%s:%d:%d", ref.Issue(), ref.Generation(), ref.Place().Task, ref.Kind(), ref.Position(), ref.Starts())
}

// rerunEndedNoPassKey is the marker key for a run that had no pass to keep.
func rerunEndedNoPassKey(key string) string {
	return key + ":no-pass"
}

// staleRerun is an unreported run again of an own attester (openStaleRerun).
// noPass distinguishes a failed-step rerun from a stale-pass rerun.
type staleRerun struct {
	step   standing
	run    record.Run
	noPass bool
}

// openStaleRerun finds the unreported run again that a return must end. The task
// either carries RerunsStale (a stale pass or an own failure before implementation),
// or its own pass went stale during rework (ownPassStale). A first run is not a
// rerun, and a task waiting for its agent, join or children has no run to end.
// A queued start already has a run, but holds no return until its agent starts it
// (holdsReturn). noPass keeps the ended failed-step rerun's messages truthful.
func (e *Engine) openStaleRerun(ctx context.Context, tx pgx.Tx, s TaskScope, evidence []record.Attestation) (staleRerun, bool, error) {
	step, ok := standingStep(s)
	if !ok || step.place.Kind != record.PlaceStep {
		return staleRerun{}, false, nil
	}
	if task, _ := s.plan.TaskOf(s.walk.Task); !task.RerunsStale && !ownPassStale(task, step.place.Place, evidence) {
		return staleRerun{}, false, nil
	}
	run, found, err := e.store.LatestRun(ctx, tx, s.issue.Key, step.place)
	if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != s.issue.Generation {
		return staleRerun{}, false, err
	}
	a, _ := evidenceOf(evidence, s.walk.Task, s.walk.Task, step.place.Place)
	return staleRerun{step: step, run: run, noPass: a.Verdict == "fail"}, true, nil
}

// ownPassStale says whether the step at position of task gave task's own work a pass that a later
// change of that work made stale (passStale): the pass read a head the task's work has left, such
// as the head of an implementation that a rework's implementation step passed again since.
func ownPassStale(task record.PlanTask, position int, evidence []record.Attestation) bool {
	a, ok := evidenceOf(evidence, task.Task, task.Task, position)
	return ok && a.Verdict == "pass" && passStale(task, task, a)
}

// endStaleRerun ends an unreported run again when a return moves the task, as R16
// ends a step (R24). The run ends stopped, returning nowhere, rather than with the
// end that the return's move named. Its earlier verdict stays: a stale pass remains
// stale, and a failed step keeps no pass. The step runs again at the reworked head
// when its place against target says (rerunAgainWhen). Its agent keeps its session:
// nothing stops or relaunches it, and a start of the run still queued at its claim no longer stands
// (record.Store.StepStands), so the supervisor drops it unsent. The agent is told once, on its own
// claim, that the run ended, why, and when its step runs again (record.CapPrompt, as tellInputHead
// tells an agent), and the mark of that tell (rerunEndedSource) refuses the run's later report
// (rerunEndedRefusal). why is the return's reason. A run that ends so holds no return any more
// (R24): each failure it held shares the rework of the return that ended it (shareHeld).
func (e *Engine) endStaleRerun(ctx context.Context, tx pgx.Tx, issue record.Issue, rerun staleRerun, target record.TaskPlace, why string) error {
	if err := e.nameEnd(ctx, issue, rerun.step, stepStopped); err != nil {
		return err
	}
	key := rerunEndedKey(rerun.run.Ref)
	fresh, err := e.store.MarkProcessed(ctx, tx, rerunEndedSource, key)
	if err != nil || !fresh {
		return err
	}
	if rerun.noPass {
		// Keep this fact after a later report replaces the step's evidence, so
		// a late report is never told that this failed step kept a pass.
		if _, err := e.store.MarkProcessed(ctx, tx, rerunEndedSource, rerunEndedNoPassKey(key)); err != nil {
			return err
		}
	}
	task := rerun.run.Ref.Place().Task
	cause, kept := rerunVerdictWords(rerun.noPass)
	body := fmt.Sprintf("Legion ended your run of step %d of task %s of %s, which ran again %s: task %s returned to step %d, because %s. "+
		"Your session is unchanged. Stop the work of that run: Legion takes no report of it (RERUN_ENDED). "+
		"Your step %s, and runs again %s.",
		rerun.run.Ref.Position(), task, issue.Key, cause, task, target.Position, why, kept, rerunAgainWhen(rerun.run.Ref.Position(), target.Position))
	if err := e.enqueue(ctx, tx, issue.Key, record.CapPrompt{Role: rerun.run.Role, Claim: rerun.run.Claim, Body: body}); err != nil {
		return err
	}
	return e.shareHeld(ctx, tx, issue, rerun)
}

// rerunVerdictWords describes the verdict the ended run leaves intact. A failed
// attester had no pass to keep; a stale-pass rerun keeps its earlier pass.
func rerunVerdictWords(noPass bool) (cause, kept string) {
	if noPass {
		return "after a failure with no earlier implementation step", "keeps no pass"
	}
	return "for a stale pass", "keeps the pass it had"
}

// rerunAgainWhen is when the step at position of a task runs again once a return of the task to
// the implementation step at target ended its run again (endStaleRerun), as its agent is told
// (R24): where the return lands before the step, the walk reaches the step in its place once the
// rework passes that implementation step; where it lands after the step, the step's pass went stale
// by the rework, and it runs again once the task's last step passes again (rerunStale).
func rerunAgainWhen(position, target int) string {
	if target < position {
		return fmt.Sprintf("in its place, at the head that holds the rework, once the rework passes step %d, the implementation step before it", target)
	}
	return "at the head that holds the rework once the task's last step passes again"
}

// rerunEndedRefusal is the 409 RERUN_ENDED refusal of fact, a report of ref, the run its claim runs
// or last ran (reportedRun), where a return of its task ended that run while its step ran again
// (endStaleRerun), and nil for every other report. Legion takes no report of such a run
// (root R24): the refusal moves nothing, and handoff keeps the handoff record the report names as the
// role's last one (spendLateHandoff), so the step's next run writes a handoff of its own. It says
// when the step runs again (rerunAgainWhen): the return that ended the run took the task to its last
// implementation step (returnAttested), which its plan names. Only a run of a step of a run that
// selects task attestation can be such a run.
func (e *Engine) rerunEndedRefusal(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.HandoffComplete, ref record.StepRef) (*intake.Refusal, error) {
	if ref.Kind() != record.PlaceStep || s.plan == nil || !s.plan.TaskAttestations {
		return nil, nil
	}
	key := rerunEndedKey(ref)
	ended, err := e.store.Processed(ctx, tx, rerunEndedSource, key)
	if err != nil || !ended {
		return nil, err
	}
	noPass, err := e.store.Processed(ctx, tx, rerunEndedSource, rerunEndedNoPassKey(key))
	if err != nil {
		return nil, err
	}
	besides, err := e.store.Processed(ctx, tx, rerunEndedSource, besideMergeEndedKey(key))
	if err != nil {
		return nil, err
	}
	task := ref.Place().Task
	target := ref.Position()
	if last, ok := record.StepOfPlace(s.plan.Steps[task], record.TaskPlace{Kind: record.PlaceRetro}); ok {
		target = last.Position
	}
	cause, kept := rerunVerdictWords(noPass)
	message := fmt.Sprintf("Step %d of task %s of %s ran again %s, and a return of task %s ended that run: Legion takes no report of it. "+
		"This report moved nothing. The step %s, and runs again in this session %s.",
		ref.Position(), task, s.issue.Key, cause, task, kept, rerunAgainWhen(ref.Position(), target))
	if besides {
		// A run again beside the merge that a new head of the task's work, or the merge itself,
		// ended (endStaleBesideMerge).
		message = fmt.Sprintf("Step %d of task %s of %s ran again beside its merge, and a new head of the task's work or the merge of its pull request ended that run: "+
			"Legion takes no report of it. This report moved nothing. Where the step's pass is stale at the head the task's work stands at now, "+
			"it runs again there in this session.", ref.Position(), task, s.issue.Key)
	}
	if fact.HandoffRecord != "" {
		message += " Its handoff record counts as used, so the next run of this step writes a handoff of its own."
	}
	return refused("RERUN_ENDED", message).Refusal, nil
}

// reportGivenSource is the source of the processed mark of each failure of an input by a step's
// run that Legion has given the input's work (reportGivenKey): by its return (returnAttested), by
// the return of the input's own rerun that carries it (heldReturnReports), by the return a merge
// forward's landing makes (returnHeldReports), by the start of the input's first step after a
// stop (heldAtStop), or by a message to the agent of the rework it shares (shareRework), where it
// lands on that rework or where the return of that rework ended the rerun that held it (shareHeld).
// A failure a rerun holds has none yet (holdsReturn), so the settle gives it once nothing holds it
// (returnHeld), and a failure given is never given twice: its input that passed again is read again
// instead (rejoinAttester).
const reportGivenSource = "attestation-report-given"

// reportGivenKey is the key under reportGivenSource of the failure of input by the run of entry of
// the step attester stands at, at its join attempt, in issue's run.
func reportGivenKey(issue record.Issue, attester record.PlanTask, entry int64, input string) string {
	return fmt.Sprintf("%s:%d:%s:%d:%d:%d:%s", issue.Key, issue.Generation, attester.Task, attester.Place.Position, entry, attester.JoinAttempt, input)
}

// readHeadOf is the head of input's work that attester's last join or read held
// (record.PlanTask.JoinedInputs): its work's own key where input's last step passed at another
// head than its implementation (work:<id>), and else its implementation head.
func readHeadOf(attester record.PlanTask, input string) string {
	if head := attester.JoinedInputs["work:"+input]; head != "" {
		return head
	}
	return attester.JoinedInputs[input]
}

// holdsReturn says whether rerun, an unreported run of a step of input that runs again for a stale
// pass, holds the return of input that a failure by attester's step would make (R24: where several
// steps that attest one task run at one head at the same time, Legion returns that task once, after
// each of them reported there). Only a run marked RerunsStale holds a return, where its agent
// started it, the claim's handshake having confirmed the run's entry, and attester's step read input
// at the head the rerun reads up to (input's JoinedHead). A run in its normal place, one its agent
// has not started, or one at another head holds nothing: each ends at the return (endStaleRerun).
func (e *Engine) holdsReturn(ctx context.Context, tx pgx.Tx, issue record.Issue, rerun staleRerun, attester, input record.PlanTask) (bool, error) {
	if !input.RerunsStale || input.JoinedHead == "" || readHeadOf(attester, input.Task) != input.JoinedHead {
		return false, nil
	}
	claims, err := e.store.RoleClaims(ctx, tx, []claim.Token{rerun.run.Claim})
	if err != nil {
		return false, err
	}
	held := claims[rerun.run.Claim]
	return held != nil && held.Handshake.Entry == rerun.run.Entry.Entry && held.Handshake.Generation == issue.Generation &&
		!held.Handshake.ConfirmedAt.IsZero(), nil
}

// heldFailure is a failure of an input that a run again of the input's step held (holdsReturn) and
// that Legion has not given yet: the task whose step failed it, the entry of that step's run, which
// keys the failure (reportGivenKey), and that step's row, which holds its report.
type heldFailure struct {
	attester record.PlanTask
	entry    int64
	row      record.PhaseRow
}

// heldFailures is each failure of input that stored's tasks hold at their gates at the head a run
// again of input's step reads up to (input's JoinedHead), and that Legion has not given yet
// (reportGivenSource): the failure of each task that attests input, waits at its gate
// (waitAttestation), read input at that head (readHeadOf) and failed it in the run of its step. A
// failure no run holds is given at once, where it lands (returnAttested), so each such failure is
// one a run again held. A run that does not select task attestation records no attestation, so it
// holds none, and neither does an input with no joined head. The returned evidence is the snapshot
// used to find the failures, so a caller that also needs it reads it only once.
func (e *Engine) heldFailures(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, input record.PlanTask) ([]heldFailure, []record.Attestation, error) {
	if !stored.TaskAttestations || input.JoinedHead == "" {
		return nil, nil, nil
	}
	evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, nil, err
	}
	var held []heldFailure
	for _, attester := range stored.Tasks {
		if stored.Implements(attester.Task) || attester.State != record.TaskRunning || attester.StepWait != record.StepWaitAttestation ||
			readHeadOf(attester, input.Task) != input.JoinedHead {
			continue
		}
		as, _ := scopeOn(issue, stored, attester.Task)
		role := as.walk.endingRole(as.workPhase())
		entry, pending, err := e.pendingFailure(ctx, tx, as, attester, evidence, func(id string) bool { return id == input.Task })
		if err != nil {
			return nil, nil, err
		}
		if !pending {
			continue
		}
		row, err := e.phaseRowOn(ctx, tx, issue, as.walk, role)
		if err != nil {
			return nil, nil, err
		}
		held = append(held, heldFailure{attester: attester, entry: entry, row: row})
	}
	return held, evidence, nil
}

// heldReturnReports is what the return that the failure of s's task's own step makes carries of the
// failures that step's run held (heldFailures), where that step ran again for a stale pass: the
// report of each, each marked given now (carryHeld; R24: the return carries every report). The own
// failure returns the task to the last implementation step before its step, which comes no later
// than the last implementation step such a failure returns it to, so that return goes to the
// earliest step any of the reports names. It is "" where no failure was held.
func (e *Engine) heldReturnReports(ctx context.Context, tx pgx.Tx, s TaskScope) (string, error) {
	input, _ := s.plan.TaskOf(s.walk.Task)
	held, _, err := e.heldFailures(ctx, tx, s.issue, s.plan, input)
	if err != nil {
		return "", err
	}
	return e.carryHeld(ctx, tx, s.issue, input, held)
}

// carryHeld marks each of held, failures of input that a run again of its step held
// (heldFailures), given (reportGivenSource), and answers the report of each it marked, naming the
// task and the step that failed input and the head the failure read, for the start of the step
// that carries them; "" where it marked none.
func (e *Engine) carryHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, input record.PlanTask, held []heldFailure) (string, error) {
	var reports []string
	for _, h := range held {
		fresh, err := e.store.MarkProcessed(ctx, tx, reportGivenSource, reportGivenKey(issue, h.attester, h.entry, input.Task))
		if err != nil {
			return "", err
		}
		if !fresh {
			continue
		}
		reports = append(reports, fmt.Sprintf("Task %s step %d failed task %s at %s: %s", h.attester.Task, h.attester.Place.Position, input.Task,
			input.JoinedHead, attestationReport(issue, h.row)))
	}
	return strings.Join(reports, " "), nil
}

// returnHeldReports makes one return of s's task to its last implementation step for the first
// external failure this rerun held, with every held report (heldFailures, returnInput, carryHeld).
//
// At a merge-forward landing (moveJoinedHeadToLanded), own is empty. The run would read the head
// the merge left, another head than the one the failures read, so it holds them no longer (R24).
// The return happens before the joined head moves and ends the run (endStaleRerun). The rework
// starts from the head the merge left, which the task's branch holds.
//
// Where an own attester with no earlier implementation step just failed, its report goes with
// that return, and its run ends failed, not stopped: it reported (returnInput names that end).
// It answers whether it made the return: false where the task runs no step again for a stale
// pass, has no implementation step, or no failure of it is held.
func (e *Engine) returnHeldReports(ctx context.Context, tx pgx.Tx, s TaskScope, own record.PhaseRow) (bool, error) {
	input, ok := s.plan.TaskOf(s.walk.Task)
	step, implements := record.StepOfPlace(s.plan.Steps[s.walk.Task], record.TaskPlace{Kind: record.PlaceRetro})
	if !ok || !implements || !input.RerunsStale {
		return false, nil
	}
	held, evidence, err := e.heldFailures(ctx, tx, s.issue, s.plan, input)
	if err != nil || len(held) == 0 {
		return false, err
	}
	var ended *staleRerun
	if own.Role == "" {
		rerun, reruns, err := e.openStaleRerun(ctx, tx, s, evidence)
		if err != nil {
			return false, err
		}
		if reruns {
			ended = &rerun
		}
	}
	first := held[0]
	if _, err := e.store.MarkProcessed(ctx, tx, reportGivenSource, reportGivenKey(s.issue, first.attester, first.entry, input.Task)); err != nil {
		return false, err
	}
	carried, err := e.carryHeld(ctx, tx, s.issue, input, held[1:])
	if err != nil {
		return false, err
	}
	if own.Role != "" {
		carried = withHeld(carried, fmt.Sprintf("Task %s step %d also failed its own work: %s",
			input.Task, s.walk.Place.Position, attestationReport(s.issue, own)))
	}
	as, _ := scopeOn(s.issue, s.plan, first.attester.Task)
	a, _ := evidenceOf(evidence, input.Task, first.attester.Task, first.attester.Place.Position)
	if err := e.returnInput(ctx, tx, as, failTrigger(as.walk), first.row, s, step, a, ended, carried, own); err != nil {
		return false, err
	}
	return true, nil
}

// continueUnreturned continues the no-target failure of an own attester before its task's first
// implementation step (transition). The pass row, read with the pre-move snapshot, chooses only the
// next step: the run ends failed with its report and commit, returning nowhere and keeping no pass.
// A stale rerun first attempts the held external return, which carries both reports and counts
// once (returnHeldReports). With no such return, only that rerun counts a pass, without a backward
// pair, review round or hook. An initial failure counts nothing.
func (e *Engine) continueUnreturned(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind,
	handoff record.PhaseRow, pr *record.PullRequest, reason string, snapshot Snapshot) error {
	issue, w, at := s.issue, s.walk, s.at()
	if task, _ := s.plan.TaskOf(w.Task); task.RerunsStale {
		returned, err := e.returnHeldReports(ctx, tx, s, handoff)
		if err != nil || returned {
			return err
		}
		counts, err := e.countPass(ctx, tx, s)
		if err != nil {
			return err
		}
		if err := e.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, w.Task, counts); err != nil {
			return err
		}
	}
	row, found := w.row(at, passTrigger(w), record.TaskPlace{}, snapshot)
	if !found {
		return fmt.Errorf("continue task %s of %s after step %d failed: its line has no next step", w.Task, issue.Key, w.Place.Position)
	}
	why := fmt.Sprintf("Step %d of task %s failed with no implementation step before it: the task returns nothing and goes on with the report. "+
		"The failed step keeps no pass and runs again once the task's last step passed.", w.Place.Position, w.Task)
	if reason != "" {
		reason += " "
	}
	reason += why
	if lost, ok := w.lostAt(row.ToPlace, e.cfg.Deployment); ok && row.To != phase.Done {
		return e.stopLostRole(ctx, tx, s, lost, endOfTransition(w, trigger, s.placedAt(), stepSite{}, handoff))
	}
	open, err := e.childrenHolding(ctx, tx, issue, s.plan, at, row.To, pr)
	if err != nil {
		return err
	}
	ended, stood := w.endingRole(at), s
	var from phase.Phase
	if len(open) > 0 {
		err = e.holdForChildren(ctx, tx, s, trigger, row.To, row.ToPlace, handoff, pr, reason, open, ended)
	} else {
		from, _, err = e.arrive(ctx, tx, &s, trigger, row.To, row.ToPlace, nil, handoff, pr, reason)
	}
	if err != nil {
		return err
	}
	// Replace the move's end on the scope it left, as returnInput does for a reported own
	// failure. A child hold names the move first too; no start may settle its end before this.
	if err := e.nameMoveEnd(ctx, stood, trigger, stepSite{}, handoff); err != nil {
		return err
	}
	if len(open) > 0 {
		return nil
	}
	return e.startMove(ctx, tx, s, pr, moveStart{into: row.To, role: s.walk.endingRole(row.To),
		start: record.WaitedStart{StartReport: startReport(s.issue, handoff), StartReason: reason,
			StepWaitFrom: from, StartMovedBack: false},
		notice: noticeFor(trigger, s.issue, from, row.To, handoff, reason, ended)})
}

// heldAtStop is what the start of the first step of task, a task of stored that starts again after
// a stop (startAtFirstStep, startReady), carries of the failures of it that a run again of its step
// held when the stop ended that run (heldFailures; R16): a stop withdraws no finding, which R17
// keeps at the head it read, and the failed step keeps no pass, so each such failure goes with the
// restart, its report as a return carries its report, each marked given now (carryHeld), so none is
// given twice or dropped. It is "" where none was held, as for a task that never ran or on a run
// that does not select task attestation (heldFailures); a task a later version removes starts no
// more, so its failures stay on record at their heads.
func (e *Engine) heldAtStop(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string) (string, error) {
	if stored == nil || !stored.TaskAttestations {
		return "", nil
	}
	input, ok := stored.TaskOf(task)
	if !ok {
		return "", nil
	}
	held, _, err := e.heldFailures(ctx, tx, issue, stored, input)
	if err != nil || len(held) == 0 {
		return "", err
	}
	carried, err := e.carryHeld(ctx, tx, issue, input, held)
	if err != nil || carried == "" {
		return "", err
	}
	return fmt.Sprintf("Task %s's stop ended a run again of its step that held these failures of it, which this start carries: %s", task, carried), nil
}

// withHeld is reason, a start's reason, followed by carried, what the start carries of failures a
// run again held (heldAtStop), each as given where the other is "".
func withHeld(reason, carried string) string {
	switch {
	case carried == "":
		return reason
	case reason == "":
		return carried
	}
	return strings.TrimSuffix(reason, ".") + ". " + carried
}

// shareHeld gives each failure that rerun held (heldFailures) to the rework of the return that
// ended it at another head (endStaleRerun): a run that ends as R16 ends a step holds no return any
// more, and that return sent the task back, so each such failure shares its rework (R24) as a
// failure that lands on a rework under way does (shareRework): Legion starts no second return and
// counts none, marks the failure given, and tells its report once to the agent of the step doing
// the rework, on that agent's role topic. It reads the task where the return moved it.
func (e *Engine) shareHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, rerun staleRerun) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	input, _ := stored.TaskOf(rerun.run.Ref.Place().Task)
	held, evidence, err := e.heldFailures(ctx, tx, issue, stored, input)
	if err != nil || len(held) == 0 {
		return err
	}
	for _, h := range held {
		a, _ := evidenceOf(evidence, input.Task, h.attester.Task, h.attester.Place.Position)
		if err := e.shareRework(ctx, tx, issue, stored, input, h.attester, reportGivenKey(issue, h.attester, h.entry, input.Task), h.row, a); err != nil {
			return err
		}
	}
	return nil
}

// returnHeld gives each failure of issue's run that a rerun held and that nothing holds any longer
// (returnAttested): a failure by the step of a task that attests its inputs and waits at its gate,
// of an input that passed its own steps, no step of which runs again now, that still stands at the
// head the failure read, and that Legion has not given yet (reportGivenSource). So the pass of the
// rerun that held it (rerunPassed) leaves its task at its gate, and this returns the task with the
// failure's report before the settle passes its last step again (settleAttestations). An input
// whose work moved since is read again instead (rejoinAttester). It answers whether it gave any.
func (e *Engine) returnHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, evidence []record.Attestation) (bool, error) {
	gave := false
	for _, attester := range stored.Tasks {
		if stored.Implements(attester.Task) || attester.State != record.TaskRunning || attester.StepWait != record.StepWaitAttestation {
			continue
		}
		s, _ := scopeOn(issue, stored, attester.Task)
		role := s.walk.endingRole(s.workPhase())
		entry, pending, err := e.pendingFailure(ctx, tx, s, attester, evidence, func(id string) bool {
			input, _ := stored.TaskOf(id)
			return input.State != record.TaskDone && !input.RerunsStale && stored.PassedOwnSteps(input) && input.JoinedHead != "" &&
				readHeadOf(attester, id) == input.JoinedHead
		})
		if err != nil {
			return false, err
		}
		if !pending {
			continue
		}
		row, err := e.phaseRowOn(ctx, tx, issue, s.walk, role)
		if err != nil {
			return false, err
		}
		if err := e.returnAttested(ctx, tx, s, failTrigger(s.walk), row, entry, evidence); err != nil {
			return false, err
		}
		gave = true
	}
	return gave, nil
}

// shareRework gives the report of row, attester's failure a of input, to the agent of the step that
// does the rework of an earlier return of input, which stands at or before its last implementation
// step (returnAttested), once (given, under reportGivenSource), on that agent's Envoy role topic
// (record.CapPrompt): the failure shares that rework, so Legion starts no second return of input
// and counts none (R24). The agent is the one of the run of input's step, or, where none of this
// run has started, the agent that last ran its role for input.
func (e *Engine) shareRework(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, input, attester record.PlanTask, given string,
	row record.PhaseRow, a record.Attestation) error {
	fresh, err := e.store.MarkProcessed(ctx, tx, reportGivenSource, given)
	if err != nil || !fresh {
		return err
	}
	step, ok := record.StepAt(stored.Steps[input.Task], input.Place)
	if !ok {
		return fmt.Errorf("give task %s's failure of task %s to its rework: the task stands at no step", attester.Task, input.Task)
	}
	role, token := claim.Role(step.Role), claim.Token("")
	run, found, err := e.store.LatestRun(ctx, tx, issue.Key, input.Place.StepPlace(input.Task))
	if err != nil {
		return err
	}
	if found && run.Ref.Generation() == issue.Generation {
		role, token = run.Role, run.Claim
	} else {
		previous, ran, err := e.store.LastRunOfRole(ctx, tx, issue.Key, issue.Generation, input.Task, role)
		if err != nil || !ran {
			return err
		}
		token = previous.Claim
	}
	body := fmt.Sprintf("Task %s's step %d failed task %s at head %s while task %s's rework at step %d is under way: Legion starts no second return of it, "+
		"so take this report into that rework.%s", attester.Task, attester.Place.Position, input.Task, a.ReadHead, input.Task, input.Place.Position,
		attestationReport(issue, row))
	return e.enqueue(ctx, tx, issue.Key, record.CapPrompt{Role: role, Claim: token, Body: body})
}

// waitAttestation holds s's task at its step's gate (record.StepWaitAttestation): it names the end
// of the run the task stands in on trigger, with row's report (nameMoveEnd), writes the wait from
// now, and writes the issue where that wait puts it (putScope), after which s holds the issue as
// written and the plan read again. A task that already waits at the gate is left as it stands, and
// s as the caller read it.
func (e *Engine) waitAttestation(ctx context.Context, tx pgx.Tx, s *TaskScope, trigger TriggerKind, row record.PhaseRow) error {
	if s.walk.Wait == record.StepWaitAttestation {
		return nil
	}
	if err := e.nameMoveEnd(ctx, *s, trigger, stepSite{}, row); err != nil {
		return err
	}
	since := e.now()
	if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitAttestation, &since); err != nil {
		return err
	}
	s.walk.Wait, s.walk.WaitSince = record.StepWaitAttestation, &since
	_, err := e.putScope(ctx, tx, s)
	return err
}

// failTrigger keeps a review's request for changes distinct from every other attestation failure,
// including a deployment-defined role that runs as step.
func failTrigger(w Walk) TriggerKind {
	if w.placePhase() == phase.Reviewing {
		return TriggerReviewRejected
	}
	return TriggerTesterFailed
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

// rerunStale runs again the earliest attesting step that staleStepPass found once
// task's last step passed (R24): its pass went stale, or its own failure before
// any implementation step kept no pass. A role the deployment no longer defines
// stops the task as a move onto that role does (stopLostRole). The move counts no
// return, and starts the step's agent in its own session (R6). Where the step is the task's last,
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
	var from phase.Phase
	if len(open) > 0 {
		err = e.holdForChildren(ctx, tx, s, TriggerStalePass, to, place, record.PhaseRow{}, pr, reason, open, s.walk.endingRole(s.at()))
	} else {
		from, _, err = e.arrive(ctx, tx, &s, TriggerStalePass, to, place, nil, record.PhaseRow{}, pr, "")
	}
	if err != nil {
		return err
	}
	if err := e.store.MarkRerunsStale(ctx, tx, issue.Key, issue.Generation, task.Task); err != nil {
		return err
	}
	if len(open) > 0 {
		return nil
	}
	return e.startMove(ctx, tx, s, pr, moveStart{into: to, role: s.walk.endingRole(to), start: record.WaitedStart{
		StepWaitFrom: from, StartMovedBack: true, StartReason: reason}})
}

// staleRerunReason tells the step why it runs again, which head to read, and how to
// report. A failed own attester kept no pass; a stale pass names the earlier head.
// Both tell the run that it pushes no commit and reports at the task's current head (JoinedHead).
func staleRerunReason(task record.PlanTask, stale record.Attestation) string {
	if stale.Verdict == "fail" {
		return fmt.Sprintf("Step %d of task %s runs again: its earlier failure returned nothing because no implementation step came before it. "+
			"The task's last step has now passed, so read the work at %s. The failed step kept no pass. "+
			"This run pushes no commit; report at %s. A failure counts one return and goes with its report to the next step, "+
			"or joins an external failure's applicable return with both reports.",
			stale.Position, task.Task, task.JoinedHead, task.JoinedHead)
	}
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
// there moves nothing here. Where the run again of a step of the task holds failures of it at the
// head the merge replaced (holdsReturn), that run would read another head once the head moves, so
// it holds them no longer: the task returns once with every held report first, and the head stays
// where it was until the rework's implementation step passes again (returnHeldReports).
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
	returned, err := e.returnHeldReports(ctx, tx, s, record.PhaseRow{})
	if err != nil || returned {
		return err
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
	return e.waitAttestation(ctx, tx, &s, trigger, handoff)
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
		// A failure a rerun held returns its task once nothing holds it, before the task's last
		// step passes again below (returnHeld, R24).
		gave, err := e.returnHeld(ctx, tx, *issue, stored, evidence)
		if err != nil {
			return err
		}
		if gave {
			if issue, err = e.store.Issue(ctx, tx, key); err != nil {
				return err
			}
			if issue == nil {
				continue
			}
			if stored, err = e.store.Plan(ctx, tx, key, issue.Generation); err != nil {
				return err
			}
			if evidence, err = e.store.Attestations(ctx, tx, key, issue.Generation); err != nil {
				return err
			}
		}
		for _, task := range stored.Tasks {
			// A task that stands at its merge while its merger is held runs again each step whose
			// pass the change of its work made stale, beside the merge, and releases its merger once
			// none is (settleMergeRerun): every condition that holds such a start is read again here.
			if task.State == record.TaskRunning && task.Place.Kind == record.PlaceMerge {
				if err := e.settleMergeRerun(ctx, tx, *issue, stored, task, evidence); err != nil {
					return err
				}
			}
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
			if !stored.Implements(task.Task) && rejected && !passedOnDone {
				_, pending, err := e.pendingFailure(ctx, tx, s, task, evidence, func(id string) bool { return !taskIsDone(stored, id) })
				if err != nil {
					return err
				}
				// PassedOwnSteps permits readers beside a rerun, but an external
				// failure it holds must stay at this gate until its return is given.
				// Rejoining now would erase the report's entry and join attempt.
				if pending {
					continue
				}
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
			if at := s.walk.placePhase(); at == phase.Reviewing && !passedOnDone {
				pulls, err := e.roundPullsOn(ctx, tx, s, pr)
				if err != nil {
					return err
				}
				if e.reviewRound(at, row, pulls).outcome != roundApproved {
					continue
				}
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
// being its reviewer's row. A failed input that is not done returns (rejectionReturns) where the
// review's decision is of the head the step's run read, and its report failed the input at the
// head of the input that read held: the head its task's last join read (record.PlanTask's
// JoinedInputs), as record.StoredPlan.CompletionInputs reads it, or the input's PassedHead before
// any join. That holds whatever the input did since (R24): an input that passed its last
// implementation step again at a new head since returns all the same (returnAttested). A review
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
			source := task.JoinedInputs[id]
			if source == "" {
				input, _ := s.plan.TaskOf(id)
				source = input.PassedHead
			}
			if a.ReadHead != row.Decision.Head || a.SourceHead != source {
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

// tellAttestedHeads tells each started dependent of an implementing task that passed its own steps
// each head at which a step passed that task's final work (tellInputHead): a pass that judged the
// task's final implementation head (PassedHead), or one whose read head is that final head. The
// second is the pass of a step between two implementation steps of the task that read the head of
// the one before it (readsEarlierHead) and pushed a commit of its own, at which the last
// implementation step then passed with no commit of its own. tellInputHead's processed mark tells
// each head once to each dependent.
func (e *Engine) tellAttestedHeads(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, evidence []record.Attestation) error {
	for _, task := range stored.Tasks {
		if !stored.Implements(task.Task) || !task.State.StepsPassed() {
			continue
		}
		for _, a := range evidence {
			if a.Task != task.Task || a.SourceHead != task.PassedHead && a.ReadHead != task.PassedHead || a.Verdict != "pass" {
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
