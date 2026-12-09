package record

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// ReadFirstPlan is the plan the first step of issue's run walks, as admission predicts it and the
// first step's settlement takes it (workflow's planFirstStep), by one rule: the generation's own
// rows where Legion wrote them, a hand-over's carried plan among them, or, for an issue whose group
// takes a plan, where the issue's own owner gave them (GivenByOwner); else, for an issue whose group
// takes no plan (takesNoPlan, the groups default and owner-alone) or that runs a next change, none,
// and the run takes the steps Legion writes for it; else the newest plan its owner gave, of any
// generation (OwnersNewestPlan).
// A plan an earlier owner gave does not stand, and a next change takes only a plan given for it.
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

// ReadFirstPhases is the phase the first step of each of issues will start in, for each admitted
// issue in the workflow whose tree's design gate is open: the phase of the first step of the first
// task with no needs of its first plan (ReadFirstPlan), else of the steps Legion writes for its
// group (defaults), and the retro for steps with none. One read of the assignments supplies the same
// persisted group the first step's settlement reads, so the prediction and the start agree.
func ReadFirstPhases(ctx context.Context, tx pgx.Tx, store Store, issues []Issue, gates map[string]TreeGate,
	defaults func([]Assignment) []plan.Step, takesNoPlan func([]Assignment) bool,
) (map[string]phase.Phase, error) {
	var keys []string
	for _, issue := range issues {
		if issue.Phase == phase.Admitted && InWorkflow(issue) && gates[issue.Tree].Open() {
			keys = append(keys, issue.Key)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	groups, err := store.AssignmentsFor(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	phases := make(map[string]phase.Phase, len(keys))
	for _, issue := range issues {
		if issue.Phase != phase.Admitted || !InWorkflow(issue) || !gates[issue.Tree].Open() {
			continue
		}
		stored, err := ReadFirstPlan(ctx, store, tx, issue, takesNoPlan(groups[issue.Key]))
		if err != nil {
			return nil, err
		}
		steps := defaults(groups[issue.Key])
		at := phase.Retro
		if len(steps) > 0 {
			at = plan.RunsAs(steps[0].Role)
		}
		if stored != nil {
			for _, task := range stored.Tasks {
				if len(task.Needs) == 0 && len(stored.Steps[task.Task]) > 0 {
					at = plan.RunsAs(stored.Steps[task.Task][0].Role)
					break
				}
			}
		}
		phases[issue.Key] = at
	}
	return phases, nil
}
