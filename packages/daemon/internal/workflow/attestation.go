package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) clearAttestationReplay(ctx context.Context, tx pgx.Tx, task record.PlanTask) error {
	key := coreworkflow.AttestationReplayKey(task.Task)
	if task.JoinedInputs[key] == "" {
		return nil
	}
	inputs := maps.Clone(task.JoinedInputs)
	delete(inputs, key)
	return e.store.SetJoinedHeads(ctx, tx, task.Issue, task.Generation, task.Task, task.JoinedHead, inputs)
}

// A review decision or joined report can pass an early attester outside the core's report
// handler. Settle that pass through the same rule instead of advancing the ordinary walk.
func (e *Engine) settleAttestationReplay(ctx context.Context, tx pgx.Tx, s TaskScope, row Row, returning bool) (bool, error) {
	if !s.walk.TaskAttestations {
		return false, nil
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	if task.JoinedInputs[coreworkflow.AttestationReplayKey(task.Task)] == "" {
		return false, nil
	}
	if returning {
		return false, e.clearAttestationReplay(ctx, tx, task)
	}
	if row.ToPlace.Rank() <= row.FromPlace.Rank() {
		return false, nil
	}
	since := e.now()
	if err := e.store.SetStepWait(ctx, tx, task.Issue, task.Generation, task.Task, record.StepWaitAttestation, &since); err != nil {
		return true, err
	}
	return true, pastTheSinksHold(e.coreEvents.Settle(ctx, tx, task.Issue, "attestation-replay:"+task.Task))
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
			inputs := stored.AttestationTargets(attester)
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

func attestsOtherWork(inputs []string, task string) bool {
	return len(inputs) > 1 || len(inputs) == 1 && inputs[0] != task
}

// failedInputsAtHead also checks that each failed input still has the head the step read.
func failedInputsAtHead(stored *record.StoredPlan, task record.PlanTask, position int, entry int64, head string,
	evidence []record.Attestation,
) ([]string, bool) {
	failed := failedInputs(stored, task, position, entry, evidence)
	for _, id := range failed {
		a, _ := evidenceOf(evidence, id, task.Task, position)
		input, _ := stored.TaskOf(id)
		if a.ReadHead != head || a.SourceHead != input.PassedHead {
			return nil, false
		}
	}
	return failed, true
}

type failedAttestation struct {
	row      record.PhaseRow
	evidence record.Attestation
}

func appendFailedAttestations(failed []failedAttestation, task string, position int, row record.PhaseRow,
	evidence []record.Attestation, ids []string,
) []failedAttestation {
	for _, id := range ids {
		if id == task || slices.ContainsFunc(failed, func(f failedAttestation) bool { return f.evidence.Task == id }) {
			continue
		}
		a, _ := evidenceOf(evidence, id, task, position)
		failed = append(failed, failedAttestation{row: row, evidence: a})
	}
	return failed
}

func (e *Engine) returnAttested(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow, joinedReports ...[]record.PhaseRow) error {
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return err
	}
	var reports []record.PhaseRow
	if len(joinedReports) > 0 {
		reports = joinedReports[0]
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	if reports == nil {
		reports = []record.PhaseRow{row}
	}
	var failed []failedAttestation
	for _, report := range reports {
		position := task.Place.Position
		if report.StepTask == task.Task && report.StepPlace > 0 {
			position = report.StepPlace
		}
		run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, report.Role)
		if err != nil {
			return err
		}
		ids := failedInputs(s.plan, task, position, run.Entry.Entry, evidence)
		failed = appendFailedAttestations(failed, task.Task, position, report, evidence, ids)
	}
	return e.returnAttestedEvidence(ctx, tx, s, trigger, row, reports, failed, false)
}

// returnAttestedEvidence returns other work already identified and fenced by the reporting steps.
// The caller returns the attester's own work separately if it too was identified.
func (e *Engine) returnAttestedEvidence(ctx context.Context, tx pgx.Tx, s TaskScope, trigger TriggerKind, row record.PhaseRow,
	reports []record.PhaseRow, failed []failedAttestation, ownFailed bool,
) error {
	if len(failed) == 0 {
		return fmt.Errorf("return inputs of task %s: the failure identifies no failed input", s.walk.Task)
	}
	if !ownFailed {
		if _, err := e.waitAttestation(ctx, tx, &s, trigger, row); err != nil {
			return err
		}
	}
	var joinedText string
	if len(reports) > 1 {
		var text strings.Builder
		for _, report := range reports {
			text.WriteString(attestationReport(s.issue, report))
		}
		joinedText = text.String()
	}
	for _, report := range failed {
		a := report.evidence
		if err := e.tellInputHead(ctx, tx, s.issue, s.plan, a.Task, a.SourceHead, "failed", a.ReadHead); err != nil {
			return err
		}
	}
	held := false
	for _, report := range failed {
		id := report.evidence.Task
		current, err := e.store.Issue(ctx, tx, s.issue.Key)
		if err != nil {
			return err
		}
		stored, err := e.store.Plan(ctx, tx, s.issue.Key, s.issue.Generation)
		if err != nil {
			return err
		}
		input, _ := stored.TaskOf(id)
		if input.State != record.TaskPassed && input.State != record.TaskDone {
			// Another attester may already have returned this input.
			continue
		}
		if input.State == record.TaskDone {
			merged, err := e.ownPullRequestMerged(ctx, tx, *current, stored, input)
			if err != nil {
				return err
			}
			if merged {
				continue
			}
		}
		// While the issue's merged work verifies, a failed passed input stays passed and waits
		// for that verifying. The settle clears the wait when no task verifies (releaseVerifying).
		if current.OwnState == record.IssueVerifying {
			if input.State == record.TaskPassed && input.StepWait != record.StepWaitVerifying {
				since := e.now()
				if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, id, record.StepWaitVerifying, &since); err != nil {
					return err
				}
			}
			held = true
			continue
		}
		if err := e.clearAttestationReplay(ctx, tx, input); err != nil {
			return err
		}
		step, ok := record.StepOfPlace(stored.Steps[id], record.TaskPlace{Kind: record.PlaceRetro})
		if !ok {
			return fmt.Errorf("return attested task %s: its recorded steps have no implementation", id)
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
		why := fmt.Sprintf("task %s step %d failed input %s at %s: %s", s.walk.Task, report.evidence.Position, id, input.PassedHead, reportText)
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
	if !held || ownFailed {
		return nil
	}
	// Its inputs stay where they stand until the verifying ends, so the attester waits for that
	// verifying rather than for its attestation, as the core's attester does (rejoinAttester's
	// hold): once no task verifies, releaseVerifying restores its attestation wait and the
	// attestation pass can rejoin it. A hold moves no task, so the issue, after the tells above, is
	// then written where its tasks put it now (putScope), as the core's save writes it on a wait
	// into the verifying (saveTasks).
	since := e.now()
	if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitVerifying, &since); err != nil {
		return err
	}
	current, err := e.store.Issue(ctx, tx, s.issue.Key)
	if err != nil {
		return err
	}
	s.issue = *current
	_, err = e.putScope(ctx, tx, &s)
	return err
}

// waitAttestation closes the step's run and refreshes s after entering the wait. It reports
// whether it wrote a new wait, so only the first entry into the merge gate starts its attesters.
func (e *Engine) waitAttestation(ctx context.Context, tx pgx.Tx, s *TaskScope, trigger TriggerKind, row record.PhaseRow) (bool, error) {
	if s.walk.Wait == record.StepWaitAttestation {
		return false, nil
	}
	if err := e.nameMoveEnd(ctx, *s, trigger, stepSite{}, row); err != nil {
		return false, err
	}
	since := e.now()
	if err := e.store.SetStepWait(ctx, tx, s.issue.Key, s.issue.Generation, s.walk.Task, record.StepWaitAttestation, &since); err != nil {
		return false, err
	}
	s.walk.Wait, s.walk.WaitSince = record.StepWaitAttestation, &since
	_, err := e.putScope(ctx, tx, s)
	return err == nil, err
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
	s.plan = stored
	ready, read, err := e.coreEvents.MergeGateJudgement(ctx, tx, s.issue.Key, s.walk.Task)
	if err != nil || !read {
		return ready, err
	}
	task, _ := stored.TaskOf(s.walk.Task)
	return ready, e.queueTaskAncestryRead(ctx, tx, s.issue, task)
}

// ownPullRequestMerged is whether task's own pull request merged as the issue's work, whoever merged
// it (record.IssueMerged). A merge into another issue's branch is no such merge.
func (e *Engine) ownPullRequestMerged(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return err == nil && record.IssueMerged(pr), err
}

// inputDone is whether need holds no stopped merge (stoppedMergeVerifies): it is done, or its steps
// passed and its own pull request merged, so it stands as merged, as the workflow core's gate reads
// it (core/workflow's inputDone).
func (e *Engine) inputDone(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, need record.PlanTask) (bool, error) {
	if need.State == record.TaskDone {
		return true, nil
	}
	if !need.State.StepsPassed() {
		return false, nil
	}
	return e.ownPullRequestMerged(ctx, tx, issue, stored, need)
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

// returnable is the tasks of failed that a failure can send back: each whose own pull request has
// not merged (ownPullRequestMerged). Merged work stands, so no path of a failure returns it.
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

// rejectedAttestation decides whether the round can continue the attester's ordinary return
// or joined report. Its second result says whether it already handled failed inputs. A request
// that attests several tasks needs fail evidence at the decision's head for this entry and attempt;
// it cannot decide on the attester's own work by default.
func (e *Engine) rejectedAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, own, rejected *record.PullRequest, joined int) (bool, bool, error) {
	task, _ := s.plan.TaskOf(s.walk.Task)
	// The core's branch (core/workflow's rejectedAttestation and rejectionTell): no step changes a task
	// whose own work is on main except to close it, so a rejection returns neither that work nor its
	// inputs, and no wait follows it. own is the round's own pull request, the one settleReview's guard
	// reads, not a second read of the task's (scopePullRequestRow): that read answers none for a run
	// that names no pull request, where the round takes the reviewed one in its place (roundPullsAt).
	// No record holds whether the task's passed head is on main (the core's PassedHeadOnMain), so its
	// own merge alone is read, on any plan. The plan read below is set: settleReview asks this only in
	// an open round, which a run with no plan rows never has (it stands where derivedStanding puts it).
	if record.IssueMerged(own) {
		return false, false, e.tellOwnWorkOnMain(ctx, tx, s, row, rejected)
	}
	position := task.Place.Position
	if joined > 0 {
		position = joined
	}
	inputs := s.plan.AttestedInputs(task.Task, position)
	if !attestsOtherWork(inputs, task.Task) {
		return true, false, nil
	}
	evidence, err := e.store.Attestations(ctx, tx, s.issue.Key, s.issue.Generation)
	if err != nil {
		return false, false, err
	}
	run, err := e.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
	if err != nil {
		return false, false, err
	}
	var failed []string
	if row.Decision != nil {
		var current bool
		failed, current = failedInputsAtHead(s.plan, task, position, run.Entry.Entry, row.Decision.Head, evidence)
		if !current {
			return false, false, nil
		}
	}
	if len(failed) > 0 {
		back, err := e.returnableRejection(ctx, tx, s, row, run, failed, rejected)
		if err != nil || len(back) == 0 {
			return false, false, err
		}
		if joined > 0 || !s.plan.Implements(task.Task) {
			return true, false, nil
		}
		ownFailed := slices.Contains(back, task.Task)
		if ownFailed && len(back) == 1 {
			return true, false, nil
		}
		reports := appendFailedAttestations(nil, task.Task, position, row, evidence, back)
		if err := e.returnAttestedEvidence(ctx, tx, s, TriggerReviewRejected, row, nil, reports, ownFailed); err != nil {
			return false, false, err
		}
		return ownFailed, true, nil
	}
	if len(inputs) != 1 || row.Decision == nil || s.plan.Implements(task.Task) {
		if row.Decision != nil {
			return false, false, e.clarifyAttestationFailure(ctx, tx, s, claim.RoleReviewer, run, row.Decision.Head, inputs)
		}
		return false, false, nil
	}
	input, _ := s.plan.TaskOf(inputs[0])
	head := row.Decision.Head
	if input.PassedHead == "" || !(head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[input.Task] == input.PassedHead) {
		return false, false, nil
	}
	back, err := e.returnableRejection(ctx, tx, s, row, run, []string{input.Task}, rejected)
	if err != nil || len(back) == 0 {
		return false, false, err
	}
	err = e.store.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation,
		Task: input.Task, Attester: task.Task, Position: position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt,
		SourceHead: input.PassedHead, ReadHead: head, Verdict: "fail", Report: row.HandoffRecord})
	return err == nil, false, err
}

// returnableRejection returns the failed inputs that are not on main. If they are all on main,
// nothing returns and the reviewer is told once at the head of the round's decision.
func (e *Engine) returnableRejection(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, run record.Run, failed []string,
	rejected *record.PullRequest,
) ([]string, error) {
	if back, err := e.returnable(ctx, tx, s.issue, s.plan, failed); err != nil || len(back) != 0 {
		return back, err
	}
	token, err := entryWorker(s, claim.RoleReviewer, run)
	if err != nil {
		return nil, err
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
		return nil, err
	}
	sorted := slices.Sorted(slices.Values(failed))
	body := fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every implementation task that step fails, %s, "+
		"is merged as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. "+
		"Approve the pull request, then pass this step, and tell the architect what fails on main.", pull, head, s.walk.Task, strings.Join(sorted, ", "))
	return nil, e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}

// tellOwnWorkOnMain tells the reviewer of the task s walks, whose own pull request merged, once
// that the rejection of its round is main's failure, as the core tells it (core/workflow's
// tellRejection, rejectionTell and tellReviewerOnce): its told record of kind
// attestation-failure-on-main is keyed on the issue, its generation, the task, its reviewer run's
// entry, its join attempt, the rejected pull request and the head of the decision that rejected it
// (core/workflow's rejectedPull), and its words are the core's failureOnMainWords, the failure
// naming the task.
func (e *Engine) tellOwnWorkOnMain(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow, rejected *record.PullRequest) error {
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
	body := fmt.Sprintf("A review of %s at head %s requested changes in task %s's step, and every task that step fails, %v, is merged to main as that task's own work, so no return can take that work back: the failure is main's. Nothing was sent back. "+
		"Approve the pull request, then pass this step, and tell the architect what fails on main.", pull, head, s.walk.Task, []string{s.walk.Task})
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: claim.RoleReviewer, Claim: token, Body: body})
}

// containsAttestationHeads is the engine's own copy of the attestation-head fence, read only through
// mergeAttested, at the gate of a move into a merge, and it reads every task. The workflow core
// alone scopes the fence to a task that implements or merges (core/workflow
// containsAttestationHeads). The core settles each issue a fact writes at the end of that fact
// (SettleFact): it makes done a task this copy held back, and moves on the task that merges where
// this gate left it waiting. So this copy can only delay a task to the end of its fact.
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
	return e.queueTaskAncestryRead(ctx, tx, issue, task)
}

func (e *Engine) queueTaskAncestryRead(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask) error {
	run, own, err := e.ownRun(ctx, tx, issue, task)
	if err != nil || !own {
		return err
	}
	read := record.TaskBranch{Generation: issue.Generation, Task: task.Task, Attempt: task.JoinAttempt, Allocation: task.BranchAllocation,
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
	// The read is of the joined head, a commit that does not change, so where the task's pull request
	// stands now does not fence it: whether a pass at the joined head stands at the pull request's
	// head is the workflow core's to read (its carriedTo and passedHeadCurrent). The read compared
	// every input with this head, so its answer replaces what a pass carried, and names the inputs
	// it compared: their digest and the inputs themselves beside it (record.ReadCompared).
	covered := record.ReadAnswered(fact.Inputs, task.Task, expected)
	if key := coreworkflow.AttestationReplayKey(task.Task); task.JoinedInputs[key] != "" {
		covered[key] = task.JoinedInputs[key]
	}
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
			if a.Task != task.Task || !stored.CurrentAttestationPass(a, task.PassedHead) {
				continue
			}
			if err := e.tellInputHead(ctx, tx, issue, stored, task.Task, task.PassedHead, "passed", a.ReadHead); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) clarifyAttestationFailure(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, run record.Run,
	head string, inputs []string,
) error {
	token, err := entryWorker(s, role, run)
	if err != nil {
		return err
	}
	key := fmt.Sprintf("%s:%d:%s:%d:%d:%s", s.issue.Key, s.issue.Generation, s.walk.Task, run.Entry.Entry, s.walk.JoinAttempt, head)
	if role != claim.RoleReviewer {
		key += ":" + string(role)
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, "attestation-failure-clarification", key)
	if err != nil || !fresh {
		return err
	}
	step, outcome := "review", "requested changes"
	if role == claim.RoleTester {
		step, outcome = "test", "failed"
	}
	body := fmt.Sprintf("Your %s of task %s at head %s %s. It reads implementation tasks %v. "+
		"Complete the %s with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. "+
		"No input returned because the failure identifies no tasks.", step, s.walk.Task, head, outcome, inputs, step)
	return e.enqueue(ctx, tx, s.issue.Key, record.CapPrompt{Role: role, Claim: token, Body: body})
}
