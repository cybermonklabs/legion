package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	core "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func (e *Engine) ClaimTasks(ctx context.Context, tx pgx.Tx, f intake.TakeIn, earlier *record.TaskClaim) (record.TaskClaim, *intake.Refusal, error) {
	r := core.ClaimRequest{Issue: f.Issue.Key, Tree: f.Tree, Done: f.Issue.Status == record.DoneStatus}
	refuse := func(code, reason string) (record.TaskClaim, *intake.Refusal, error) {
		return record.TaskClaim{}, intake.TakeInRefused(r.Issue, r.Tree, code, reason), nil
	}
	if earlier != nil {
		if !earlier.Matches(r.Issue, r.Tree, f.Session, f.Architect, f.Tasks) {
			return refuse("OPERATION_REUSED", "the operation belongs to a different subset claim")
		}
		return *earlier, nil, nil
	}
	architects, err := e.store.RoleClaims(ctx, tx, []claim.Token{f.Architect})
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	architect := architects[f.Architect]
	if architect == nil || architect.Session != f.Session || architect.Tree != f.Tree || architect.State == supervise.StateRetired {
		return record.TaskClaim{}, &intake.Refusal{Status: 403, Code: "ARCHITECT_REQUIRED", Message: "the session no longer holds the architect claim"}, nil
	}
	root, err := e.store.Issue(ctx, tx, f.Tree)
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	if root == nil {
		return refuse("TAKE_IN_HELD", "the claiming tree is not recorded")
	}
	live, err := record.TreeLive(ctx, e.store, tx, *root, e.cfg.Steps)
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	if !live || root.Lingers() {
		return refuse("TAKE_IN_HELD", "the claiming tree is not live")
	}
	source, err := e.store.Issue(ctx, tx, r.Issue)
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	if source == nil {
		if d := core.Claim(r); d.Outcome == core.ClaimClosed {
			return refuse("ISSUE_DONE", d.Holder)
		}
		return refuse("TAKE_IN_TASK_NOT_FOUND", fmt.Sprintf("the source issue %s has no selected task %q", r.Issue, f.Tasks[0]))
	}
	r.Done = r.Done || source.Status == record.DoneStatus
	r.Within, err = record.ReadManagingTree(ctx, e.store, tx, *source)
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	r.Pending, err = treelifecycle.TakingIn(ctx, tx, []string{r.Issue})
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	ancestors, err := e.store.AncestorsOf(ctx, tx, root.Project, []string{root.Key, source.Key})
	if err != nil {
		return record.TaskClaim{}, nil, err
	}
	byKey := make(map[string]record.Issue, len(ancestors))
	for _, issue := range ancestors {
		byKey[issue.Key] = issue
	}
	r.TreeChain, r.IssueChain = claimChain(*root, byKey), claimChain(*source, byKey)

	c := record.TaskClaim{Operation: f.Operation, Issue: r.Issue, Tree: r.Tree, Session: f.Session,
		Architect: f.Architect, Tasks: f.Tasks, Generation: source.Generation}
	var stored *record.StoredPlan
	var starts []record.TaskClaimStart
	if core.Claim(r).Outcome == core.ClaimTake {
		stored, err = e.store.Plan(ctx, tx, source.Key, source.Generation)
		if err != nil {
			return record.TaskClaim{}, nil, err
		}
		if stored != nil {
			starts, err = e.store.TaskClaimStarts(ctx, tx, source.Key, source.Generation, f.Tasks)
			if err != nil {
				return record.TaskClaim{}, nil, err
			}
		}
		r.Tasks, c.BlockIDs, err = e.claimInputs(ctx, tx, c, stored, starts)
		if err != nil {
			return record.TaskClaim{}, nil, err
		}
	}
	d := core.Claim(r)
	switch d.Outcome {
	case core.ClaimTaken:
		c.State, c.BlockIDs = record.TakeInTaken, []string{}
		return c, nil, e.store.PutTaskClaim(ctx, tx, c)
	case core.ClaimClosed:
		return refuse("ISSUE_DONE", d.Holder)
	case core.ClaimPending:
		return refuse("TAKE_IN_PENDING", d.Holder+" is pending")
	case core.ClaimOutside:
		return refuse("TASK_CLAIM_OUTSIDE", d.Holder)
	case core.ClaimMissing:
		return refuse("TAKE_IN_TASK_NOT_FOUND", d.Holder)
	case core.ClaimHeld:
		return refuse("TAKE_IN_HELD", d.Holder+" holds the work")
	case core.ClaimNotReady:
		return refuse("TASK_CLAIM_NOT_READY", d.Holder)
	case core.ClaimTake:
	default:
		return record.TaskClaim{}, nil, fmt.Errorf("unexpected subset claim decision %q", d.Outcome)
	}

	if e.cfg.Deployment.PodSlots || len(e.cfg.Deployment.PodVolumes) != 0 || e.cfg.Deployment.GHDirBesideFiles {
		steps, _, claims, err := e.nameClaimAgents(ctx, tx, *source, stored, c)
		if err != nil {
			return record.TaskClaim{}, nil, err
		}
		roles := record.PlanRoles(stored.Roles)
		slots := record.AssignedPlanSlots(ctx, steps, claims, e.cfg.Deployment, roles)
		if refused := plan.AssignedSlotRefusals(plan.Plan{Roles: roles}, e.cfg.Deployment, slots); len(refused) > 0 {
			return refuse("TAKE_IN_HELD", intake.PlanRefused(refused).Message)
		}
	}
	c.State = record.TakeInPending
	if err := e.store.PutTaskClaim(ctx, tx, c); err != nil {
		return record.TaskClaim{}, nil, err
	}
	for _, t := range r.Tasks {
		row, _ := stored.TaskOf(t.ID)
		if row.State != record.TaskRunning {
			continue
		}
		s, ok := scopeOn(*source, stored, t.ID)
		if !ok {
			return record.TaskClaim{}, nil, fmt.Errorf("claim task %s of %s: its plan holds no such task", t.ID, source.Key)
		}
		dropHandOffs(ctx, source.Key, t.ID)
		if step, standing := standingStep(s); standing {
			if err := e.nameEnd(ctx, s.issue, step, stepStopped); err != nil {
				return record.TaskClaim{}, nil, err
			}
		}
		if row.StepWait != record.StepWaitNone {
			if err := e.store.SetStepWait(ctx, tx, source.Key, source.Generation, t.ID, record.StepWaitNone, nil); err != nil {
				return record.TaskClaim{}, nil, err
			}
		}
		// The move removes the old start from the waiter load. The issue write sends it through the
		// fact's AgentAvailable settle, which withdraws the now obsolete obligation.
		written, err := e.waitAtNoAct(ctx, tx, &s, "")
		if err != nil {
			return record.TaskClaim{}, nil, err
		}
		*source = written
	}
	if len(starts) != 0 {
		ids := make([]int64, 0, len(starts))
		for _, start := range starts {
			if !start.Acting {
				ids = append(ids, start.ID)
			}
		}
		if err := e.store.DeleteTaskClaimStarts(ctx, tx, ids); err != nil {
			return record.TaskClaim{}, nil, err
		}
	}
	return c, nil, nil
}

func claimChain(issue record.Issue, byKey map[string]record.Issue) []string {
	chain := []string{issue.Key}
	for next := intake.ParentKey(issue.Parent); claim.KeyOfProject(issue.Project, next); {
		if slices.Contains(chain, next) {
			return nil
		}
		chain = append(chain, next)
		parent, ok := byKey[next]
		if !ok {
			i := slices.Index(issue.Ancestry, next)
			if i >= 0 {
				for _, key := range issue.Ancestry[i+1:] {
					if !claim.KeyOfProject(issue.Project, key) {
						break
					}
					if slices.Contains(chain, key) {
						return nil
					}
					chain = append(chain, key)
				}
			}
			break
		}
		issue, next = parent, intake.ParentKey(parent.Parent)
	}
	return chain
}

func (e *Engine) claimInputs(ctx context.Context, tx pgx.Tx, c record.TaskClaim, stored *record.StoredPlan, starts []record.TaskClaimStart) ([]core.ClaimTask, []string, error) {
	tasks, blocks := make([]core.ClaimTask, len(c.Tasks)), make([]string, len(c.Tasks))
	for i, id := range c.Tasks {
		tasks[i].ID = id
	}
	if stored == nil {
		return tasks, blocks, nil
	}
	runs, err := e.store.TaskClaimRuns(ctx, tx, c.Issue, c.Generation, c.Tasks)
	if err != nil {
		return nil, nil, err
	}
	live, err := e.store.LiveTaskClaims(ctx, tx, c.Issue, c.Generation)
	if err != nil {
		return nil, nil, err
	}
	for i, id := range c.Tasks {
		row, found := stored.TaskOf(id)
		if !found || row.BlockID == "" || len(stored.Steps[id]) == 0 {
			continue
		}
		t := &tasks[i]
		t.Found, t.State, blocks[i] = true, string(row.State), row.BlockID
		t.AwaitsAgent = row.Place.Kind == record.PlaceStep && row.Place.Position == 1 && row.StepWait == record.StepWaitAgent
		tentative := false
		for _, run := range runs {
			if run.Ref.Task().String() != id {
				continue
			}
			if queuedClaimRun(row, run, starts) {
				tentative = true
			} else {
				t.Ran = true
				break
			}
		}
		if tentative && !t.Ran {
			t.State = string(record.TaskWaiting)
		}
		for _, start := range starts {
			if start.Task == id && start.Acting {
				t.Acting = fmt.Sprintf("the start of task %s of %s (outbox row %d), which acts now", id, c.Issue, start.ID)
				break
			}
		}
		for _, reservation := range live {
			if slices.Contains(reservation.BlockIDs, row.BlockID) {
				t.Claim = fmt.Sprintf("the %s claim of task %s of %s into the tree of %s (operation %s)",
					reservation.State, id, c.Issue, reservation.Tree, reservation.Operation)
				break
			}
		}
		for j, need := range row.Needs {
			if !needsDone(stored, record.PlanTask{Needs: row.Needs[j : j+1]}) {
				t.Unmet = append(t.Unmet, c.Issue+"/"+need)
			}
		}
	}
	return tasks, blocks, nil
}

func queuedClaimRun(row record.PlanTask, run record.Run, starts []record.TaskClaimStart) bool {
	return row.State == record.TaskRunning && row.Place == (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) &&
		run.Ref.Kind() == record.PlaceStep && run.Ref.Generation() == row.Generation && run.Mark == record.RunOpen &&
		run.Entry.Entry > 0 && slices.ContainsFunc(starts, func(start record.TaskClaimStart) bool {
		return start.Task == row.Task && start.Role == run.Role && start.Claim == run.Claim && start.Entry == run.Entry.Entry && !start.Acting
	})
}

func (e *Engine) SettleTaskClaim(ctx context.Context, tx pgx.Tx, c record.TaskClaim, taken bool, refusal *intake.Refusal) error {
	if taken {
		c.State = record.TakeInTaken
	} else {
		if refusal == nil || refusal.Code == "" {
			return fmt.Errorf("refused task claim %s has no Dispatch refusal", c.Operation)
		}
		c.State, c.RefusalCode, c.RefusalMessage = record.TakeInRefused, refusal.Code, refusal.Message
	}
	if err := e.store.SettleTaskClaim(ctx, tx, c); err != nil {
		return err
	}
	source, err := e.store.Issue(ctx, tx, c.Issue)
	if err != nil {
		return err
	}
	current := source != nil && source.Generation == c.Generation
	var stored *record.StoredPlan
	if current {
		stored, err = e.store.Plan(ctx, tx, c.Issue, c.Generation)
		if err != nil {
			return err
		}
	}
	notice := record.Notice{Role: claim.RoleArchitect, Claim: c.Architect}
	if taken {
		if stored != nil {
			_, changed, _, err := e.nameClaimAgents(ctx, tx, *source, stored, c)
			if err != nil {
				return err
			}
			if len(changed) != 0 {
				if err := e.store.PutClaimAgents(ctx, tx, c, changed); err != nil {
					return err
				}
				stored, err = e.store.Plan(ctx, tx, c.Issue, c.Generation)
				if err != nil {
					return err
				}
			}
		}
		notice.Kind = "child-status"
		notice.Reason = fmt.Sprintf("The tree of %s claimed tasks %s of %s (operation %s). The source plan and its management stay in place.",
			c.Tree, strings.Join(c.Tasks, ", "), c.Issue, c.Operation)
		if source != nil && source.Tree != "" {
			project, err := claim.ProjectToken(source.Project)
			if err != nil {
				return err
			}
			owner, err := record.ReadOwnerWalk(ctx, e.store, tx, project, *source)
			if err != nil {
				return err
			}
			manager := notice
			if manager.Claim, err = owner.Architect(*source, false); err != nil {
				return err
			}
			if err := e.notice(ctx, tx, c.Issue, manager); err != nil {
				return err
			}
		}
	} else {
		notice.Kind = record.TakeInRefusedNotice
		notice.Reason = fmt.Sprintf("Claim of tasks %s of %s was refused: %s. %s", strings.Join(c.Tasks, ", "), c.Issue, c.RefusalCode, c.RefusalMessage)
	}
	if err := e.notice(ctx, tx, c.Tree, notice); err != nil {
		return err
	}
	if stored == nil || record.Stopped(*source) {
		return nil
	}
	// An admitted issue must still take its slot through the pass owed by the claim's state
	// write, even if the gate opened while the claim held every ready task.
	if source.Phase == phase.Admitted || source.Phase == phase.AwaitingPerson {
		return nil
	}
	gates, err := e.store.GatesOf(ctx, tx, source.Tree)
	if err != nil {
		return err
	}
	// After the initial opening, the normal first-step delivery fence handles a later gate closure.
	if gate := (record.TreeGate{Steps: e.cfg.Steps, Rows: gates}); !gate.Open() && !gate.EverOpened() {
		return nil
	}
	return e.startReady(ctx, tx, *source, stored, "", "the subset claim settled")
}

func (e *Engine) nameClaimAgents(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, c record.TaskClaim) ([]record.PlanStep, []record.PlanStep, record.NameClaims, error) {
	earlier, err := e.store.PlanStepsOf(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, nil, err
	}
	held, err := e.store.KeyNames(ctx, tx, issue.Key)
	if err != nil {
		return nil, nil, nil, err
	}
	claims, err := e.nameClaims(ctx, tx, issue)
	if err != nil {
		return nil, nil, nil, err
	}
	var steps, keepNames []record.PlanStep
	var renamed []int
	for _, task := range stored.Tasks {
		selected := slices.Contains(c.BlockIDs, task.BlockID)
		for _, step := range stored.Steps[task.Task] {
			if selected && !step.PlanAgent().Owner() {
				if step.AgentKey == "" {
					keepNames = append(keepNames, step)
				}
				step.AgentKey = record.ClaimAgentKey(c.Operation, task.BlockID, step)
				renamed = append(renamed, len(steps))
			}
			steps = append(steps, step)
		}
	}
	// Keep the old unkeyed steps in the naming input so none of the new keys inherits their names.
	named := record.NameAgents(earlier, held, claims, append(steps, keepNames...))
	changed := make([]record.PlanStep, len(renamed))
	for i, j := range renamed {
		steps[j], changed[i] = named[j], named[j]
	}
	return steps, changed, claims, nil
}

func applyClaimKeys(given givenVersion, claims []record.TaskClaim) {
	if len(claims) == 0 {
		return
	}
	operations := make(map[string]string)
	for _, c := range claims {
		if c.State == record.TakeInTaken {
			for _, block := range c.BlockIDs {
				operations[block] = c.Operation
			}
		}
	}
	if len(operations) == 0 {
		return
	}
	blocks := make(map[string]string, len(given.tasks))
	for _, task := range given.tasks {
		if operations[task.BlockID] != "" && given.writesAnew(task.Task) {
			blocks[task.Task] = task.BlockID
		}
	}
	for i, step := range given.steps {
		if block, ok := blocks[step.Task]; ok {
			given.steps[i].AgentKey = record.ClaimAgentKey(operations[block], block, step)
		}
	}
}

func claimedTaskMayStart(claims []record.TaskClaim, block string) bool {
	pending := slices.ContainsFunc(claims, func(c record.TaskClaim) bool {
		return c.State == record.TakeInPending && slices.Contains(c.BlockIDs, block)
	})
	return core.ClaimedMayStart(pending)
}
