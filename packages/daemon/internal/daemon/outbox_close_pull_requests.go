package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closeTaskPullRequests uses the implement App. Plan removal closes by number. A merge can
// close a sibling only after GitHub proves its current head is in that merge's carrier.
func (r *outbox) closeTaskPullRequests(ctx context.Context, row record.OutboxRow, payload record.TaskPullRequestsClose) error {
	issue, err := r.issue(ctx, row.Issue)
	if err != nil {
		return err
	}
	if payload.Generation != issue.Generation {
		r.log.Info("outbox close of task pull requests serves an earlier generation; finished without acting", "row", row.ID, "issue", issue.Key,
			"generation", payload.Generation, "current", issue.Generation)
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, branchRowTimeout)
	defer cancel()
	github, repo, err := r.branchClient(ctx, issue)
	if err != nil {
		return err
	}
	numbers := payload.Numbers
	source := payload.AbsorbedBy
	if source != nil {
		if !r.repositories.same(source.Repo, repo.String()) || source.MergeNumber <= 0 ||
			source.CarrierNumber <= 0 || source.CarrierSHA == "" {
			return fmt.Errorf("the merge close of %s names no proved carrier in %s", issue.Key, repo)
		}
		numbers = payload.Candidates
	} else if strings.HasPrefix(payload.Comment, "Merged in #") {
		// The previous release queued these without ancestry or a carrier. Closing by number
		// would close unmerged work; drop the unsafe request and leave its branches alone.
		r.log.Warn("outbox left task pull requests open because the old merge-close row has no carrier commit", "row", row.ID, "issue", issue.Key)
		return nil
	}
	for _, number := range numbers {
		var allow func(githubrest.PullRequest) (bool, error)
		if source != nil {
			allow = func(pull githubrest.PullRequest) (bool, error) {
				if pull.Head.SHA == "" || !pull.HeadInBase() || !r.repositories.same(pull.BaseRepository(), repo.String()) {
					return false, nil
				}
				comparison, err := github.Compare(ctx, source.CarrierSHA, pull.Head.SHA)
				if err != nil || comparison.AheadBy != 0 || comparison.Status != "behind" && comparison.Status != "identical" {
					return false, err
				}
				return r.recordAbsorption(ctx, issue, source, pull.Number, pull.Head.SHA, pull.BaseRepository())
			}
		}
		closed, err := ghbranch.ClosePullRequest(ctx, github, repo, number, payload.Comment, r.privateNameRules, allow)
		if err != nil {
			return fmt.Errorf("close the pull request #%d of a task of %s: %w", number, issue.Key, err)
		}
		if closed {
			r.log.Info("outbox closed the pull request of a task of the issue", "row", row.ID, "issue", issue.Key, "pullRequest", number,
				"comment", payload.Comment)
		}
	}
	return nil
}

func (r *outbox) recordAbsorption(ctx context.Context, issue record.Issue, source *record.TaskMergeSource, number int, head, repo string) (bool, error) {
	kept := false
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		current, err := r.records.Issue(ctx, tx, issue.Key)
		if err != nil || current == nil || current.Generation != issue.Generation {
			return err
		}
		err = r.records.PutTaskPullRequestAbsorption(ctx, tx, record.TaskPullRequestAbsorption{
			Issue: issue.Key, Generation: issue.Generation, Number: number, HeadSHA: head, Repo: repo,
			MergeRepo: source.Repo, MergeNumber: source.MergeNumber, CarrierNumber: source.CarrierNumber, CarrierSHA: source.CarrierSHA,
		})
		kept = err == nil
		return err
	})
	return kept, err
}
