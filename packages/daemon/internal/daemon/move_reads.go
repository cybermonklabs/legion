package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// githubCommit is the part of GitHub's GET /commits/{sha} a move read reads: the commit's parents.
type githubCommit struct {
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

// readMoves reads, for each move pr owes a judgement (record.MoveRead with no Forward), the parents
// of its head commit (GET /commits/{sha}) and, for each parent other than the move's start, whether
// it is base's head or an ancestor of it (GET /compare/{base}...{parent}: identical or behind), with
// github, the implement App's client of pr's repository. applyMergeabilityAnswer calls it for every
// merge-state read, so the read a move asks for judges it (workflow's judgeMoveReads,
// classify.ForwardMerge), and the answer rides on that read's fact
// (intake.PullRequestMergeability.Moves). A move whose commit or compare it could not read is left
// out, counted as unread, and stays owed, so the read counts as incomplete (answerIncomplete) and
// the readers read again. Each read is bounded as the per-issue read's is.
func (w *workflowRuntime) readMoves(ctx context.Context, github githubrest.Client, pr record.PullRequest, base string) ([]record.MoveJudgement, int) {
	var judgements []record.MoveJudgement
	unread := 0
	for _, move := range pr.MoveReads {
		if move.Forward != nil {
			continue
		}
		if base == "" {
			unread++
			continue
		}
		judgement, err := moveJudgement(ctx, github, move, base)
		attributes := []any{"repo", pr.Repo, "pullRequest", pr.Number, "before", move.Before, "head", move.SHA, "base", base}
		if err != nil {
			w.log.Warn("github: read a move of the head for its judgement", append(attributes, "error", err)...)
			unread++
			continue
		}
		w.log.Info("github: read a move of the head for its judgement", append(attributes, "parents", judgement.Parents, "baseParents", judgement.BaseParents)...)
		judgements = append(judgements, judgement)
	}
	return judgements, unread
}

// moveJudgement is readMoves' reads of one move.
func moveJudgement(ctx context.Context, github githubrest.Client, move record.MoveRead, base string) (record.MoveJudgement, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	var commit githubCommit
	if err := github.Get(read, "/commits/"+move.SHA, &commit); err != nil {
		return record.MoveJudgement{}, err
	}
	judgement := record.MoveJudgement{Before: move.Before, SHA: move.SHA, Parents: []string{}, BaseParents: []string{}}
	for _, parent := range commit.Parents {
		judgement.Parents = append(judgement.Parents, parent.SHA)
	}
	if len(judgement.Parents) < 2 {
		return judgement, nil
	}
	for _, parent := range judgement.Parents {
		if parent == move.Before {
			continue
		}
		comparison, err := github.Compare(read, base, parent)
		if err != nil {
			return record.MoveJudgement{}, err
		}
		if comparison.Status == "identical" || comparison.Status == "behind" {
			judgement.BaseParents = append(judgement.BaseParents, parent)
		}
	}
	return judgement, nil
}
