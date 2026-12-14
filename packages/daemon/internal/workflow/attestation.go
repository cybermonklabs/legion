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
	w := s.walk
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

// ownHeadCovered accepts a trusted ancestry read or the task's recorded merge at the head its last
// own-step pass stands at (PassStandsAt). The recorded merge still proves that head after GitHub
// deletes its branch. A read of the head the pass recorded covers a head merges of the base carried
// the pass to, since the read that carried it found that head below it.
func ownHeadCovered(task record.PlanTask, pr *record.PullRequest) bool {
	at, read := PassStandsAt(task, pr), task.JoinedInputs["head:"+task.Task]
	return task.JoinedHead != "" && (read == task.JoinedHead || read == at ||
		pr != nil && pr.State == record.PullRequestMerged && pr.HeadSHA == at)
}

// PassStandsAt is the head the last own-step pass of task stands at: the head the pass recorded
// (record.PlanTask.JoinedHead), or pr's head where the record's forward read from that head to it
// carries (classify.ForwardReadOf, dispatch.ForwardMergeAnswer.Carries): a merge of the base after
// the pass makes no pass stale and runs no step again (R13). It is where the task finishes
// (passedHeadCurrent) and the head its ancestry read reads (outbox's readTaskAttestations,
// attestationJoined). The heads its dependents joined stay those the pass recorded.
func PassStandsAt(task record.PlanTask, pr *record.PullRequest) string {
	if pr != nil && task.JoinedHead != "" {
		if read := classify.ForwardReadOf(*pr, task.JoinedHead); read != nil && read.Answer != nil && read.Answer.Carries() {
			return pr.HeadSHA
		}
	}
	return task.JoinedHead
}

// A final head is the head the last own-step pass stands at, not a branch tip an ancestry read found.
func (e *Engine) passedHeadCurrent(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask) (bool, error) {
	if task.JoinedHead == "" {
		return false, nil
	}
	s, _ := scopeOn(issue, stored, task.Task)
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	return (pr == nil || pr.HeadSHA == PassStandsAt(task, pr)) && ownHeadCovered(task, pr), err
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
		input, _ := s.plan.TaskOf(id)
		head := row.Decision.Head
		a, read := evidenceOf(evidence, id, task.Task, task.Place.Position)
		if read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.Verdict == "fail" {
			return false, nil
		}
		read = read && a.Entry == run.Entry.Entry && a.Attempt == task.JoinAttempt && a.SourceHead == input.PassedHead && a.ReadHead == head && a.Verdict == "read"
		constructed := head == input.PassedHead || task.JoinedHead == head && task.JoinedInputs[id] == input.PassedHead
		if input.PassedHead == "" || id != task.Task && !input.State.StepsPassed() || !constructed && !read {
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
	roundFailed := trigger == TriggerReviewRejected || trigger == TriggerTesterFailed || trigger == TriggerStepFailed && s.walk.roundFails(run)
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
		if input.State != record.TaskPassed {
			// Another attester already returned this input. Never start it twice.
			continue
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
		if roundFailed {
			if err := e.recordRound(ctx, tx, back.issue, back.walk, open); err != nil {
				return err
			}
		}
		why := fmt.Sprintf("task %s step %d failed input %s at %s: %s", task.Task, task.Place.Position, id, input.PassedHead, attestationReport(s.issue, row))
		if len(open) > 0 {
			if err := e.holdForChildren(ctx, tx, back, TriggerBackward, to, record.TaskPlace{Kind: record.PlaceStep, Position: step.Position},
				row, pr, why, open, back.walk.endingRole(back.at())); err != nil {
				return err
			}
			continue
		}
		from, _, err := e.arrive(ctx, tx, &back, TriggerBackward, to, record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}, nil, row, pr, why)
		if err != nil {
			return err
		}
		// pr judges the input's ended work. startMove chooses the new run's pull request.
		if err := e.startMove(ctx, tx, back, pr, moveStart{into: to, role: claim.Role(step.Role),
			start: record.WaitedStart{StepWaitFrom: from, StartMovedBack: true, StartReport: startReport(s.issue, row, priorReportsOf(back.walk)), StartReason: why}}); err != nil {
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
			return record.TaskPlace{Kind: record.PlaceStep, Position: step.Position}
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
	return e.startMove(ctx, tx, s, nil, moveStart{into: to, role: s.walk.endingRole(to), start: record.WaitedStart{
		StepWaitFrom: from, StartMovedBack: true, StartReason: "Fetch the task branch and read the corrected joined inputs. Keep your own commits; do not reset the branch."}})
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

func (e *Engine) rejectedAttestation(ctx context.Context, tx pgx.Tx, s TaskScope, row record.PhaseRow) (bool, error) {
	task, _ := s.plan.TaskOf(s.walk.Task)
	inputs := s.plan.AttestedInputs(task.Task, task.Place.Position)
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
	failed := failedInputs(s.plan, task, run.Entry.Entry, evidence)
	if len(failed) > 0 && row.Decision != nil {
		for _, id := range failed {
			a, _ := evidenceOf(evidence, id, task.Task, task.Place.Position)
			input, _ := s.plan.TaskOf(id)
			if a.ReadHead != row.Decision.Head || a.SourceHead != input.PassedHead {
				return false, nil
			}
		}
		return true, nil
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
	err = e.store.PutAttestation(ctx, tx, record.Attestation{Issue: s.issue.Key, Generation: s.issue.Generation,
		Task: input.Task, Attester: task.Task, Position: task.Place.Position, Entry: run.Entry.Entry, Attempt: task.JoinAttempt,
		SourceHead: input.PassedHead, ReadHead: head, Verdict: "fail", Report: row.HandoffRecord})
	return err == nil, err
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
	expected, ready := stored.JoinInputs(task.Task)
	if !ready {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "an input is running").Refusal, Unspent: true}, nil
	}
	maps.Copy(expected, stored.NeededAttestationHeads(task.Task, evidence))
	if !maps.Equal(expected, fact.SourceHeads) {
		return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the inputs changed during the ancestry read").Refusal, Unspent: true}, nil
	}
	for id, head := range fact.Inputs {
		if id == "head:"+task.Task && head == fact.Head {
			continue
		}
		if expected[id] != head {
			return intake.Result{Refusal: refused("ATTESTATION_STALE_READ", "the read contains another source head").Refusal, Unspent: true}, nil
		}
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
