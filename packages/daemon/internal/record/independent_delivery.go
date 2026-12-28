package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// IndependentPassesOwedAtDelivery reads the independent passes still required for a recorded merge.
func IndependentPassesOwedAtDelivery(ctx context.Context, tx pgx.Tx, records Store, issue Issue, renames ghrepo.Renames) ([]IndependentPassRequirement, error) {
	if !issue.Merge.Merged() {
		return nil, nil
	}
	plan, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || plan == nil || !plan.TaskAttestations {
		return nil, err
	}
	return IndependentPassesOwedForPlan(ctx, tx, records, issue, plan, renames)
}

// IndependentPassesOwedForPlan reads the requirements from the generation's already loaded plan.
func IndependentPassesOwedForPlan(ctx context.Context, tx pgx.Tx, records Store, issue Issue, plan *StoredPlan, renames ghrepo.Renames) ([]IndependentPassRequirement, error) {
	evidence, err := records.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	merging, _ := plan.MergingTask()
	pulls := make(map[string]*PullRequest, len(plan.Tasks))
	leftBehind := func(issue *Issue, pr *PullRequest) bool {
		return LeftBehind(issue, pr, renames.Same)
	}
	for _, task := range plan.Tasks {
		if task.Task != merging && (task.State == TaskLeft || task.CarriedUnmerged() || !plan.Implements(task.Task)) {
			continue
		}
		pr, err := AttestationPullRequest(ctx, tx, records, issue, task, leftBehind)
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
	mergingReadHeld := false
	if IssueMerged(delivery) {
		if owner, found := plan.TaskOf(merging); found && !plan.Implements(merging) {
			mergingReadHeld = !plan.ReadStandsOnPull(owner, delivery, evidence)
		}
		protected := make(map[string]bool, len(pulls))
		for _, task := range plan.Tasks {
			pr := pulls[task.Task]
			protected[task.Task] = task.State == TaskDone && task.Place.Kind == PlaceStep && !task.VerifyingOver &&
				earlierProtectedMergeOfTask(pr, delivery, task.Task, issue.DefaultBranch, renames) && pr.HeadSHA == task.PassedHead
		}
		included = plan.MergeImplementations(merging, protected)
	}

	var owed []IndependentPassRequirement
	for _, task := range plan.Tasks {
		pr, considered := pulls[task.Task]
		if !considered || task.State == TaskLeft || task.CarriedUnmerged() || !plan.Implements(task.Task) ||
			IssueMerged(delivery) && !slices.Contains(included, task.Task) {
			continue
		}
		head, stands, joinedReadHeld := plan.IndependentPassForDelivery(task, pr, evidence)
		if mergingReadHeld {
			separatelyDelivered := earlierProtectedMergeOfTask(pr, delivery, task.Task, issue.DefaultBranch, renames) &&
				pr.MergedAsOwn && pr.HeadSHA == delivery.HeadSHA
			joinedReadHeld = joinedReadHeld || !separatelyDelivered
		}
		if !stands && !joinedReadHeld {
			stands, err = AssignedReviewStands(ctx, records, tx, issue, plan, task.Task, head)
			if err != nil {
				return nil, err
			}
		}
		if !stands || joinedReadHeld {
			owed = append(owed, IndependentPassRequirement{Task: task.Task, Head: head})
		}
	}
	return owed, nil
}

func earlierProtectedMergeOfTask(pr, delivery *PullRequest, task, base string, renames ghrepo.Renames) bool {
	return IssueMergedOnto(pr, base) && pr.Task == task && pr.HeadSHA != "" &&
		!(pr.Number == delivery.Number && renames.Same(pr.Repo, delivery.Repo)) &&
		!pr.MergedAt.IsZero() && pr.MergedAt.Before(delivery.MergedAt)
}
