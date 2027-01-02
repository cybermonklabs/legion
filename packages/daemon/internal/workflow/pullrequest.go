package workflow

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	Issue  *record.Issue
	Merger claim.Token
	RunID  string
	Left   string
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
