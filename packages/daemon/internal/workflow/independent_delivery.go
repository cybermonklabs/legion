package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// IndependentPassesOwedAtDelivery reads the independent passes still required for a recorded merge.
func IndependentPassesOwedAtDelivery(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, renames ghrepo.Renames) ([]record.IndependentPassRequirement, error) {
	if !issue.Merge.Merged() {
		return nil, nil
	}
	plan, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || plan == nil || !plan.TaskAttestations {
		return nil, err
	}
	return independentPassesOwedForPlan(ctx, tx, records, issue, plan, renames)
}

func independentPassesOwedForPlan(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, plan *record.StoredPlan, renames ghrepo.Renames) ([]record.IndependentPassRequirement, error) {
	evidence, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	merging, _ := plan.MergingTask()
	pulls := make(map[string]*record.PullRequest, len(plan.Tasks))
	leftBehind := func(issue *record.Issue, pr *record.PullRequest) bool {
		return record.LeftBehind(issue, pr, renames.Same)
	}
	for _, task := range plan.Tasks {
		if task.Task != merging && (task.State == record.TaskLeft || task.CarriedUnmerged() || !plan.Implements(task.Task)) {
			continue
		}
		pr, err := record.AttestationPullRequest(ctx, tx, records, issue, task, leftBehind)
		if err != nil {
			return nil, err
		}
		if task.Task == merging && (pr == nil || pr.Task != merging) {
			pr, err = records.PullRequestRowOfTask(ctx, tx, task.ID)
			if err != nil {
				return nil, err
			}
		}
		pulls[task.Task] = pr
	}

	delivery := pulls[merging]
	var included []string
	if record.IssueMerged(delivery) {
		protected := make(map[string]bool, len(pulls))
		for _, task := range plan.Tasks {
			pr := pulls[task.Task]
			// Delivery can make a passed input ready for another task before its own checks finish.
			protected[task.Task] = task.State == record.TaskDone && task.Place.Kind == record.PlaceStep && !task.VerifyingOver &&
				record.IssueMergedOnto(pr, issue.DefaultBranch) && pr.Task == task.Task &&
				pr.HeadSHA != "" && pr.HeadSHA == task.PassedHead &&
				!(pr.Number == delivery.Number && renames.Same(pr.Repo, delivery.Repo)) &&
				!pr.MergedAt.IsZero() && pr.MergedAt.Before(delivery.MergedAt)
		}
		included = plan.MergeImplementations(merging, protected)
	}

	var owed []record.IndependentPassRequirement
	for _, task := range plan.Tasks {
		pr, considered := pulls[task.Task]
		if !considered || task.State == record.TaskLeft || task.CarriedUnmerged() || !plan.Implements(task.Task) ||
			record.IssueMerged(delivery) && !slices.Contains(included, task.Task) {
			continue
		}
		if head, stands := plan.IndependentPassForDelivery(task, pr, evidence); !stands {
			owed = append(owed, record.IndependentPassRequirement{Task: task.Task, Head: head})
		}
	}
	return owed, nil
}
