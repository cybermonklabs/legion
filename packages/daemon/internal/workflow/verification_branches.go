package workflow

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The receipt uses the task's unqualified branch so a later approval cannot repeat a notice by
// changing the qualifier's case or omitting it.
const nonMergingBranchToldSource = "verification-branch-entry-told"

// tellNonMergingBranches tells the issue's owner of each check of a person's approved Verification
// version that names the branch of a task of the plan in force that does not merge by itself, in
// one notice (record.VerificationBranchEntryNotice), and changes nothing else.
func (e *Engine) tellNonMergingBranches(ctx context.Context, tx pgx.Tx, fact intake.DispatchArtifact) error {
	if len(fact.VerificationBranches) == 0 {
		return nil
	}
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return err
	}
	violations, err := e.storedBranchViolations(ctx, tx, *issue, fact.VerificationBranches)
	if err != nil {
		return err
	}
	var told []string
	for _, violation := range violations {
		fresh, err := e.store.MarkProcessed(ctx, tx, nonMergingBranchToldSource,
			fmt.Sprintf("%q %q %q %q %q", fact.Key, fact.ArtifactID, violation.Check, violation.Branch, violation.Task))
		if err != nil {
			return err
		}
		if fresh {
			reason := violation.Reason()
			told = append(told, strings.ToUpper(reason[:1])+reason[1:])
		}
	}
	if len(told) == 0 {
		return nil
	}
	return e.notice(ctx, tx, fact.Key, record.Notice{Kind: record.VerificationBranchEntryNotice, Role: claim.RoleArchitect,
		Reason: fmt.Sprintf("A person approved version %d of the Verification document of %s. %s Legion changed nothing in the plan. "+
			"Name the branch of a task that merges by itself in the check, or give a plan in which that task merges by itself.",
			fact.Version, fact.Key, strings.Join(told, " "))})
}

func (e *Engine) storedBranchViolations(ctx context.Context, tx pgx.Tx, issue record.Issue, checks []plan.CheckBranches) ([]plan.NonMergingBranch, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil || stored == nil || len(stored.Tasks) < 2 {
		return nil, err
	}
	readmitted, err := record.ReadmittedTaskBranches(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, fmt.Errorf("read the former task branches of %s at generation %d: %w", issue.Key, issue.Generation, err)
	}
	branches := make(map[string]string, len(stored.Tasks))
	for _, task := range stored.Tasks {
		branches[task.Task] = stored.PredictedTaskBranch(issue.Key, task, readmitted)
	}
	return plan.NonMergingCheckBranches(issueRepository(&issue), e.cfg.RepositoryRenames.Same, stored.Blocks(), branches, checks), nil
}

// givenBranchViolations judges the checks a plan registration read (fact.VerificationBranches)
// against the version given, each task's branch as the record will name it (proposedPlanBranches),
// in the recorded issue's repository, else the one Dispatch resolved for a child not recorded yet.
func (e *Engine) givenBranchViolations(ctx context.Context, tx pgx.Tx, fact intake.PlanGiven, issue *record.Issue, given *givenVersion) ([]plan.NonMergingBranch, error) {
	if len(fact.VerificationBranches) == 0 {
		return nil, nil
	}
	choices, err := proposedPlanBranches(ctx, tx, given)
	if err != nil {
		return nil, err
	}
	branches := make(map[string]string, len(choices))
	for id, choice := range choices {
		branches[id] = choice.Ref
	}
	repo := fact.ResolvedRepo
	if issue != nil {
		repo = issueRepository(issue)
	}
	return plan.NonMergingCheckBranches(repo, e.cfg.RepositoryRenames.Same, fact.Plan.Tasks, branches, fact.VerificationBranches), nil
}

// issueRepository prefers GitHub's spelling for a recorded issue. An empty name leaves
// repository-qualified entries and scoped checks unjudged.
func issueRepository(issue *record.Issue) string {
	return cmp.Or(issue.GitHubRepo, issue.Repo)
}

func verificationBranchRefusals(violations []plan.NonMergingBranch) []plan.Refusal {
	shown := min(len(violations), plan.MostReasons)
	refusals := make([]plan.Refusal, 0, shown+1)
	for _, violation := range violations[:shown] {
		refusals = append(refusals, plan.Refusal{Task: violation.Task, Reason: violation.Reason()})
	}
	if rest := len(violations) - shown; rest > 0 {
		refusals = append(refusals, plan.Refusal{Reason: fmt.Sprintf("There are %d more check branch entries on nonmerging tasks.", rest)})
	}
	return refusals
}
