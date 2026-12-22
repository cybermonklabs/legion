package workflow

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// qualifiedNeeds judges fact's version against the selected plans of its issue's composition, the
// issues of its tree, read in tx (R29, R14). Each qualified need must name an issue of this daemon's
// project that the record holds in the same tree, whose plan at its generation holds the task the
// need names, in the document of that plan; given.tasks then keep each need by that task's issue and
// block. The waits of every selected plan of the tree, this version in place of its issue's own, are
// judged together (plan.CompositionWaitRefusals). A version that removes or replaces a task that a
// not-done task of another plan needs is refused, naming that task.
func (e *Engine) qualifiedNeeds(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given *givenVersion, waitSteps map[string][]plan.WaitStep) (*intake.Refusal, error) {
	if refused, err := e.neededTasksRemoved(ctx, tx, fact, *given); err != nil || len(refused) != 0 {
		return refusedPlan(refused), err
	}
	tree := fact.Adopting
	if given.issue != nil && !given.released {
		tree = given.issue.Tree
	}
	plans := map[string]*record.StoredPlan{}
	issues := map[string]*record.Issue{}
	var problems []plan.QualifiedProblem
	resolved := false
	for i, task := range fact.Plan.Tasks {
		for _, need := range task.Qualified {
			problem := plan.QualifiedProblem{Task: task.ID, Need: need, SubjectRoot: tree}
			ref, fault, err := e.resolveQualified(ctx, tx, fact.Issue, tree, need, issues, plans, &problem)
			if err != nil {
				return nil, err
			}
			if fault {
				problems = append(problems, problem)
				continue
			}
			given.tasks[i].Qualified = append(given.tasks[i].Qualified, ref)
			resolved = true
		}
	}
	if len(problems) != 0 {
		return refusedPlan(plan.QualifiedRefusals(problems)), nil
	}
	if !resolved {
		named, err := e.namedByComposition(ctx, tx, fact.Issue)
		if err != nil || !named {
			return nil, err
		}
	}
	composed, err := e.composition(ctx, tx, fact, tree, waitSteps)
	if err != nil {
		return nil, err
	}
	return refusedPlan(plan.CompositionWaitRefusals(fact.Issue, composed)), nil
}

func refusedPlan(refused []plan.Refusal) *intake.Refusal {
	if len(refused) == 0 {
		return nil
	}
	return intake.PlanRefused(refused)
}

// resolveQualified is need's task in its issue's selected plan, read in tx and kept in issues and
// plans for the version's other needs; fault says it resolves to none, with problem filled.
func (e *Engine) resolveQualified(ctx context.Context, tx pgx.Tx, subject, tree string, need plan.QualifiedNeed,
	issues map[string]*record.Issue, plans map[string]*record.StoredPlan, problem *plan.QualifiedProblem) (record.TaskRef, bool, error) {
	fail := func(fault plan.QualifiedFault) (record.TaskRef, bool, error) {
		problem.Fault = fault
		return record.TaskRef{}, true, nil
	}
	switch {
	case need.Task == "":
		return fail(plan.QualifiedNoBlock)
	case !strings.EqualFold(claim.ProjectOfKey(need.Issue), claim.ProjectOfKey(subject)):
		return fail(plan.QualifiedOtherProject)
	}
	other, read := issues[need.Issue]
	if !read {
		var err error
		if other, err = e.store.Issue(ctx, tx, need.Issue); err != nil {
			return record.TaskRef{}, false, err
		}
		issues[need.Issue] = other
		if other != nil {
			if plans[need.Issue], err = e.store.Plan(ctx, tx, other.Key, other.Generation); err != nil {
				return record.TaskRef{}, false, err
			}
		}
	}
	if other == nil {
		return fail(plan.QualifiedNoIssueRecord)
	}
	problem.TargetRoot = other.Tree
	if tree == "" || other.Tree != tree {
		return fail(plan.QualifiedOutsideComposition)
	}
	stored := plans[need.Issue]
	if stored == nil {
		return fail(plan.QualifiedNoSelectedPlan)
	}
	row, ok := stored.TaskOf(need.Task)
	if !ok {
		problem.PlanVersion = stored.Version.Version
		return fail(plan.QualifiedMissingTask)
	}
	if document, known := documentOfBlock(row.BlockID); known && document != refKeyOf(need.Document) {
		problem.PlanDocument = "dispatch://" + strings.Replace(document, "/", "/artifact/", 1)
		return fail(plan.QualifiedWrongDocument)
	}
	return record.TaskRef{Issue: other.Key, Block: row.BlockID, Task: row.Task}, false, nil
}

// documentOfBlock is the ref key of the document a task's block identity names (Dispatch's
// `<ref key>#<block>@<version>`), and false for an identity that names none: a plan recorded
// before Dispatch gave block identities, and the default plan, whose task stands in no document.
func documentOfBlock(blockID string) (string, bool) {
	at := strings.LastIndex(blockID, "#")
	if at <= 0 || strings.HasPrefix(blockID, "default:") {
		return "", false
	}
	return blockID[:at], true
}

// refKeyOf is the ref key of the document a `dispatch://` reference names, as Dispatch keys a
// document's blocks: `<issue>/<slug>` for `dispatch://<issue>/artifact/<slug>`.
func refKeyOf(document string) string {
	return strings.Replace(strings.TrimPrefix(document, "dispatch://"), "/artifact/", "/", 1)
}

// namedByComposition says whether a task of another issue's current plan needs a task of issue, so
// the version's waits are judged with that plan's even where the version names no other issue.
func (e *Engine) namedByComposition(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	needers, err := e.store.QualifiedNeeders(ctx, tx, issue)
	return len(needers) != 0, err
}

// composition is the selected plan of each issue of tree, read in tx, with fact's version and its
// resolved needs in place of its issue's own (given.tasks hold them by now), as the wait check
// takes them.
func (e *Engine) composition(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, tree string, waitSteps map[string][]plan.WaitStep) ([]plan.ComposedPlan, error) {
	subject := plan.ComposedPlan{Issue: fact.Issue, Tasks: fact.Plan.Tasks,
		Steps: func(task plan.Task) []plan.WaitStep { return waitSteps[task.ID] }}
	if tree == "" {
		return []plan.ComposedPlan{subject}, nil
	}
	members, err := e.store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(members))
	for _, member := range members {
		if member.Key != fact.Issue {
			keys = append(keys, member.Key)
		}
	}
	stored, err := e.store.PlansOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	composed := []plan.ComposedPlan{subject}
	for _, key := range keys {
		if p := stored[key]; p != nil {
			composed = append(composed, composedOf(key, p))
		}
	}
	return composed, nil
}

// composedOf is the selected plan p of issue as the wait check takes it: each task's needs, its
// qualified needs by issue and task, its merge as its block says it, and its stored steps.
func composedOf(issue string, p *record.StoredPlan) plan.ComposedPlan {
	tasks := make([]plan.Task, len(p.Tasks))
	for i, row := range p.Tasks {
		task := plan.Task{ID: row.Task, Needs: row.Needs, Merges: row.Merges}
		for _, ref := range row.Qualified {
			task.Qualified = append(task.Qualified, plan.QualifiedNeed{Issue: ref.Issue, Task: ref.Task})
		}
		tasks[i] = task
	}
	return plan.ComposedPlan{Issue: issue, Tasks: tasks, Steps: func(task plan.Task) []plan.WaitStep {
		steps := p.Steps[task.ID]
		waits := make([]plan.WaitStep, len(steps))
		for i, step := range steps {
			waits[i] = plan.WaitStep{Step: plan.Step{Role: step.Role, Key: step.AgentKey, Together: step.Together}, Type: step.Type}
		}
		return waits
	}}
}

// neededTasksRemoved is the refusal of each task given's version removes or replaces
// (plan.TaskChanges.Removes) that a not-done task of another issue's current plan needs by its
// block (record.Store.QualifiedNeeders).
func (e *Engine) neededTasksRemoved(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, given givenVersion) ([]plan.Refusal, error) {
	if given.stored == nil {
		return nil, nil
	}
	needers, err := e.store.QualifiedNeeders(ctx, tx, fact.Issue)
	if err != nil || len(needers) == 0 {
		return nil, err
	}
	var removals []plan.NeededTaskRemoval
	for _, needer := range needers {
		held, ok := given.stored.TaskOf(needer.Need.Task)
		if !ok || needer.Issue == fact.Issue || held.BlockID != needer.Need.Block || !given.taskDiff.Removes(held.Task) {
			continue
		}
		removals = append(removals, plan.NeededTaskRemoval{Issue: fact.Issue, Task: held.Task, NeederIssue: needer.Issue, NeederTask: needer.Task})
	}
	return plan.NeededTaskRemovedRefusals(removals), nil
}
