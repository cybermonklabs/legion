package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// ReadFirstPlan is the plan the first step of issue's run walks, as the first step's settlement
// takes it (workflow's planFirstStep), by one rule: the generation's own rows where Legion wrote
// them, a hand-over's carried plan among them, or, for an issue whose group takes a plan, where the
// issue's own owner gave them (GivenByOwner); else, for an issue whose group takes no plan
// (takesNoPlan, the groups default and owner-alone) or that runs a next change, none, and the run
// takes the steps Legion writes for it; else the newest plan its owner gave, of any generation
// (OwnersNewestPlan).
// A plan an earlier owner gave does not stand, and a next change takes only a plan given for it.
// Admission predicts the phase of the step that plan starts by the same rule (ReadFirstPhases).
func ReadFirstPlan(ctx context.Context, store Store, tx pgx.Tx, issue Issue, takesNoPlan bool) (*StoredPlan, error) {
	stored, err := store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	if stored != nil {
		if stored.Version.Source != PlanSourceOwner {
			return stored, nil
		}
		if !takesNoPlan {
			owned, err := GivenByOwner(ctx, store, tx, stored.Version, issue)
			if err != nil || owned {
				return stored, err
			}
		}
	}
	if takesNoPlan || OnNextChange(issue) {
		return nil, nil
	}
	return OwnersNewestPlan(ctx, store, tx, issue)
}

// FirstSteps is how a reader that judges the line predicts where the first step of an issue's run
// starts (ReadFirstPhases), from the issue's persisted draw (Store.AssignmentsFor): the steps
// Legion writes for an issue of that draw's group (Defaults), and whether that group takes no plan
// (TakesNoPlan). Each reader takes it from where it runs (workflow.Engine.FirstSteps, over the
// project's default steps), since this package reads neither the configuration nor the
// experiments. The zero value predicts nothing: a reader that builds no line and grants no slot
// passes it, and its facts hold no FirstPhases.
type FirstSteps struct {
	Defaults    func([]Assignment) []plan.Step
	TakesNoPlan func([]Assignment) bool
}

// FirstPlanRow is what the one read of the plan rows of an issue at its own generation
// (Store.FirstPlanRows) gives of the first step its plan starts: the newest version of that
// generation's plan, and the role of the first step of its first task with no needs and a step, in
// task order, as Store.Plan orders tasks and steps ("" where no task is such).
type FirstPlanRow struct {
	Version   PlanVersion
	FirstRole string
}

// ReadFirstPhases is the phase the first step of each of issues will start in, for each admitted
// issue in the workflow whose tree's design gate is open (gates): the phase of the first step of the
// first task with no needs of its first plan (ReadFirstPlan's rule), else of the
// steps Legion writes for its group (first.Defaults), and the retro for steps with none. One read of
// the assignments supplies the same persisted group the first step's settlement reads, so the
// prediction and the start agree. The plan rows of every such issue at its own generation are read
// at once (Store.FirstPlanRows). One further statement reads first steps of plans in force for
// undecided issues (Store.FirstPlansInForce), and ownership reuses one read of each tree's members.
// The zero first reads nothing and predicts nothing.
func ReadFirstPhases(ctx context.Context, tx pgx.Tx, store Store, issues []Issue, gates map[string]TreeGate, first FirstSteps) (map[string]phase.Phase, error) {
	if first.Defaults == nil {
		return nil, nil
	}
	var starting []Issue
	var keys []string
	for _, issue := range issues {
		if issue.Phase == phase.Admitted && InWorkflow(issue) && gates[issue.Tree].Open() {
			starting = append(starting, issue)
			keys = append(keys, issue.Key)
		}
	}
	if len(starting) == 0 {
		return nil, nil
	}
	groups, err := store.AssignmentsFor(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	rows, err := store.FirstPlanRows(ctx, tx, starting)
	if err != nil {
		return nil, err
	}
	trees := make(map[string][]Issue)
	owned := func(version PlanVersion, issue Issue) (bool, error) {
		return givenByOwnerIn(version, issue, func() ([]Issue, error) {
			members, read := trees[issue.Tree]
			if !read {
				var err error
				members, err = store.TreeIssues(ctx, tx, issue.Tree)
				if err != nil {
					return nil, err
				}
				trees[issue.Tree] = members
			}
			return members, nil
		})
	}
	selected := make(map[string]string, len(starting))
	var pending []Issue
	var pendingKeys []string
	for _, issue := range starting {
		row, planned := rows[issue.Key]
		noPlan := first.TakesNoPlan(groups[issue.Key])
		if planned {
			take := row.Version.Source != PlanSourceOwner
			if !take && !noPlan {
				take, err = owned(row.Version, issue)
				if err != nil {
					return nil, err
				}
			}
			if take {
				selected[issue.Key] = row.FirstRole
				continue
			}
		}
		if !noPlan && !OnNextChange(issue) {
			pending = append(pending, issue)
			pendingKeys = append(pendingKeys, issue.Key)
		}
	}
	if len(pending) > 0 {
		given, err := store.FirstPlansInForce(ctx, tx, pendingKeys)
		if err != nil {
			return nil, err
		}
		for _, issue := range pending {
			for _, row := range slices.Backward(given[issue.Key]) {
				take, err := owned(row.Version, issue)
				if err != nil {
					return nil, err
				}
				if take {
					selected[issue.Key] = row.FirstRole
					break
				}
			}
		}
	}
	phases := make(map[string]phase.Phase, len(starting))
	for _, issue := range starting {
		if role := selected[issue.Key]; role != "" {
			phases[issue.Key] = plan.RunsAs(role)
			continue
		}
		at := phase.Retro
		if steps := first.Defaults(groups[issue.Key]); len(steps) > 0 {
			at = plan.RunsAs(steps[0].Role)
		}
		phases[issue.Key] = at
	}
	return phases, nil
}

// FirstRole is the role of the first step of the plan's first task with no needs and a step, in
// task order, "" where no task is such: the role the step its run starts is done as
// (ReadFirstPhases).
func (p StoredPlan) FirstRole() string {
	for _, task := range p.Tasks {
		if len(task.Needs) == 0 && len(p.Steps[task.Task]) > 0 {
			return p.Steps[task.Task][0].Role
		}
	}
	return ""
}
