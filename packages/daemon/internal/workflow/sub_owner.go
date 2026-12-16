package workflow

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// OwnerJoinConfig is the effective default line used by the owner-join fences.
func (e *Engine) OwnerJoinConfig() record.OwnerJoinConfig {
	return record.OwnerJoinConfig{DefaultSteps: e.cfg.DefaultSteps}
}

// startSubOwner records the task-bound attempt before it queues its fenced delivery.
func (e *Engine) startSubOwner(ctx context.Context, tx pgx.Tx, s TaskScope) (record.Issue, error) {
	issue := s.issue
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok || task.Owner == "" {
		return issue, fmt.Errorf("start sub-owner of %s: task %s has no sub-owner", issue.Key, s.walk.Task)
	}
	current, open, err := e.store.OwnerRunOfTask(ctx, tx, s.taskID)
	if err != nil {
		return issue, err
	}
	if !open {
		var token claim.Token
		previous, exists, err := e.store.LatestOwnerRunOfTask(ctx, tx, s.taskID)
		if err != nil {
			return issue, err
		}
		if exists {
			token = previous.Claim
		} else {
			project, err := claim.ProjectToken(issue.Project)
			if err != nil {
				return issue, err
			}
			claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
			if err != nil {
				return issue, err
			}
			used := make(map[claim.Token]bool, len(claims))
			for _, held := range claims {
				used[held.Token] = true
			}
			for _, other := range s.plan.Tasks {
				if other.Owner == "" || other.Task == task.Task {
					continue
				}
				prior, held, err := e.store.LatestOwnerRunOfTask(ctx, tx, other.ID)
				if err != nil {
					return issue, err
				}
				if held {
					used[prior.Claim] = true
				}
			}
			for number := 1; ; number++ {
				name := claim.RoleAgentName(claim.RoleSubOwner)
				if number >= claim.FirstAgentNumber {
					name = claim.NumberedAgentName(claim.RoleSubOwner, number)
				}
				token, err = claim.AgentToken(project, issue.Key, name)
				if err != nil {
					return issue, err
				}
				if !used[token] {
					break
				}
			}
		}
		current, err = e.store.StartOwnerRun(ctx, tx, s.taskID, token, claim.Role(task.Owner), e.now())
		if err != nil {
			return issue, err
		}
	}
	if err := e.store.MoveTask(ctx, tx, s.taskID, record.TaskPlace{Kind: record.PlaceOwner}, record.TaskRunning); err != nil {
		return issue, err
	}
	issue.OwnState = record.IssueStateNone
	issue, err = e.writeIssue(ctx, tx, issue)
	if err != nil {
		return issue, err
	}
	text := fmt.Sprintf("Issue: %s. Task: %s.\nOwner run: %s.\n\n%s", issue.Key, task.Task, current.ID.String(), task.BlockText)
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleSubOwner, Claim: current.Claim,
		Task: text, PlanTask: task.Task, Generation: issue.Generation, Phase: phase.Step, OwnerRunID: current.ID.String(),
	}); err != nil {
		return issue, err
	}
	return issue, nil
}

// fenceOwnerRuns prevents delayed starts and reports from acting after an issue leaves its run.
func (e *Engine) fenceOwnerRuns(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	for _, task := range stored.Tasks {
		if task.Owner == "" {
			continue
		}
		run, open, err := e.store.OwnerRunOfTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if !open {
			continue
		}
		stopped, err := e.store.StopOwnerRun(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		if !stopped {
			return fmt.Errorf("fence the sub-owner of task %s of %s: its run changed", task.Task, issue.Key)
		}
	}
	return nil
}

// planGiver rechecks the owner attempt under the fact lock, after the API's earlier read.
func (e *Engine) planGiver(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven) (plan.Giver, *intake.Refusal, error) {
	if fact.OwnerRunID == "" {
		return "", nil, nil
	}
	stale := func() *intake.Refusal {
		return refused("OWNER_RUN_STALE", "the sub-owner attempt is no longer current for this issue; nothing was recorded").Refusal
	}
	id, err := record.ParseOwnerRunID(fact.OwnerRunID)
	if err != nil {
		return "", stale(), nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return "", nil, err
	}
	if issue == nil || issue.Generation != fact.Generation {
		return "", stale(), nil
	}
	run, open, err := e.store.OwnerRunOfClaim(ctx, tx, issue.Key, issue.Generation, fact.GivenBy)
	if err != nil {
		return "", nil, err
	}
	if !open || run.ID.String() != id.String() || run.Claim != fact.GivenBy {
		return "", stale(), nil
	}
	taskID := run.ID.Task()
	if taskID.Issue() != issue.Key || taskID.Generation() != issue.Generation {
		return "", stale(), nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return "", nil, err
	}
	task, ok := stored.TaskOf(taskID.String())
	if !ok || task.ID != taskID || task.Owner == "" || task.State != record.TaskRunning ||
		task.Place.Kind != record.PlaceOwner || claim.Role(task.Owner) != run.Role {
		return "", stale(), nil
	}
	return plan.Giver(task.Task), nil, nil
}

// stopOwnerParts checks every descendant before stopping any, so a refusal leaves the subtree intact.
func (e *Engine) stopOwnerParts(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, owner, why string) (*intake.Refusal, error) {
	children := make(map[string][]string)
	for _, task := range stored.Tasks {
		if task.PartOf != "" {
			children[task.PartOf] = append(children[task.PartOf], task.Task)
		}
	}
	pending := []string{owner}
	seen := map[string]bool{owner: true}
	var descendants []string
	for len(pending) != 0 {
		parent := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, id := range children[parent] {
			if seen[id] {
				continue
			}
			seen[id] = true
			pending = append(pending, id)
			task, ok := stored.TaskOf(id)
			if !ok || task.State == record.TaskStopped || task.State == record.TaskDone || task.State == record.TaskLeft {
				continue
			}
			scope, ok := scopeOn(issue, stored, id)
			if !ok {
				return nil, fmt.Errorf("stop part %s of %s: its task is missing", id, owner)
			}
			if refusal := stopRefusal(scope); refusal != nil {
				return refusal, nil
			}
			descendants = append(descendants, id)
		}
	}
	for _, id := range descendants {
		now, err := e.store.Issue(ctx, tx, issue.Key)
		if err != nil {
			return nil, err
		}
		if now == nil {
			return nil, fmt.Errorf("stop part %s: issue %s is missing", id, issue.Key)
		}
		scope, err := e.scopeOf(ctx, tx, *now, id)
		if err != nil {
			return nil, err
		}
		if refusal, err := e.stopTask(ctx, tx, scope, why, why, stepStopped, false); err != nil || refusal != nil {
			return refusal, err
		}
	}
	return nil, nil
}

// queueOwnerJoins reconciles each running owner's current completed parts. The store's snapshot
// fence leaves an unchanged in-flight or completed join alone.
func (e *Engine) queueOwnerJoins(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	if !record.InWorkflow(issue) {
		return nil
	}
	left, err := record.TreeLeft(ctx, e.store, tx, issue.Tree)
	if err != nil || left {
		return err
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil {
		return err
	}
	for _, task := range stored.Tasks {
		if task.Owner == "" || task.State != record.TaskRunning || task.Place.Kind != record.PlaceOwner {
			continue
		}
		run, open, err := e.store.OwnerRunOfTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		if !open {
			continue
		}
		join, created, err := e.store.BeginOwnerJoin(ctx, tx, run.ID, run.Claim, task.BranchOf(issue.Key), e.OwnerJoinConfig())
		if err != nil {
			return err
		}
		if created {
			if err := e.enqueue(ctx, tx, issue.Key, join); err != nil {
				return err
			}
		}
	}
	return nil
}

// ownerJoined accepts only the still-current snapshot; the same transaction tells its owner.
func (e *Engine) ownerJoined(ctx context.Context, tx pgx.Tx, fact intake.OwnerJoined) (intake.Result, error) {
	applied, err := e.store.ApplyOwnerJoin(ctx, tx, fact.Join, e.OwnerJoinConfig())
	if err != nil || !applied {
		return intake.Result{}, err
	}
	id, err := record.ParseOwnerRunID(fact.Join.OwnerRunID)
	if err != nil {
		return intake.Result{}, err
	}
	run, open, err := e.store.OwnerRunOfTask(ctx, tx, id.Task())
	if err != nil || !open || run.ID.String() != id.String() {
		return intake.Result{}, err
	}
	var message string
	if len(fact.Join.Conflicts) != 0 {
		message = fmt.Sprintf("The parts of task %s of %s did not join: %s. Add a part that needs them and repairs the join.",
			fact.Join.Task, fact.Join.Issue, strings.Join(fact.Join.Conflicts, ", "))
	} else {
		message = fmt.Sprintf("The parts of task %s of %s joined at %s (join attempt %d). Report your pass at that head with owner run %s and owner join attempt %d.",
			fact.Join.Task, fact.Join.Issue, fact.Join.Head, fact.Join.Attempt, fact.Join.OwnerRunID, fact.Join.Attempt)
	}
	if err := e.enqueue(ctx, tx, fact.Join.Issue, record.RoleMessage{Role: string(run.Claim), Body: message}); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

// ownerRunCompleted accepts a report only for its exact authenticated attempt and current join.
func (e *Engine) ownerRunCompleted(ctx context.Context, tx pgx.Tx, fact intake.OwnerRunCompleted) (intake.Result, error) {
	refuse := func(code, message string) (intake.Result, error) {
		return intake.Result{Refusal: refused(code, message).Refusal, Unspent: true}, nil
	}
	id, err := record.ParseOwnerRunID(fact.OwnerRunID)
	if err != nil || id.Task().Issue() != fact.Issue || id.Task().Generation() != fact.Generation || fact.Caller == "" {
		return refuse("OWNER_RUN_STALE", "the sub-owner attempt is not current; nothing was recorded")
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || issue.Generation != fact.Generation {
		return refuse("OWNER_RUN_STALE", "the sub-owner attempt is not current; nothing was recorded")
	}
	run, found, err := e.store.LatestOwnerRunOfTask(ctx, tx, id.Task())
	if err != nil {
		return intake.Result{}, err
	}
	if !found || run.ID.String() != id.String() || run.Claim != fact.Caller {
		return refuse("OWNER_RUN_STALE", "the sub-owner attempt is not current; nothing was recorded")
	}
	if fact.Verdict != "pass" || fact.Summary == "" || fact.Commit == "" || fact.JoinAttempt <= 0 {
		return refuse("OWNER_REPORT_INVALID", "the sub-owner must report a pass, its summary, joined head and join attempt; nothing was recorded")
	}
	report := record.OwnerReport{Head: fact.Commit, JoinAttempt: fact.JoinAttempt, Verdict: fact.Verdict, Summary: fact.Summary}
	if run.Reported {
		result, err := e.store.FinishOwnerRun(ctx, tx, id, fact.Caller, report, e.OwnerJoinConfig())
		if err != nil {
			return intake.Result{}, err
		}
		if result == record.OwnerReportReplayed {
			return intake.Result{}, nil
		}
		return refuse("OWNER_REPORT_CHANGED", "this attempt already reported a different result; nothing was recorded")
	}
	if run.EndedAt != nil || issue.Left() {
		return refuse("OWNER_RUN_STALE", "the sub-owner attempt is no longer open; nothing was recorded")
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	task, present := stored.TaskOf(id.Task().String())
	if !present || task.ID != id.Task() || task.Owner == "" || claim.Role(task.Owner) != run.Role ||
		task.State != record.TaskRunning || task.Place.Kind != record.PlaceOwner {
		return refuse("OWNER_RUN_STALE", "the sub-owner task is no longer running; nothing was recorded")
	}
	join, found, err := e.store.OwnerJoinOfRun(ctx, tx, id)
	if err != nil {
		return intake.Result{}, err
	}
	if !found || !join.Done {
		return refuse("OWNER_JOIN_PENDING", "the parts have not joined yet; nothing was recorded")
	}
	if len(join.Conflicts) != 0 {
		return refuse("OWNER_JOIN_CONFLICT", "the parts did not join; nothing was recorded")
	}
	if join.Attempt != fact.JoinAttempt || join.Head == "" || join.Head != fact.Commit {
		return refuse("OWNER_JOIN_STALE", "the report does not name the current joined head and attempt; nothing was recorded")
	}
	result, err := e.store.FinishOwnerRun(ctx, tx, id, fact.Caller, report, e.OwnerJoinConfig())
	if err != nil {
		return intake.Result{}, err
	}
	if result != record.OwnerReportApplied {
		if result == record.OwnerReportReplayed {
			return intake.Result{}, nil
		}
		return refuse("OWNER_JOIN_STALE", "the owner run or its joined inputs changed; nothing was recorded")
	}
	base, err := stored.BaseOf(*issue, task.Task)
	if err != nil {
		return intake.Result{}, err
	}
	preparation := record.OwnerMergePrepare{Join: join, Branch: join.Branch, Base: base}
	merging := stored.Merges(task.Task)
	if !merging {
		bound, err := e.store.BindOwnerMergeBranch(ctx, tx, preparation, join.Head, e.OwnerJoinConfig())
		if err != nil {
			return intake.Result{}, err
		}
		if !bound {
			return intake.Result{}, fmt.Errorf("bind the joined branch of task %s of %s: the owner work changed", task.Task, issue.Key)
		}
	}
	if err := e.recordOwnerHead(ctx, tx, *issue, task, join); err != nil {
		return intake.Result{}, err
	}
	if stored.TaskAttestations {
		if err := e.store.MoveTask(ctx, tx, task.ID, task.Place, record.TaskPassed); err != nil {
			return intake.Result{}, err
		}
	} else if merging {
		if err := e.enqueue(ctx, tx, issue.Key, preparation); err != nil {
			return intake.Result{}, err
		}
		return intake.Result{}, nil
	} else if err := e.store.MoveTask(ctx, tx, task.ID, task.Place, record.TaskDone); err != nil {
		return intake.Result{}, err
	}
	written, err := e.writeIssue(ctx, tx, *issue)
	if err != nil {
		return intake.Result{}, err
	}
	stored, err = e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if err := e.startReady(ctx, tx, written, stored, "", "the sub-owner reported its joined work"); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, nil
}

func (e *Engine) reconcileOwnerJoins(ctx context.Context, tx pgx.Tx, keys []string) error {
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if seen[key] {
			continue
		}
		seen[key] = true
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil {
			if err := e.queueOwnerJoins(ctx, tx, *issue); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *Engine) recordOwnerHead(ctx context.Context, tx pgx.Tx, issue record.Issue, task record.PlanTask, join record.OwnerJoin) error {
	if err := e.store.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task.Task, join.Head); err != nil {
		return err
	}
	inputs := maps.Clone(join.PartHeads)
	if inputs == nil {
		inputs = map[string]string{}
	}
	inputs["head:"+task.Task] = join.Head
	return e.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, task.Task, join.Head, inputs)
}

func (e *Engine) ownerPreparationScope(ctx context.Context, tx pgx.Tx, preparation record.OwnerMergePrepare) (TaskScope, record.OwnerRun, bool, error) {
	current, err := e.store.OwnerMergeCurrent(ctx, tx, preparation, e.OwnerJoinConfig())
	if err != nil || !current {
		return TaskScope{}, record.OwnerRun{}, false, err
	}
	issue, err := e.store.Issue(ctx, tx, preparation.Join.Issue)
	if err != nil || issue == nil || issue.Generation != preparation.Join.Generation {
		return TaskScope{}, record.OwnerRun{}, false, err
	}
	s, err := e.scopeOf(ctx, tx, *issue, preparation.Join.Task)
	if err != nil {
		return TaskScope{}, record.OwnerRun{}, false, err
	}
	task, found := s.plan.TaskOf(preparation.Join.Task)
	if !found || task.Owner == "" || task.State != record.TaskRunning || task.Place.Kind != record.PlaceOwner {
		return TaskScope{}, record.OwnerRun{}, false, nil
	}
	run, found, err := e.store.LatestOwnerRunOfTask(ctx, tx, task.ID)
	if err != nil || !found || !run.Reported || run.ID.String() != preparation.Join.OwnerRunID {
		return TaskScope{}, record.OwnerRun{}, false, err
	}
	return s, run, true, nil
}

// ownerMergePrepared attributes the isolated branch before it queues the PR-opening effect.
func (e *Engine) ownerMergePrepared(ctx context.Context, tx pgx.Tx, fact intake.OwnerMergePrepared) (intake.Result, error) {
	s, run, current, err := e.ownerPreparationScope(ctx, tx, fact.Prepare)
	if err != nil || !current {
		return intake.Result{}, err
	}
	if fact.Conflict {
		if err := e.enqueue(ctx, tx, s.issue.Key, record.RoleMessage{
			Role: string(run.Claim), Body: "The joined work could not be prepared for its merge. Inspect the conflict and give a repair part.",
		}); err != nil {
			return intake.Result{}, err
		}
		_, err := e.startSubOwner(ctx, tx, s)
		return intake.Result{}, err
	}
	if fact.Head == "" || fact.Head != fact.Prepare.Join.Head {
		return intake.Result{}, fmt.Errorf("prepare the owner merge of %s: the verified head changed", s.issue.Key)
	}
	bound, err := e.store.BindOwnerMergeBranch(ctx, tx, fact.Prepare, fact.Head, e.OwnerJoinConfig())
	if err != nil || !bound {
		return intake.Result{}, err
	}
	if !fact.NoChange {
		err := e.enqueue(ctx, tx, s.issue.Key, record.OwnerPullRequestOpen{Prepare: fact.Prepare, Head: fact.Head})
		return intake.Result{}, err
	}
	task, _ := s.plan.TaskOf(s.walk.Task)
	if err := e.recordOwnerHead(ctx, tx, s.issue, task, fact.Prepare.Join); err != nil {
		return intake.Result{}, err
	}
	if takenMerge(s).Last {
		return intake.Result{}, e.enterUnmerged(ctx, tx, s, TriggerStepPassed, task.Place, record.PhaseRow{})
	}
	if err := e.store.MoveTask(ctx, tx, task.ID, task.Place, record.TaskDone); err != nil {
		return intake.Result{}, err
	}
	written, err := e.writeIssue(ctx, tx, s.issue)
	if err != nil {
		return intake.Result{}, err
	}
	stored, err := e.store.Plan(ctx, tx, written.Key, written.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.startReady(ctx, tx, written, stored, "", "the sub-owner's joined work is already on the base")
}

// ownerPullRequestReady starts the existing merger only after its attributed PR is recorded.
func (e *Engine) ownerPullRequestReady(ctx context.Context, tx pgx.Tx, fact intake.OwnerPullRequestReady) (intake.Result, error) {
	open := record.OwnerPullRequestOpen{Prepare: fact.Prepare, Head: fact.Head}
	current, err := e.store.OwnerPullRequestCurrent(ctx, tx, open, e.OwnerJoinConfig())
	if err != nil || !current {
		return intake.Result{}, err
	}
	if fact.NoChange {
		return e.ownerMergePrepared(ctx, tx, intake.OwnerMergePrepared{Prepare: fact.Prepare, Head: fact.Head, NoChange: true})
	}
	s, run, current, err := e.ownerPreparationScope(ctx, tx, fact.Prepare)
	if err != nil || !current {
		return intake.Result{}, err
	}
	pr, err := e.store.PullRequestOfTask(ctx, tx, s.taskID)
	if err != nil {
		return intake.Result{}, err
	}
	if pr == nil || pr.Number != fact.Number || pr.Branch != fact.Prepare.Branch || pr.HeadSHA != fact.Head {
		return intake.Result{}, fmt.Errorf("start the merger of task %s of %s: its attributed pull request is not recorded at the prepared head", s.walk.Task, s.issue.Key)
	}
	handoff := record.PhaseRow{Issue: s.issue.Key, Role: claim.RoleSubOwner, Claim: run.Claim,
		HandoffCommit: run.Report.Head, Verdict: run.Report.Verdict, Summary: run.Report.Summary}
	from, written, err := e.arrive(ctx, tx, &s, TriggerStepPassed, phase.Merging,
		record.TaskPlace{Kind: record.PlaceMerge}, nil, handoff, pr, "the sub-owner reported its joined work")
	if err != nil {
		return intake.Result{}, err
	}
	notice := noticeFor(TriggerStepPassed, written, from, phase.Merging, handoff, "the sub-owner reported its joined work", "")
	err = e.startMove(ctx, tx, s, pr, moveStart{
		into: phase.Merging, role: claim.RoleMerger, pull: decidedPull(pr), notices: []record.Notice{notice},
		start: record.WaitedStart{StartReport: startReport(written, handoff, priorReportsOf(s.walk)), StepWaitFrom: from},
	})
	return intake.Result{}, err
}

// finishAttestedOwner does not treat a passed owner as merged: the merge remains its own work.
func (e *Engine) finishAttestedOwner(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task record.PlanTask, evidence []record.Attestation) (bool, error) {
	if task.State != record.TaskPassed || !inputsDone(stored, task) ||
		!taskAttested(stored, task.Task, evidence) || !attesterCovered(stored, task.Task, evidence) ||
		!containsAttestationHeads(stored, task, evidence) {
		return false, nil
	}
	run, found, err := e.store.LatestOwnerRunOfTask(ctx, tx, task.ID)
	if err != nil || !found || !run.Reported {
		return false, err
	}
	join, found, err := e.store.OwnerJoinOfRun(ctx, tx, run.ID)
	if err != nil || !found || !join.Done || len(join.Conflicts) != 0 ||
		join.Head != run.Report.Head || join.Attempt != run.Report.JoinAttempt {
		return false, err
	}
	base, err := stored.BaseOf(issue, task.Task)
	if err != nil {
		return false, err
	}
	preparation := record.OwnerMergePrepare{Join: join, Branch: join.Branch, Base: base}
	current, err := e.store.OwnerMergeCurrent(ctx, tx, preparation, e.OwnerJoinConfig())
	if err != nil {
		return false, err
	}
	s, ok := scopeOn(issue, stored, task.Task)
	if !ok {
		return false, fmt.Errorf("settle owner task %s of %s: no task scope", task.Task, issue.Key)
	}
	if !current {
		_, err := e.startSubOwner(ctx, tx, s)
		return err == nil, err
	}
	if stored.Merges(task.Task) {
		if err := e.store.MoveTask(ctx, tx, task.ID, task.Place, record.TaskRunning); err != nil {
			return false, err
		}
		if _, err := e.writeIssue(ctx, tx, issue); err != nil {
			return false, err
		}
		if err := e.enqueue(ctx, tx, issue.Key, preparation); err != nil {
			return false, err
		}
		return true, nil
	}
	if err := e.moveTask(ctx, tx, &s, phase.Done, task.Place, record.TaskDone); err != nil {
		return false, err
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return false, err
	}
	return true, nil
}
