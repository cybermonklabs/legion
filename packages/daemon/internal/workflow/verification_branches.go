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

// nonMergingBranchToldSource keys the receipt of each told check by its document, check, branch and
// task, not by version or event, so an approval of a later version that keeps the check tells
// nothing again.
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
	return plan.NonMergingCheckBranches(issue.Key, issueRepository(&issue), stored.Blocks(), assignedBranches(issue.Key, stored), checks), nil
}

// issueRepository is the repository a check's qualified entry must name to name a task of issue:
// GitHub's spelling, else the record's, and none for an issue the record does not hold.
func issueRepository(issue *record.Issue) string {
	if issue == nil {
		return ""
	}
	return cmp.Or(issue.GitHubRepo, issue.Repo)
}

func assignedBranches(issue string, stored *record.StoredPlan) map[string]string {
	if stored == nil {
		return nil
	}
	assigned := make(map[string]string)
	for _, row := range stored.Tasks {
		if row.Branch != "" {
			assigned[row.Task] = row.Branch
		}
	}
	own := claim.IssueBranch(issue)
	if task, ok := stored.AssignedTaskOfBranch(issue, own); ok {
		assigned[task] = own
	}
	return assigned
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
