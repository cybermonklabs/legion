package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// completionAttestations validates the complete read before handoff writes anything. The proof
// is produced by the route's GitHub read, and is fenced against this transaction's source heads,
// step, entry and join attempt. An unchanged joined read needs no second network operation.
func completionAttestations(s TaskScope, row record.PhaseRow, run record.Run, fact intake.HandoffComplete, current bool) ([]record.Attestation, *intake.Refusal) {
	if !current || s.plan == nil || !s.plan.TaskAttestations || s.walk.Place.Kind != record.PlaceStep {
		if len(fact.FailedTasks) > 0 {
			return nil, refused("FAILED_TASKS_UNEXPECTED", "this completion attests no current inputs; nothing was recorded").Refusal
		}
		return nil, nil
	}
	w := s.of(fact.Role).walk
	inputs := s.plan.AttestedInputs(w.Task, w.Place.Position)
	fails := fact.Verdict == "fail" || fact.Role == claim.RoleReviewer && (len(fact.FailedTasks) > 0 || row.Decision != nil && row.Decision.State == "changes_requested")
	failed, refusal := intake.AttestationReport(s.plan, w.Task, w.Place.Position, fact.FailedTasks, fails)
	if refusal != nil {
		return nil, refusal
	}
	if fact.Role == claim.RoleReviewer && len(failed) > 0 && row.Decision != nil && row.Decision.State == "approved" {
		return nil, refused("FAILED_TASKS_NEED_REJECTION", "an approval cannot report failed implementation inputs; nothing was recorded").Refusal
	}
	step, _ := record.StepAt(w.Steps, w.Place)
	if len(inputs) == 0 && step.Type != plan.TypeImplementation {
		return nil, nil
	}
	if intake.LateAttestationReport(s.plan, w.Task, w.Place.Position, row, run, fact.Commit) {
		return nil, nil
	}
	if w.Wait != record.StepWaitNone {
		return nil, refused("ATTESTATION_WAITING", "This step waits for its inputs or its gate. Nothing was recorded.").Refusal
	}
	task, _ := s.plan.TaskOf(w.Task)
	expected, ready := s.plan.CompletionInputs(w.Task, w.Place.Position)
	if !ready {
		return nil, refused("ATTESTATION_INPUT_RUNNING", "An implementation input has not passed at a recorded head. Nothing was recorded.").Refusal
	}
	proof := fact.AttestationRead
	if proof != nil && (proof.Task != w.Task || proof.Position != w.Place.Position || proof.Entry != run.Entry.Entry || proof.Entry != fact.Entry || proof.Attempt != w.JoinAttempt || proof.Head != fact.Commit || !maps.Equal(proof.Inputs, expected)) {
		return nil, refused("ATTESTATION_STALE_READ", "the ancestry read belongs to another entry, attempt or source head; nothing was recorded").Refusal
	}
	for id, source := range expected {
		if fact.Commit == "" || !(fact.Commit == source || task.JoinedHead == fact.Commit && task.JoinedInputs[id] == source || proof != nil) {
			return nil, refused("ATTESTATION_OLD_HEAD", fmt.Sprintf("read head %s has no proof that it contains task %s at %s; nothing was recorded", fact.Commit, id, source)).Refusal
		}
	}
	result := make([]record.Attestation, 0, len(inputs))
	for _, id := range inputs {
		verdict := "pass"
		if fact.Role == claim.RoleReviewer && !fails {
			verdict = "read"
		}
		if slices.Contains(failed, id) {
			verdict = "fail"
		}
		result = append(result, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: id, Attester: w.Task,
			Position: w.Place.Position, Entry: run.Entry.Entry, Attempt: w.JoinAttempt, SourceHead: expected[id], ReadHead: fact.Commit,
			Verdict: verdict, Report: fact.HandoffRecord})
	}
	return result, nil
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
// final while a later re-read of the same joined work can still return it alongside A.
func attesterCovered(stored *record.StoredPlan, task string, evidence []record.Attestation) bool {
	for _, step := range stored.Steps[task] {
		for _, id := range stored.AttestedInputs(task, step.Position) {
			input, _ := stored.TaskOf(id)
			a, ok := evidenceOf(evidence, id, task, step.Position)
			if !ok || input.PassedHead == "" || id != task && !input.State.StepsPassed() ||
				a.SourceHead != input.PassedHead || a.Verdict != "pass" || a.ReadHead == "" {
				return false
			}
		}
	}
	return true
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

// ownPullRequestMerged is whether task's own pull request merged as the issue's work, whoever merged
// it (record.IssueMerged): its work is merged, so no return of the task can bring in an input its
// head lacks. A merge into another issue's branch is no such merge.
func (e *Engine) ownPullRequestMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return err == nil && record.IssueMerged(pr), err
}

// returnable is the tasks of failed that a failure can send back: each whose own pull request has
// not merged (ownPullRequestMerged). Merged work stands, so no path of a failure returns it, tells
// its implementer of the failure, or tells its dependents it has a head to decide on.
func (e *Engine) returnable(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, failed []string) ([]string, error) {
	var back []string
	for _, id := range failed {
		task, _ := stored.TaskOf(id)
		merged, err := e.ownPullRequestMerged(ctx, tx, issue, stored, task)
		if err != nil {
			return nil, err
		}
		if !merged {
			back = append(back, id)
		}
	}
	return back, nil
}

// failureOnMain is whether a failure that names failed is the failure of main: it names a task, and
// none it names can go back (returnable). Each way a failure of merged work can reach the engine
// asks it before it records anything: a completion's report (onMainFailure), and a pull request
// review that requests changes, joined or not (rejectionReturnsWork). A linked pull request's
// rejection of a task that implements is of other work, not of the task's own, and does not ask it
// (rejectedAttestation).
func (e *Engine) failureOnMain(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, failed []string) (bool, error) {
	if len(failed) == 0 {
		return false, nil
	}
	back, err := e.returnable(ctx, tx, issue, stored, failed)
	return err == nil && len(back) == 0, err
}

// inputDone is whether need holds neither a task that needs it nor the merge's gate: it is done, or
// its steps passed and its own pull request merged, so it stands as merged and is done only as any
// task is, through finishAttested.
func (e *Engine) inputDone(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, need record.PlanTask) (bool, error) {
	if need.State == record.TaskDone {
		return true, nil
	}
	if !need.State.StepsPassed() {
		return false, nil
	}
	return e.ownPullRequestMerged(ctx, tx, issue, stored, need)
}

func (e *Engine) inputsDone(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	for _, id := range task.Needs {
		need, ok := stored.TaskOf(id)
		if !ok {
			return false, nil
		}
		if done, err := e.inputDone(ctx, tx, issue, stored, need); err != nil || !done {
			return false, err
		}
	}
	return true, nil
}

// readLacksInput is whether task implements, its needs are done, a read of its own current head
// stands for the inputs it needs now (record.StoredPlan.ReadStands), and that read lacks one of them: one its join
// takes, or the head at which an input was attested by an attester that does not read task. The
// head cannot change, so no later read of it finds those inputs.
func (e *Engine) readLacksInput(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (bool, error) {
	if !stored.Implements(task.Task) || !stored.ReadStands(task, evidence) {
		return false, nil
	}
	done, err := e.inputsDone(ctx, tx, issue, stored, task)
	if err != nil || !done {
		return false, err
	}
	return !joinedCurrent(stored, task) || !containsAttestationHeads(stored, task, evidence), nil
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

// PassStandsAt is the head the last own-step pass of task stands at: the head the pass recorded
// (record.PlanTask.JoinedHead), or pr's head where the record's forward read from that head to it,
// or from an earlier approved head through it (record.ForwardMergeRead.Through), carries
// (classify.ForwardReadOf, dispatch.ForwardMergeAnswer.Carries): a merge of the base after the pass
// makes no pass stale and runs no step again (R13). It is where the task finishes
// (passedHeadCurrent) and the head its ancestry read reads (outbox's readTaskAttestations,
// attestationJoined). The heads its dependents joined stay those the pass recorded.
func PassStandsAt(task record.PlanTask, pr *record.PullRequest) string {
	if pr != nil && task.JoinedHead != "" {
		read := classify.ForwardReadOf(*pr, task.JoinedHead)
		if read == nil && pr.ForwardRead != nil && pr.ForwardRead.Through == task.JoinedHead {
			read = classify.ForwardReadOf(*pr, pr.ForwardRead.From)
		}
		if read != nil && read.Answer != nil && read.Answer.Carries() {
			return pr.HeadSHA
		}
	}
	return task.JoinedHead
}

// A final head is the head the last own-step pass stands at (PassStandsAt), not a branch tip an
// ancestry read found, and a task is done there only on a read that stands for the inputs it needs
// now.
func (e *Engine) passedHeadCurrent(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (bool, error) {
	if !stored.ReadStands(task, evidence) {
		return false, nil
	}
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return err == nil && (pr == nil || pr.HeadSHA == PassStandsAt(task, pr)), err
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
			if task.State != record.TaskPassed || !joinedCurrent(stored, task) ||
				!taskAttested(stored, task.Task, evidence) || !attesterCovered(stored, task.Task, evidence) ||
				!containsAttestationHeads(stored, task, evidence) {
				continue
			}
			done, err := e.inputsDone(ctx, tx, issue, stored, task)
			if err != nil {
				return err
			}
			if !done {
				continue
			}
			current, err := e.passedHeadCurrent(ctx, tx, issue, stored, task, evidence)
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
func (e *Engine) approveAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow) (bool, error) {
	position := s.walk.Place.Position
	if joined := s.walk.joinedPlace(claim.RoleReviewer); joined > 0 {
		position = joined
	}
	inputs := s.plan.AttestedInputs(s.walk.Task, position)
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
		input, _ := s.plan.TaskOf(id)
		head := row.Decision.Head
		a, read := evidenceOf(evidence, id, task.Task, position)
		if read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.Verdict == "fail" {
			return false, nil
		}
		read = read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.SourceHead == input.PassedHead && a.ReadHead == head && a.Verdict == "read"
		constructed := head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[id] == input.PassedHead
		if input.PassedHead == "" || id != task.Task && !input.State.StepsPassed() || !constructed && !read {
			return false, nil
		}
		approvals = append(approvals, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation, Task: id, Attester: task.Task,
			Position: position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt, SourceHead: input.PassedHead, ReadHead: head, Verdict: "pass", Report: row.HandoffRecord})
	}
	for _, a := range approvals {
		if err := e.store.PutAttestation(ctx, tx, a); err != nil {
			return false, err
		}
	}
	return true, nil
}

func failedInputs(stored *record.StoredPlan, task record.PlanTask, position int, entry int64, evidence []record.Attestation) []string {
	var failed []string
	for _, id := range stored.AttestedInputs(task.Task, position) {
		a, ok := evidenceOf(evidence, id, task.Task, position)
		if ok && a.Verdict == "fail" && a.Entry == entry && a.Attempt == task.JoinAttempt {
			failed = append(failed, id)
		}
	}
	return failed
}

func (e *Engine) returnAttested(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow, joinedReports ...[]record.PhaseRow) error {
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return err
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	var reports []record.PhaseRow
	if len(joinedReports) > 0 {
		reports = joinedReports[0]
	}
	if reports == nil {
		reports = []record.PhaseRow{row}
	}
	type failedReport struct {
		position int
		row      record.PhaseRow
		evidence record.Attestation
	}
	failed := make(map[string]failedReport)
	var failedOrder []string
	countsRound := trigger == TriggerReviewRejected
	for _, report := range reports {
		position := task.Place.Position
		if report.StepTask == task.Task && report.StepPlace > 0 {
			position = report.StepPlace
		}
		run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, report.Role)
		if err != nil {
			return err
		}
		if trigger == TriggerStepFailed && s.walk.reviewFails(run) {
			countsRound = true
		}
		for _, id := range failedInputs(s.plan, task, position, run.Entry.Entry, evidence) {
			if _, exists := failed[id]; exists {
				continue
			}
			a, _ := evidenceOf(evidence, id, task.Task, position)
			failed[id] = failedReport{position: position, row: report, evidence: a}
			failedOrder = append(failedOrder, id)
		}
	}
	if len(failedOrder) == 0 {
		return fmt.Errorf("return inputs of task %s: the failure identifies no failed input", task.Task)
	}
	if err := e.waitAttestation(ctx, tx, s, trigger, row); err != nil {
		return err
	}
	var joinedText string
	if len(reports) > 1 {
		var text strings.Builder
		for _, report := range reports {
			text.WriteString(attestationReport(s.issue, report))
		}
		joinedText = text.String()
	}
	back, err := e.returnable(ctx, tx, s.issue, s.plan, failedOrder)
	if err != nil {
		return err
	}
	for _, id := range back {
		a := failed[id].evidence
		if err := e.tellInputHead(ctx, tx, s.issue, s.plan, id, a.SourceHead, "failed", a.ReadHead); err != nil {
			return err
		}
	}
	for _, id := range back {
		report := failed[id]
		current, err := e.store.Issue(ctx, tx, s.issue.Key)
		if err != nil {
			return err
		}
		stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
		if err != nil {
			return err
		}
		input, _ := stored.TaskOf(id)
		if input.State != record.TaskPassed {
			// Another attester already returned this input. Never start it twice.
			continue
		}
		reportText := joinedText
		if reportText == "" {
			reportText = attestationReport(s.issue, report.row)
		}
		why := fmt.Sprintf("task %s step %d failed input %s at %s: %s", task.Task, report.position, id, input.PassedHead, reportText)
		if err := e.returnToImplementation(ctx, tx, *current, stored, id, s.at(), report.row, why, countsRound); err != nil {
			return err
		}
	}
	return nil
}

// returnToImplementation is the one way a passed task, or the task that merges at the gate, goes
// back to its last implementation step: through the ordinary start, so its implementer's session
// takes the reason. It counts one pass, under the move's pair where the move has one (recordPass),
// and one review round only where countsRound.
func (e *Engine) returnToImplementation(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, id string, from phase.Phase,
	row record.PhaseRow, why string, countsRound bool,
) error {
	step, ok := record.StepOfPlace(stored.Steps[id], record.TaskPlace{Kind: record.PlaceRetro})
	if !ok {
		return fmt.Errorf("return attested task %s: its recorded steps have no implementation", id)
	}
	back, _ := scopeOn(issue, stored, id)
	pr, err := e.scopePullRequestRow(ctx, tx, back)
	if err != nil {
		return err
	}
	to := plan.RunsAs(step.Role)
	open, err := e.childrenHoldingStart(ctx, tx, back.issue, back.plan, to, pr)
	if err != nil {
		return err
	}
	if err := e.recordPass(ctx, tx, back, from, to, pr, len(open) > 0); err != nil {
		return err
	}
	if countsRound {
		if err := e.recordRound(ctx, tx, back.issue, back.walk, pr, open); err != nil {
			return err
		}
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
	if len(open) > 0 {
		return e.holdForChildren(ctx, tx, back, TriggerBackward, to, place, row, pr, why, open, back.walk.endingRole(back.at()), nil)
	}
	waitedFrom, _, err := e.arrive(ctx, tx, &back, TriggerBackward, to, place, nil, row, pr, why)
	if err != nil {
		return err
	}
	// pr judges the task's ended work. startMove chooses the new run's pull request.
	return e.startMove(ctx, tx, back, pr, moveStart{into: to, role: claim.Role(step.Role),
		start: record.WaitedStart{StepWaitFrom: waitedFrom, StartMovedBack: true, StartReport: startReport(issue, row, priorReportsOf(back.walk)), StartReason: why}})
}

// onMainFailure refuses a failure where every task it names is merged as its own work
// (ownPullRequestMerged): the inputs of a task that implements nothing, or an implementing task
// that its own tester or reviewer fails. No return can take that work back, so the failure is
// main's, and the worker passes its step instead. It is refused unspent, and nothing is recorded.
func (e *Engine) onMainFailure(ctx context.Context, tx pgx.Tx, s TaskScope, fact intake.HandoffComplete, evidence []record.Attestation) (*intake.Refusal, error) {
	w := s.of(fact.Role).walk
	if s.plan == nil {
		return nil, nil
	}
	var failed []string
	for _, a := range evidence {
		if a.Verdict == "fail" {
			failed = append(failed, a.Task)
		}
	}
	if onMain, err := e.failureOnMain(ctx, tx, s.issue, s.plan, failed); err != nil || !onMain {
		return nil, err
	}
	slices.Sort(failed)
	return refused("FAILED_INPUTS_ON_MAIN", fmt.Sprintf("the failure of task %s's step names only implementation tasks %s, and the own pull request of each is merged, "+
		"so its work is already merged: the failure is main's, and no return can take that work back. Pass this step (a reviewer "+
		"approves the pull request first, since a review that requests changes fails the step), and tell the architect what fails "+
		"on main. Nothing was recorded.", w.Task, strings.Join(failed, ", "))).Refusal, nil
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
	return e.startWaited(ctx, tx, s, s.walk.endingRole(s.walk.placePhase()), task.WaitedStart)
}

func firstAttestingPlace(stored *record.StoredPlan, task string) record.TaskPlace {
	for _, step := range stored.Steps[task] {
		if record.AttestingStep(step) {
			position := plan.JoinStart(step.Position, func(at int) bool { return stored.Steps[task][at-1].Together })
			return record.TaskPlace{Kind: record.PlaceStep, Position: position}
		}
	}
	return record.TaskPlace{Kind: record.PlaceStep, Position: 1}
}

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
			"read the corrected joined inputs", open, s.walk.endingRole(s.at()), nil); err != nil {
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
	return e.startMove(ctx, tx, s, nil, moveStart{into: to, role: s.walk.endingRole(to), start: record.WaitedStart{
		StepWaitFrom: from, StartMovedBack: true, StartReason: "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."}})
}

// joinedAttestationNeedsRejoin checks every report held at a joined attestation wait. The lead's
// pass cannot hide a later step's failure, and an input-head change requires a fresh join.
func joinedAttestationNeedsRejoin(stored *record.StoredPlan, task record.PlanTask, w Walk, rows []record.PhaseRow) bool {
	if stored.Implements(task.Task) {
		return false
	}
	if !joinedCurrent(stored, task) {
		return true
	}
	for _, position := range w.joinAt(task.Place) {
		role := record.PlaceRoleAt(w.Steps, record.TaskPlace{Kind: record.PlaceStep, Position: position})
		row, _ := record.StepRowOf(rows, role, task.Task, position)
		if row.Verdict == "fail" || row.Decision != nil && row.Decision.State == "changes_requested" {
			return true
		}
	}
	return false
}

// settleAttestations is run for every relevant fact, including boot/replay and late head facts.
// It promotes passed work, re-joins suspended readers and rechecks the sink before any merge move.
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
		for _, task := range stored.Tasks {
			_, inputsReady := stored.JoinInputs(task.Task)
			if !stored.Implements(task.Task) && inputsReady && (task.State == record.TaskPassed || task.State == record.TaskRunning && task.StepWait == record.StepWaitNone &&
				len(task.JoinConflicts) == 0 && !task.JoinUnmerged) && !joinedCurrent(stored, task) {
				if err := e.rejoinAttester(ctx, tx, *issue, stored, task); err != nil {
					return err
				}
				continue
			}
			if task.State != record.TaskRunning || task.StepWait != record.StepWaitAttestation || !inputsReady {
				continue
			}
			s, _ := scopeOn(*issue, stored, task.Task)
			if record.StartHeldByChildren(*issue, stored, task.Task, s.walk.placePhase()) {
				continue
			}
			if s.walk.joins() {
				// A join waits after all its reports, not just the lead's. A failure of either
				// step requires rejoining the repaired inputs even if the lead passed.
				rows, err := e.store.Phases(ctx, tx, issue.Key)
				if err != nil {
					return err
				}
				if joinedAttestationNeedsRejoin(stored, task, s.walk, rows) {
					if err := e.rejoinAttester(ctx, tx, *issue, stored, task); err != nil {
						return err
					}
					continue
				}
				pr, err := e.scopePullRequestRow(ctx, tx, s)
				if err != nil {
					return err
				}
				if err := e.settleJoin(ctx, tx, s, pr); err != nil {
					return err
				}
				continue
			}
			row, err := e.phaseRowOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.walk.placePhase()))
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
			if !stored.Implements(task.Task) && (rejected || !joinedCurrent(stored, task)) {
				if err := e.rejoinAttester(ctx, tx, *issue, stored, task); err != nil {
					return err
				}
				continue
			}
			pr, err := e.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return err
			}
			if at := s.walk.placePhase(); at == phase.Reviewing {
				pulls, err := e.roundPullsOn(ctx, tx, s, pr)
				if err != nil {
					return err
				}
				if e.reviewRound(at, row, pulls).outcome != roundApproved {
					continue
				}
			}
			// The attestation wait ended this step's run. Its historical pr judges the pass;
			// transition leaves the next start to choose and record its own pull request.
			if err := e.transition(ctx, tx, s, passTrigger(s.walk), record.TaskPlace{}, row, pr, ""); err != nil {
				return err
			}
		}
		if err := e.returnLacking(ctx, tx, key); err != nil {
			return err
		}
	}
	return nil
}

// returnLacking is the one place a settle sends back a task whose own head can never finish it: a
// task that passed, or the task that merges where it waits for attestation at the merge's gate,
// whose read lacks an input (readLacksInput) or which no read can serve (unreadable). A head cannot
// change, so only new work can: a task that implements goes back to its last implementation step
// through the ordinary start, naming its head and what it lacks, and a task that merges reaches the
// gate again only through a read of its new head; a task that implements nothing, passed or at the
// gate, is joined again (rejoinAttester), so its own step runs again. A task whose own pull request merged is not
// sent back: it stands as merged (inputDone).
func (e *Engine) returnLacking(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, key, issue.Generation)
	if err != nil || stored == nil || !stored.TaskAttestations {
		return err
	}
	evidence, err := e.store.Attestations(ctx, tx, key, issue.Generation)
	if err != nil {
		return err
	}
	for _, task := range stored.Tasks {
		s, _ := scopeOn(*issue, stored, task.Task)
		if task.State != record.TaskPassed && (task.State != record.TaskRunning || task.StepWait != record.StepWaitAttestation || !s.walk.Merges) {
			continue
		}
		if merged, err := e.ownPullRequestMerged(ctx, tx, *issue, stored, task); err != nil || merged {
			if err != nil {
				return err
			}
			continue
		}
		lacks, err := e.readLacksInput(ctx, tx, *issue, stored, task, evidence)
		if err != nil {
			return err
		}
		var why string
		if lacks {
			why = fmt.Sprintf("task %s head %s does not contain every input it needs: inputs not contained: %s. "+
				"Merge those heads into the task's branch, keep your own commits, and hand off again.",
				task.Task, task.JoinedHead, strings.Join(lackingInputs(stored, task, evidence), ", "))
		} else {
			unreadable, err := e.unreadable(ctx, tx, *issue, stored, task, evidence)
			if err != nil {
				return err
			}
			if !unreadable {
				continue
			}
			if !stored.Implements(task.Task) {
				if err := e.rejoinAttester(ctx, tx, *issue, stored, task); err != nil {
					return err
				}
				continue
			}
			why = fmt.Sprintf("task %s head %s cannot be read for its inputs: its step has no run in this generation of the "+
				"issue. Make sure the task's branch contains every input it needs, keep your own commits, and hand off again.",
				task.Task, task.PassedHead)
		}
		current, err := e.store.Issue(ctx, tx, key)
		if err != nil || current == nil {
			return err
		}
		latest, err := e.store.Plan(ctx, tx, key, current.Generation)
		if err != nil {
			return err
		}
		// A passed task stands in done, which is no phase a move can leave: the return is counted
		// from the step it passed, as a move back from that step would be.
		from := record.PhaseAt(s.walk.Line, s.walk.Place, record.TaskRunning)
		if err := e.returnToImplementation(ctx, tx, *current, latest, task.Task, from, record.PhaseRow{}, why, false); err != nil {
			return err
		}
	}
	return nil
}

// lackingInputs is what a returned task's start names for its implementer to merge: each input its
// attesters need that its head's read did not find, as key=head.
func lackingInputs(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) []string {
	expected, _ := stored.ReadInputs(task.Task, evidence)
	var lacking []string
	for key, head := range expected {
		if task.JoinedInputs[key] != head && task.JoinedHead != head {
			lacking = append(lacking, key+"="+head)
		}
	}
	slices.Sort(lacking)
	return lacking
}

// mergeAttested runs before arrive: a move can take an already-merged PR and start its retro.
// The task that merges stands as merged at its gate once its own pull request merged: no read of
// its head can send merged work back, so its gate opens on the other tasks alone, and the merge
// that took its work moves the issue on to verifying, whose checks find what is missing.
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
	task, _ := stored.TaskOf(s.walk.Task)
	merged, err := e.ownPullRequestMerged(ctx, tx, s.issue, stored, task)
	if err != nil {
		return false, err
	}
	if !merged {
		if err := e.queueAttestationRead(ctx, tx, s.issue, stored, task, evidence); err != nil {
			return false, err
		}
	}
	// The other tasks are every task the one that merges needs, so this decides its inputs too.
	for _, other := range stored.Tasks {
		if other.Task == s.walk.Task {
			continue
		}
		if done, err := e.inputDone(ctx, tx, s.issue, stored, other); err != nil || !done {
			return false, err
		}
	}
	if merged {
		return true, nil
	}
	if !joinedCurrent(stored, task) || !taskAttested(stored, task.Task, evidence) || !attesterCovered(stored, task.Task, evidence) ||
		!containsAttestationHeads(stored, task, evidence) {
		return false, nil
	}
	return e.passedHeadCurrent(ctx, tx, s.issue, stored, task, evidence)
}

// rejectedAttestation is whether a pull request review that requests changes of task's step is
// applied. rejected is the pull request the issue links that the review rejected, nil for the
// task's own. A task that implements is failed by its own review. A rejection of its own pull
// request is applied unless its own pull request merged (rejectionReturnsWork). A rejection of a
// linked pull request is of other work, of which the task's merge says nothing, so it is applied
// and the task goes back to work it. A task that implements nothing fails its inputs, never itself,
// whichever pull request the review rejected: the inputs its evidence or the review names, and
// where every one is merged the failure is main's (rejectionReturnsWork).
func (e *Engine) rejectedAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, rejected *record.PullRequest) (bool, error) {
	task, _ := s.plan.TaskOf(s.walk.Task)
	if s.plan.Implements(task.Task) {
		if rejected != nil {
			return true, nil
		}
		run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return false, err
		}
		return e.rejectionReturnsWork(ctx, tx, s, row, run, []string{task.Task}, nil)
	}
	position := task.Place.Position
	if joined := s.walk.joinedPlace(claim.RoleReviewer); joined > 0 {
		position = joined
	}
	inputs := s.plan.AttestedInputs(task.Task, position)
	if len(inputs) == 0 {
		return true, nil
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return false, err
	}
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, err
	}
	failed := failedInputs(s.plan, task, position, run.Entry.Entry, evidence)
	if len(failed) > 0 && row.Decision != nil {
		for _, id := range failed {
			a, _ := evidenceOf(evidence, id, task.Task, position)
			input, _ := s.plan.TaskOf(id)
			if a.ReadHead != row.Decision.Head || a.SourceHead != input.PassedHead {
				return false, nil
			}
		}
		return e.rejectionReturnsWork(ctx, tx, s, row, run, failed, rejected)
	}
	if len(inputs) != 1 || row.Decision == nil {
		if row.Decision != nil {
			if err := e.clarifyAttestationFailure(ctx, tx, s, row, inputs); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	input, _ := s.plan.TaskOf(inputs[0])
	head := row.Decision.Head
	if input.PassedHead == "" || !(head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[input.Task] == input.PassedHead) {
		return false, nil
	}
	ready, err := e.rejectionReturnsWork(ctx, tx, s, row, run, []string{input.Task}, rejected)
	if err != nil || !ready {
		return false, err
	}
	err = e.store.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation,
		Task: input.Task, Attester: task.Task, Position: position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt,
		SourceHead: input.PassedHead, ReadHead: head, Verdict: "fail", Report: row.HandoffRecord})
	return err == nil, err
}

// rejectionReturnsWork is whether a rejected review that fails the inputs failed returns any of
// them. Where the failure is main's (failureOnMain), the rejection is not applied, so nothing waits
// on it or starts its reviewer again, and the reviewer is told once, as onMainFailure tells a
// completion, of the pull request the review rejected: rejected where the issue links it, else the
// task's own, at the head of the round's decision.
func (e *Engine) rejectionReturnsWork(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, run record.Run, failed []string,
	rejected *record.PullRequest,
) (bool, error) {
	if onMain, err := e.failureOnMain(ctx, tx, s.issue, s.plan, failed); err != nil || !onMain {
		return err == nil, err
	}
	token, err := entryWorker(s, claim.RoleReviewer, run)
	if err != nil {
		return false, err
	}
	pull, head := fmt.Sprintf("task %s's pull request", s.walk.Task), ""
	if row.Decision != nil {
		head = row.Decision.Head
	}
	if rejected != nil {
		pull, head = prName(rejected.Repo, rejected.Number), rejected.HeadSHA
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d:%s", s.issue.Key, s.issue.Generation, s.walk.Task, run.Entry.Entry, s.walk.JoinAttempt, head)
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-on-main", key)
	if err != nil || !fresh {
		return false, err
	}
	sorted := slices.Sorted(slices.Values(failed))
	body := fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every implementation task that step fails, %s, "+
		"is merged as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. "+
		"Approve the pull request, then pass this step, and tell the architect what fails on main.", pull, head, s.walk.Task, strings.Join(sorted, ", "))
	return false, e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}

func containsAttestationHeads(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) bool {
	for key, head := range stored.NeededAttestationHeads(task.Task, evidence) {
		if task.JoinedHead != head && task.JoinedInputs[key] != head {
			return false
		}
	}
	return true
}

// queueAttestationRead asks the ancestry read of task's head where its needs are done and no read
// of its own current head stands for the inputs it needs now (record.StoredPlan.ReadStands). A head is read once for
// those inputs: the read that stands answers for them, whether it found every one or lacks one
// (readLacksInput). A task with no run of its own at its place has no entry to fence the read on
// (unreadable), and is asked none.
func (e *Engine) queueAttestationRead(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) error {
	if stored.ReadStands(task, evidence) {
		return nil
	}
	if done, err := e.inputsDone(ctx, tx, issue, stored, task); err != nil || !done {
		return err
	}
	run, own, err := e.ownRun(ctx, tx, issue, task)
	if err != nil || !own {
		return err
	}
	read := record.TaskBranch{Generation: issue.Generation, Task: task.Task, Attempt: task.JoinAttempt,
		ReadAttestations: true, AttestationPosition: task.Place.Position, AttestationEntry: run.Entry.Entry}
	queued, err := e.store.TaskAttestationReadQueued(ctx, tx, issue.Key, read)
	if err != nil || queued {
		return err
	}
	return e.enqueue(ctx, tx, issue.Key, read)
}

// ownRun is the latest run of task's place and whether it is task's own. The record keeps runs of
// a place across generations, and a plan carried into a generation that ran none of it has none of
// its own: a read fenced on another generation's run is never applied (record.PlanTask.ReadsRun).
func (e *Engine) ownRun(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask) (record.Run, bool, error) {
	run, found, err := e.store.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
	return run, err == nil && found && run.Ref.Task() == task.ID, err
}

// unreadable is whether task's needs are done and its join is ready, with no read of its head
// standing for the inputs it needs now, and no run of its own at its place (ownRun): no read can be
// fenced on such a task, so none can ever finish it. Which tasks it is asked of, and what follows,
// is returnLacking's.
func (e *Engine) unreadable(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (bool, error) {
	if stored.ReadStands(task, evidence) {
		return false, nil
	}
	if _, ready := stored.ReadInputs(task.Task, evidence); !ready {
		return false, nil
	}
	done, err := e.inputsDone(ctx, tx, issue, stored, task)
	if err != nil || !done {
		return false, err
	}
	_, own, err := e.ownRun(ctx, tx, issue, task)
	return err == nil && !own, err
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
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Head != PassStandsAt(task, pr) {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "The branch head has no last-step pass. Nothing was recorded.").Refusal, Unspent: true}, nil
	}
	evidence, err := e.store.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	expected, ready := stored.ReadInputs(task.Task, evidence)
	if !ready {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "an input is running").Refusal, Unspent: true}, nil
	}
	if !maps.Equal(expected, fact.SourceHeads) {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the inputs changed during the ancestry read").Refusal, Unspent: true}, nil
	}
	for id, head := range fact.Inputs {
		if id == record.HeadReadKey(task.Task) && head == fact.Head {
			continue
		}
		if expected[id] != head {
			return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the read contains another source head").Refusal, Unspent: true}, nil
		}
	}
	if pr != nil && pr.HeadSHA != fact.Head {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the pull request moved during the ancestry read").Refusal, Unspent: true}, nil
	}
	// The read compared every input with this head, so its answer replaces what a pass carried, and
	// it names the inputs it compared, the ones it answers for (record.StoredPlan.ReadStands). A read
	// at the head a merge of the base carried the pass to (PassStandsAt) stands for the pass's own
	// head, which that merge holds, so it is kept as a read of that head.
	covered := maps.Clone(fact.Inputs)
	if covered == nil {
		covered = map[string]string{}
	}
	covered[record.HeadReadKey(task.Task)] = task.JoinedHead
	covered[record.ReadInputsKey(task.Task)] = record.ReadInputsDigest(expected)
	if err := e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, task.Task, task.JoinedHead, covered); err != nil {
		return intake.Result{}, err
	}
	_, err = e.putScope(ctx, tx, &s)
	return intake.Result{}, err
}

func attestationReport(issue record.Issue, row record.PhaseRow) string {
	var text strings.Builder
	text.WriteString(startReport(issue, row, priorReports{}))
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
	// Merged work was not returned (returnable), so its implementer has no rejection to read.
	returned, err := e.returnable(ctx, tx, s.issue, s.plan, failedInputs(s.plan, task, run.Ref.Position(), run.Entry.Entry, evidence))
	if err != nil {
		return err
	}
	for _, id := range returned {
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
