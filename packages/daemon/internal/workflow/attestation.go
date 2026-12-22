package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func evidenceOf(evidence []record.Attestation, task, attester string, position int) (record.Attestation, bool) {
	for _, a := range evidence {
		if a.Task == task && a.Attester == attester && a.Position == position {
			return a, true
		}
	}
	return record.Attestation{}, false
}

// attesterCovered checks all inputs of all the attester's attesting steps. In particular, B is not
// final while a later re-read of the same joined work can still return it alongside A. An input
// other than task, the task the cover is read for, whose work is already on main (onMain names
// those) is covered by a fail too, since such a fail sends no task back (R7; the workflow core's
// attesterCovered). A fail never lets on the task it fails.
func attesterCovered(stored *record.StoredPlan, attester, task string, evidence []record.Attestation, onMain map[string]bool) bool {
	for _, step := range stored.Steps[attester] {
		for _, id := range stored.AttestedInputs(attester, step.Position) {
			input, _ := stored.TaskOf(id)
			a, ok := evidenceOf(evidence, id, attester, step.Position)
			covers := a.Verdict == "pass" || a.Verdict == "fail" && id != task && onMain[id]
			if !ok || input.PassedHead == "" || id != attester && !input.State.StepsPassed() ||
				a.SourceHead != input.PassedHead || !covers || a.ReadHead == "" {
				return false
			}
		}
	}
	return true
}

// A co-read input remains returnable until every attester of that read's inputs has covered it
// (attesterCovered). Otherwise B could become done while another attester returns A, after which C
// must re-read A and B and can still discover a failure in B.
func taskAttested(stored *record.StoredPlan, task string, evidence []record.Attestation, onMain map[string]bool) bool {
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
			if !attesterCovered(stored, attester.Task, task, evidence, onMain) {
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

// onMainTasks is each task of stored whose work is already on main (onMain), for the cover's reads.
func (e *Engine) onMainTasks(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan) (map[string]bool, error) {
	on := make(map[string]bool, len(stored.Tasks))
	for _, task := range stored.Tasks {
		merged, err := e.onMain(ctx, tx, issue, stored, task)
		if err != nil {
			return nil, err
		}
		on[task.Task] = merged
	}
	return on, nil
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

// A final head is the head of the last own-step pass, not a branch tip an ancestry read found, and
// it counts only where a read of it stands for the inputs the task needs now (record.StoredPlan.
// ReadStands).
func (e *Engine) passedHeadCurrent(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (bool, error) {
	if !stored.ReadStands(task, evidence) {
		return false, nil
	}
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return err == nil && (pr == nil || pr.HeadSHA == task.JoinedHead), err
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
		onMain, err := e.onMainTasks(ctx, tx, issue, stored)
		if err != nil {
			return err
		}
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
				!taskAttested(stored, task.Task, evidence, onMain) ||
				!attesterCovered(stored, task.Task, task.Task, evidence, onMain) ||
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
	for _, report := range reports {
		position := task.Place.Position
		if report.StepTask == task.Task && report.StepPlace > 0 {
			position = report.StepPlace
		}
		run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, report.Role)
		if err != nil {
			return err
		}
		// The inputs the report's fail names: the set the settlement resolved where its move carries
		// one (TaskScope.reported, settleByReport), since the evidence alone can hold a read where
		// GitHub still decided the step and name no failed input at all; else the evidence of the
		// report's run and the task's join attempt.
		ids := failedInputs(s.plan, task, position, run.Entry.Entry, evidence)
		if s.reported != nil && len(s.reported.named) > 0 {
			ids = s.reported.named
		}
		for _, id := range ids {
			if _, exists := failed[id]; exists {
				continue
			}
			a, ok := evidenceOf(evidence, id, task.Task, position)
			if !ok {
				// No evidence of this input at this step: the report named it, and the heads its
				// return tells are the input's own passed head and the head the join read.
				input, _ := s.plan.TaskOf(id)
				a = record.Attestation{SourceHead: input.PassedHead, ReadHead: task.JoinedHead}
			}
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
	// No return can take back work already on main (R7): a failed input whose work is on main is
	// told to nobody and not sent back, its defect recorded instead (recordJoinedFailures), as the
	// workflow core's returnAttested reads it (revocable, core/workflow/attest.go:1042-1058).
	returnable := make([]string, 0, len(failedOrder))
	for _, id := range failedOrder {
		input, _ := s.plan.TaskOf(id)
		on, err := e.onMain(ctx, tx, s.issue, s.plan, input)
		if err != nil {
			return err
		}
		if !on {
			returnable = append(returnable, id)
		}
	}
	for _, id := range returnable {
		a := failed[id].evidence
		if err := e.tellInputHead(ctx, tx, s.issue, s.plan, id, a.SourceHead, "failed", a.ReadHead); err != nil {
			return err
		}
	}
	for _, id := range returnable {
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
		step, ok := record.StepOfPlace(stored.Steps[id], record.TaskPlace{Kind: record.PlaceRetro})
		if !ok {
			return fmt.Errorf("return attested task %s: its recorded steps have no implementation", id)
		}
		// This return sends the input back, so its fail keeps the receipt of the return made for it
		// (record.Attestation.ReturnedFor: the row's entry and join attempt, and the input's gap,
		// record.PlanTask.PassGap, which recordPass below leaves as it is, since the record raises the
		// shadow with the pass), as the workflow core's returnAttested keeps it: a later settle tells
		// this rejection from fail evidence a request for changes on GitHub wrote beside a report that
		// returned nothing (core/workflow's returnedFailure). An input the report named with evidence
		// of no step of this attester is no row to mark. A return another attester made already holds
		// its own receipt, and this loop passed over the input above.
		if a := failed[id].evidence; a.Task != "" {
			a.ReturnedFor = record.Receipt(a.Entry, a.Attempt, true, input.PassGap())
			if err := e.store.PutAttestation(ctx, tx, a); err != nil {
				return err
			}
		}
		back, _ := scopeOn(*current, stored, id)
		pr, err := e.scopePullRequestRow(ctx, tx, back)
		if err != nil {
			return err
		}
		to := plan.RunsAs(step.Role)
		open, err := e.childrenHoldingStart(ctx, tx, back.issue, back.plan, to, pr)
		if err != nil {
			return err
		}
		if err := e.recordPass(ctx, tx, back, s.at(), to, pr, len(open) > 0); err != nil {
			return err
		}
		reportText := joinedText
		if reportText == "" {
			reportText = attestationReport(s.issue, report.row)
		}
		why := fmt.Sprintf("task %s step %d failed input %s at %s: %s", task.Task, report.position, id, input.PassedHead, reportText)
		if len(open) > 0 {
			if err := e.holdForChildren(ctx, tx, back, TriggerBackward, to, record.TaskPlace{Kind: record.PlaceStep, Position: step.Position},
				report.row, pr, why, open, back.walk.endingRole(back.at()), nil); err != nil {
				return err
			}
			continue
		}
		from, _, err := e.arrive(ctx, tx, &back, TriggerBackward, to, record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}, nil, report.row, pr, why)
		if err != nil {
			return err
		}
		// pr judges the input's ended work. startMove chooses the new run's pull request.
		if err := e.startMove(ctx, tx, back, pr, moveStart{into: to, role: claim.Role(step.Role),
			start: record.WaitedStart{StepWaitFrom: from, StartMovedBack: true, StartReport: startReport(s.issue, report.row, priorReportsOf(back.walk)), StartReason: why}}); err != nil {
			return err
		}
	}
	return nil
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

// requeueJoin never starts a second session. It uses the normal join/start boundary and carries
// the waiting start unchanged, including its report. A superseded fact starts nothing.
func (e *Engine) requeueJoin(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) error {
	s, _ := scopeOn(issue, stored, task.Task)
	attempt, err := e.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, task.Task, e.now())
	if err != nil {
		return err
	}
	s.walk.Wait, s.walk.JoinAttempt = record.StepWaitJoin, attempt
	return e.startWaited(ctx, tx, s, s.walk.endingRole(s.walk.placePhase()), task.WaitedStart, startMarks{})
}

// mergeAttested runs before arrive: a move can take an already-merged PR and start its retro.
// The task that merges stands as merged at its gate once its own pull request merged: no read of
// its head can send merged work back, so its gate opens on the other tasks alone, and asks no read
// of its head (rule 7b). Otherwise the read of its head is asked at once, while another task still
// runs.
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
	merged, err := e.onMain(ctx, tx, s.issue, stored, task)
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
	onMain, err := e.onMainTasks(ctx, tx, s.issue, stored)
	if err != nil {
		return false, err
	}
	if !joinedCurrent(stored, task) || !taskAttested(stored, task.Task, evidence, onMain) ||
		!attesterCovered(stored, task.Task, task.Task, evidence, onMain) || !containsAttestationHeads(stored, task, evidence) {
		return false, nil
	}
	return e.passedHeadCurrent(ctx, tx, s.issue, stored, task, evidence)
}

// ownPullRequestMerged is whether task's own pull request merged as the issue's work, whoever merged
// it (record.IssueMerged). A merge into another issue's branch is no such merge.
func (e *Engine) ownPullRequestMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return err == nil && record.IssueMerged(pr), err
}

// onMain is whether task's work is already on main by either way R7 names: its own pull request
// merged (ownPullRequestMerged), or the base of its branch holds its passed head (passedHeadOnBase).
// It is the workflow core's onMain (core/workflow's onMain) over the record's fields.
func (e *Engine) onMain(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	if passedHeadOnBase(task) {
		return true, nil
	}
	return e.ownPullRequestMerged(ctx, tx, issue, stored, task)
}

// passedHeadOnBase is R7's other way to main: the base of task's branch holds its passed head, the
// ancestry the read of the base answers (PlanTask.PassedHeadOnBase, kept only while that head still
// stands; the core's PassedHeadOnMain).
func passedHeadOnBase(task record.PlanTask) bool {
	return task.PassedHead != "" && task.PassedHeadOnBase == task.PassedHead
}

// ownWorkOnMain is whether the work of the task s walks is already on main by either way R7 names,
// as the core's onMain reads them: own, the round's own pull request, merged, or the base of the
// task's branch holds its passed head (passedHeadOnBase). A run with no plan rows has no passed
// head, so its own merge alone is read.
func ownWorkOnMain(s TaskScope, own *record.PullRequest) bool {
	if record.IssueMerged(own) {
		return true
	}
	if s.plan == nil {
		return false
	}
	task, ok := s.plan.TaskOf(s.walk.Task)
	return ok && passedHeadOnBase(task)
}

// inputDone is whether need holds no stopped merge (stoppedMergeVerifies): it is done, or its steps
// passed and its work is already on main, so it stands as merged, as the workflow core's gate reads
// it (core/workflow's inputDone).
func (e *Engine) inputDone(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, need record.PlanTask) (bool, error) {
	if need.State == record.TaskDone {
		return true, nil
	}
	if !need.State.StepsPassed() {
		return false, nil
	}
	return e.onMain(ctx, tx, issue, stored, need)
}

// inputsDone is whether each task that task needs holds it no more (inputDone).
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

// returnable is the tasks of failed that a failure can send back: each whose work is not already on
// main (onMain). Work on main stands, so no path of a failure returns it (R7).
func (e *Engine) returnable(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, failed []string) ([]string, error) {
	var back []string
	for _, id := range failed {
		task, _ := stored.TaskOf(id)
		merged, err := e.onMain(ctx, tx, issue, stored, task)
		if err != nil {
			return nil, err
		}
		if !merged {
			back = append(back, id)
		}
	}
	return back, nil
}

// failureOnMain reports whether failed names at least one task and none can go back (returnable).
// The engine uses it when a pull request review requests changes in a round
// (rejectionReturnsWork).
func (e *Engine) failureOnMain(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, failed []string) (bool, error) {
	if len(failed) == 0 {
		return false, nil
	}
	back, err := e.returnable(ctx, tx, issue, stored, failed)
	return err == nil && len(back) == 0, err
}

// githubDecides is the workflow core's githubDecides (core/workflow/attest.go) over the record: a
// review on GitHub, an approval or a request for changes, counts in the review step of the task s
// walks, own being its round's own pull request, unless that task's own work is already on main
// (ownWorkOnMain) or every input the step attests is (failureOnMain of the inputs attested at
// reviewPosition). Where it does not, the report of the step's agent alone decides the step
// (INFRA-3570 spec v135, "A review round": "No review on GitHub decides a round or passes the
// step"; LEGION's rulings of 2026-12-20 12:06Z, and 18:41Z for an attester, whose work is its
// inputs).
func (e *Engine) githubDecides(ctx context.Context, tx pgx.Tx, s TaskScope, own *record.PullRequest) (bool, error) {
	if ownWorkOnMain(s, own) {
		return false, nil
	}
	onMain, err := e.failureOnMain(ctx, tx, s.issue, s.plan, s.plan.AttestedInputs(s.walk.Task, reviewPosition(s)))
	return err == nil && !onMain, err
}

// reviewPosition is the place of the review step the round of the task s walks is of: the
// reviewer's step of the join the task stands at, else the task's own place.
func reviewPosition(s TaskScope) int {
	if joined := s.walk.joinedPlace(claim.RoleReviewer); joined > 0 {
		return joined
	}
	return s.walk.Place.Position
}

// rejectedAttestation is whether a pull request review that requests changes of task's step is
// applied, on a plan that attests or for a task whose own work is on main. own is the round's own
// pull request; rejected the pull request the issue links that the review rejected, nil for the
// task's own. Where GitHub does not decide the step (githubDecides false: the task's own work, or
// every input its step attests, is on main) the request returns nothing and records nothing,
// whatever the review rejected: the verdict of the reviewer's completion decides, and its reviewer
// is told once (tellRequestOnMain). A task that implements is failed by its own review, and a
// rejection of a linked pull request is of other work: both are applied. A task that implements
// nothing fails its inputs; where each it fails is on main, main's.
func (e *Engine) rejectedAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, own, rejected *record.PullRequest) (bool, error) {
	task, _ := s.plan.TaskOf(s.walk.Task)
	// The core's branch (core/workflow's report, its review case: where githubDecides is false the
	// request is told, not applied, tellRequestOnMain): no step changes a task whose own work is on
	// main except to close it, and no return can take back an input on main, so a rejection returns
	// neither that work nor its inputs, and no wait follows it. Own work on main is ownWorkOnMain,
	// R7's two ways: own, the round's own pull request, merged (the one settleReview's guard reads,
	// not a second read of the task's, scopePullRequestRow, which answers none for a run that names
	// no pull request, where the round takes the reviewed one in its place, roundPullsAt), or the
	// base of the task's branch holds its passed head. The plan read below is set: settleReview asks
	// this only in an open round, which a run with no plan rows never has (it stands where
	// derivedStanding puts it).
	if decides, err := e.githubDecides(ctx, tx, s, own); err != nil || !decides {
		if err != nil {
			return false, err
		}
		return false, e.tellRequestOnMain(ctx, tx, s, row, own, rejected)
	}
	if s.plan.Implements(task.Task) {
		return true, nil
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
	// The row keeps the receipt that this fail sent nothing back, under the input's gap as it stands
	// (record.Receipt, record.PlanTask.PassGap): the request for changes made the fail, and the
	// return it asks for is the core's to make, which writes its own receipt over this one. A return
	// of this release, of any attester or of a restart, leaves the gap and the receipt standing; a
	// return of the release before 20261222010428 moves the gap, and the receipt reads then as no
	// record (core/workflow's returnedFailure).
	err = e.store.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation,
		Task: input.Task, Attester: task.Task, Position: position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt,
		SourceHead: input.PassedHead, ReadHead: head, Verdict: "fail", Report: row.HandoffRecord,
		ReturnedFor: record.Receipt(run.Entry.Entry, task.JoinAttempt, false, input.PassGap())})
	return err == nil, err
}

// rejectionReturnsWork is whether a rejected review that fails the inputs failed returns any of
// them. Where the failure is main's (failureOnMain), the rejection is not applied, so nothing waits
// on it or starts its reviewer again, and the reviewer is told once of the pull request the review
// rejected: rejected where the issue links it, else the task's own, at the head of the round's
// decision. The words name the request and leave the verdict to the reviewer's completion (spec
// v135, "A review round"); the told record's key is the core's (tellOnce), so the core's tell of the
// same request tells nothing more.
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
		// The head the linked review decided at, else the pull request's head, as the workflow core's
		// rejectedPull names it (core/workflow/review.go), so the engine's told key and the core's are
		// one for a linked request: the decision's head is the word for the code the review read
		// (concepts.md, "Review signalling"), which a push may have moved past.
		pull, head = prName(rejected.Repo, rejected.Number), rejected.HeadSHA
		if rejected.ReviewDecision != nil && rejected.ReviewDecision.Head != "" {
			head = rejected.ReviewDecision.Head
		}
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d:%s:%s", s.issue.Key, s.issue.Generation, s.walk.Task, run.Entry.Entry, s.walk.JoinAttempt, pull, head)
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-on-main", key)
	if err != nil || !fresh {
		return false, err
	}
	var body string
	if len(failed) == 1 && failed[0] == s.walk.Task {
		body = ownRequestOnMainWords(pull, head, s.walk.Task)
	} else {
		body = inputsRequestOnMainWords(pull, head, s.walk.Task, slices.Sorted(slices.Values(failed)))
	}
	return false, e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}

// ownRequestOnMainWords is what the reviewer of task is told once of a request for changes on GitHub
// of task's own work on main, of pull at head: the request decides nothing, and the verdict of the
// step's completion does (INFRA-3570 spec v135, "A review round"; LEGION's ruling of 2026-12-20
// 12:06Z). They are the workflow core's ownRequestOnMainWords (core/workflow/words_attest.go), so
// whichever of the core and the engine tells first, under their one told key, the reviewer reads the
// same words.
func ownRequestOnMainWords(pull, head, task string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step. Task %s's own work is already on main, "+
		"and a request for changes on GitHub does not decide this step: the verdict of its completion does. A pass records nothing. "+
		"A fail records a defect of the issue, which the issue's next change carries. Nothing was sent back.", pull, head, task, task)
}

// inputsRequestOnMainWords is what the reviewer of task is told once of a request for changes on
// GitHub of pull at head where every task the request fails, failed, is already on main: no return
// can take that work back, and the verdict of the step's completion decides what it records. They
// are the workflow core's inputsRequestOnMainWords (core/workflow/words_attest.go), so the reviewer
// reads the same words whichever of the core and the engine tells first under their one told key.
func inputsRequestOnMainWords(pull, head, task string, failed []string) string {
	return fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task the request fails, %v, is already on main, so no return can take that work back. Nothing was sent back. "+
		"Complete this step with your verdict: a pass records nothing, and a fail records a defect of the issue for each task it fails, which the issue's next change carries; "+
		"name the tasks it fails where the step attests more than one.", pull, head, task, failed)
}

// tellRequestOnMain tells the reviewer of the task s walks, whose step GitHub does not decide
// (githubDecides false), once of the request for changes of its round, as the core tells it
// (core/workflow's tellRequestOnMain and tellReviewerOnce): its told record of kind
// attestation-failure-on-main is keyed on the issue, its generation, the task, its reviewer run's
// entry, its join attempt, the rejected pull request and the head of the decision that rejected it
// (core/workflow's rejectedPull). Where the task's own work is on main (ownWorkOnMain, own the
// round's own pull request) its words are the core's ownRequestOnMainWords; else every input the
// step attests is on main, and they are the core's inputsRequestOnMainWords naming those inputs in
// the plan's order, as the core names them (attestedInputs). Either way the request decides nothing,
// and the verdict of the reviewer's completion does (R7).
func (e *Engine) tellRequestOnMain(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, own, rejected *record.PullRequest) error {
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return err
	}
	token, err := entryWorker(s, claim.RoleReviewer, run)
	if err != nil {
		return err
	}
	pull, head := fmt.Sprintf("task %s's pull request", s.walk.Task), ""
	if row.Decision != nil {
		head = row.Decision.Head
	}
	if rejected != nil {
		pull, head = prName(rejected.Repo, rejected.Number), rejected.HeadSHA
		if rejected.ReviewDecision != nil && rejected.ReviewDecision.Head != "" {
			head = rejected.ReviewDecision.Head
		}
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d:%s:%s", s.issue.Key, s.issue.Generation, s.walk.Task, run.Entry.Entry, s.walk.JoinAttempt, pull, head)
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-on-main", key)
	if err != nil || !fresh {
		return err
	}
	body := ownRequestOnMainWords(pull, head, s.walk.Task)
	if !ownWorkOnMain(s, own) {
		body = inputsRequestOnMainWords(pull, head, s.walk.Task, s.plan.AttestedInputs(s.walk.Task, reviewPosition(s)))
	}
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}

func containsAttestationHeads(stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) bool {
	for key, head := range stored.NeededAttestationHeads(task.Task, evidence) {
		if task.JoinedHead != head && task.JoinedInputs[key] != head {
			return false
		}
	}
	return true
}

// queueAttestationRead asks the ancestry read of task's own head where no read of it stands for the
// inputs it needs now, its needs are done, and its place has a run of its own.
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
	expected, ready := stored.ReadInputs(task.Task, evidence)
	if !ready {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "an input is running").Refusal, Unspent: true}, nil
	}
	if !maps.Equal(expected, fact.SourceHeads) {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the inputs changed during the ancestry read").Refusal, Unspent: true}, nil
	}
	for id, head := range fact.Inputs {
		if id == record.HeadReadKey(task.Task) && head == task.JoinedHead {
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
	// The read compared every input with this head, so its answer replaces what a pass carried, and
	// it names the inputs it compared, the ones it answers for (record.StoredPlan.ReadStands, the
	// core's ReadCompared).
	covered := maps.Clone(fact.Inputs)
	if covered == nil {
		covered = map[string]string{}
	}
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
