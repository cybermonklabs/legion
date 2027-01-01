package workflow

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/classify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) putPullRequest(ctx context.Context, tx pgx.Tx, pr record.PullRequest) error {
	to, err := e.issueSpelling(ctx, tx, pr)
	if err != nil {
		return err
	}
	if to != "" {
		if err := e.store.MovePullRequest(ctx, tx, pr.Repo, pr.Number, to); err != nil {
			return err
		}
		pr.Repo = to
	}
	recorded, err := e.store.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
	if err != nil {
		return err
	}
	if notice := pr.ConflictNotice; notice != nil && (notice.Head != pr.HeadSHA || (recorded != nil && recorded.HeadSHA != pr.HeadSHA)) {
		pr.ConflictNotice = nil
	}
	if recorded == nil {
		issue, err := e.store.Issue(ctx, tx, pr.Issue)
		if err != nil {
			return err
		}
		if issue != nil && issue.SlotBinding != nil {
			ends, err := e.endsSlotBinding(ctx, tx, *issue, pr)
			if err != nil {
				return err
			}
			if ends {
				stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
				if err != nil {
					return err
				}
				if stored != nil {
					task, held := stored.TaskOfBranch(*issue, pr.Repo, pr.Branch)
					if !held {
						task, _ = stored.MergingTask()
					}
					ends = task == issue.SlotBinding.Task
				}
			}
			if ends {
				if err := e.endSlotBinding(ctx, tx, issue); err != nil {
					return err
				}
			}
		}
	}
	if err := e.store.PutPullRequest(ctx, tx, pr); err != nil {
		return err
	}
	if recorded != nil && !pullRequestNews(*recorded, pr) {
		return nil
	}
	return e.store.MarkIssueMoved(ctx, tx, pr.Issue, e.now())
}

func (e *Engine) endsSlotBinding(ctx context.Context, tx pgx.Tx, issue record.Issue, pr record.PullRequest) (bool, error) {
	bound := issue.SlotBinding.PullRequest
	if pr.Number != bound {
		return true, nil
	}
	repositories, err := e.store.PullRequestRepositoriesOfNumber(ctx, tx, issue.Key, bound)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(repositories, func(repo string) bool {
		return !e.sameRepository(repo, pr.Repo)
	}), nil
}

func (e *Engine) issueSpelling(ctx context.Context, tx pgx.Tx, pr record.PullRequest) (string, error) {
	if _, paired := e.cfg.RepositoryRenames.Partner(pr.Repo); !paired {
		return "", nil
	}
	issue, err := e.store.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return "", err
	}
	return e.issueNameOf(*issue, pr.Repo), nil
}

func (e *Engine) issueNameOf(issue record.Issue, repo string) string {
	if strings.EqualFold(issue.GitHubRepo, repo) || !e.sameRepository(issue.GitHubRepo, repo) {
		return ""
	}
	return issue.GitHubRepo
}

func pullRequestNews(before, after record.PullRequest) bool {
	return classify.JudgementChanged(before, after) ||
		(before.Run == nil) != (after.Run == nil) ||
		!slices.Equal(before.Pushes, after.Pushes) ||
		before.State != after.State ||
		before.Base != after.Base ||
		before.ReviewSeen != after.ReviewSeen ||
		before.Mergeability != after.Mergeability ||
		before.MergeState != after.MergeState ||
		!classify.SameCount(before.ReviewsRequested, after.ReviewsRequested) ||
		before.HeadChecks != after.HeadChecks ||
		before.ConflictingHead != after.ConflictingHead ||
		before.MergeSHA != after.MergeSHA
}

type MergeAt struct {
	Issue       *record.Issue
	PullRequest *record.PullRequest
	Task        string
	Merger      claim.Token
	RunID       string
	Left        string
}

func (at MergeAt) NoticeLeft() string {
	if at.Left != "" {
		return at.Left
	}
	if at.Merger == "" {
		return "the pull request has no open merger run"
	}
	return ""
}

func MergingAt(ctx context.Context, store record.Store, tx pgx.Tx, key string, repoOf func(string) string, number int, head string) (MergeAt, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return MergeAt{}, err
	}
	lingers, err := record.TreeLingers(ctx, store, tx, issue.Tree)
	if err != nil {
		return MergeAt{}, err
	}
	stored, err := store.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return MergeAt{}, err
	}
	repo := repoOf(issue.GitHubRepo)
	rows, err := store.MergeRunPullRequestRows(ctx, tx, key)
	if err != nil {
		return MergeAt{}, err
	}
	at := MergeAt{Issue: issue}
	for i := range rows {
		if rows[i].Number == number && strings.EqualFold(rows[i].Repo, repo) {
			at.PullRequest, at.Task = &rows[i], rows[i].Task
			break
		}
	}
	var assignedLink bool
	if at.PullRequest == nil {
		if task, sole := stored.MergingTask(); sole || stored == nil {
			linked, err := store.PullRequestRowByNumber(ctx, tx, repo, number)
			if err != nil {
				return MergeAt{}, err
			}
			at.Task = task
			if linked != nil && linked.Issue == key && linked.Linked {
				at.PullRequest = linked
				assignedLink = true
			}
		}
	}
	standing := *issue
	runTask := at.Task
	if stored == nil {
		runTask = defaultTask
	} else if s, ok := scopeOn(*issue, stored, at.Task); ok {
		standing.Phase = s.at()
	}
	at.Left = leftMergingAt(standing, lingers, at.PullRequest, repo, number, head)
	if at.Left != "" || runTask == "" {
		return at, nil
	}
	place := record.StepPlace{Task: runTask, Kind: record.PlaceMerge}
	run, ran, err := store.LatestRun(ctx, tx, key, place)
	if err != nil {
		return MergeAt{}, err
	}
	if ran && run.Mark == record.RunOpen && run.Ref.Generation() == issue.Generation && run.Role == claim.RoleMerger &&
		(assignedLink || run.PullRequest.Names(repo, number)) {
		at.Task, at.Merger = runTask, run.Claim
		at.RunID = cmp.Or(run.Kept.ID, StepID(key, run.Ref.Generation(), run.Ref.Place(), run.Ref.Starts()))
	}
	return at, nil
}

func leftMergingAt(issue record.Issue, lingers bool, pr *record.PullRequest, repo string, number int, head string) string {
	switch {
	case issue.Phase != phase.Merging:
		return fmt.Sprintf("the issue stands in %s, not merging", issue.Phase)
	case record.OutOfWorkflow(issue.Status):
		return fmt.Sprintf("the issue is out of the workflow at status %s", issue.Status)
	case lingers:
		return "the issue's tree lingers or has closed"
	case pr == nil:
		return "the record holds no pull request for the issue"
	case pr.Number != number || !strings.EqualFold(pr.Repo, repo):
		return fmt.Sprintf("the record holds pull request %s for the issue", prName(pr.Repo, pr.Number))
	case pr.State != record.PullRequestOpen:
		return fmt.Sprintf("the pull request is %s", pr.State)
	case pr.HeadSHA != head:
		return fmt.Sprintf("the record holds the pull request at %s", pr.HeadSHA)
	}
	return ""
}
