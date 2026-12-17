package daemon

import (
	"context"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// maxMoveWalk bounds the commits a move read walks back from a move's head (moveJudgement): a
// move longer than that is judged no forward merge, as one push of more merges of main than that
// is no move a merger makes.
const maxMoveWalk = 16

// githubCommit is the part of GitHub's GET /commits/{sha} a move read reads: the commit's parents.
type githubCommit struct {
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
}

// readMoves reads, for each move pr owes a judgement (record.MoveRead with no Forward), the walk of
// its commits (moveJudgement) against main, the default branch of pr's repository
// (defaultBranches.Named), with github, the implement App's client of pr's repository. A pull
// request's base is not main where it is another task's branch, so the base decides nothing here
// (spec v129 R13, R24: a merge of a needed task's head is a join, no forward merge of main).
// applyMergeabilityAnswer calls it for every merge-state read, so the read a move asks for judges it
// (workflow's judgeMoveReads, classify.ForwardMerge), and the answer rides on that read's fact
// (intake.PullRequestMergeability.Moves). A move whose commit, compare or default branch it could
// not read is left out, counted as unread, and stays owed, so the read counts as incomplete
// (answerIncomplete) and the readers read again. Each read is bounded as the per-issue read's is.
func (w *workflowRuntime) readMoves(ctx context.Context, github githubrest.Client, pr record.PullRequest) ([]record.MoveJudgement, int) {
	var owed []record.MoveRead
	for _, move := range pr.MoveReads {
		if move.Forward == nil {
			owed = append(owed, move)
		}
	}
	if len(owed) == 0 {
		return nil, 0
	}
	main, err := w.mainOf(ctx, pr.Repo)
	if err != nil {
		w.log.Warn("github: read the default branch a move of the head is judged against", "repo", pr.Repo, "pullRequest", pr.Number, "error", err)
		return nil, len(owed)
	}
	var judgements []record.MoveJudgement
	unread := 0
	for _, move := range owed {
		judgement, err := moveJudgement(ctx, github, move, main)
		attributes := []any{"repo", pr.Repo, "pullRequest", pr.Number, "before", move.Before, "head", move.SHA, "main", main}
		if err != nil {
			w.log.Warn("github: read a move of the head for its judgement", append(attributes, "error", err)...)
			unread++
			continue
		}
		w.log.Info("github: read a move of the head for its judgement", append(attributes, "steps", judgement.Steps)...)
		judgements = append(judgements, judgement)
	}
	return judgements, unread
}

// mainOf is the default branch of repo, as GitHub names it (defaultBranches.Named).
func (w *workflowRuntime) mainOf(ctx context.Context, repo string) (string, error) {
	name, err := ghrepo.Parse("the repository a move is read in", repo)
	if err != nil {
		return "", err
	}
	named, err := w.defaultBranches.Named(ctx, name)
	if err != nil {
		return "", err
	}
	if named.DefaultBranch == "" {
		return "", fmt.Errorf("GitHub names no default branch of %s", repo)
	}
	return named.DefaultBranch, nil
}

// moveJudgement is readMoves' walk of one move, from its head back toward the head before it
// (record.MoveJudgement): at each commit it reads the parents (GET /commits/{sha}) and, of a commit
// with two, which parent is a commit of main that brings in a commit the other lacks (mainParent).
// Where the head commit is such a merge, it reads whether the head is itself on main (GET
// /compare/{main}...{head}: identical or behind), which merges no main into a task's head
// (record.MoveJudgement.HeadOnMain). The walk goes on at the other parent, and stops at the head
// before, at a commit that is no merge of main, after maxMoveWalk commits, or at a commit GitHub
// holds no record of (422, "No commit found for SHA"), read with no parents: a branch whose history
// was rewritten, which no later read would judge otherwise.
func moveJudgement(ctx context.Context, github githubrest.Client, move record.MoveRead, main string) (record.MoveJudgement, error) {
	read, cancel := context.WithTimeout(ctx, issueRead)
	defer cancel()
	judgement := record.MoveJudgement{Before: move.Before, SHA: move.SHA, Steps: []record.MergeStep{}}
	for at := move.SHA; len(judgement.Steps) < maxMoveWalk; {
		step := record.MergeStep{SHA: at, Parents: []string{}}
		var commit githubCommit
		if err := github.Get(read, "/commits/"+at, &commit); err != nil {
			if githubAnswered(err, http.StatusUnprocessableEntity) {
				judgement.Steps = append(judgement.Steps, step)
				return judgement, nil
			}
			return record.MoveJudgement{}, err
		}
		for _, parent := range commit.Parents {
			step.Parents = append(step.Parents, parent.SHA)
		}
		if len(step.Parents) == 2 {
			main, err := mainParent(read, github, step.Parents, main, move.Before)
			if err != nil {
				return record.MoveJudgement{}, err
			}
			step.Main = main
		}
		if at == move.SHA && step.Main != "" {
			onMain, err := github.Compare(read, main, move.SHA)
			if err != nil {
				return record.MoveJudgement{}, err
			}
			judgement.HeadOnMain = onMain.Status == "identical" || onMain.Status == "behind"
		}
		judgement.Steps = append(judgement.Steps, step)
		if step.Main == "" || judgement.HeadOnMain {
			return judgement, nil
		}
		task := step.Parents[0]
		if task == step.Main {
			task = step.Parents[1]
		}
		if task == move.Before {
			return judgement, nil
		}
		at = task
	}
	return judgement, nil
}

// mainParent is the one of parents, a merge commit's two, that is a commit of main (GET
// /compare/{main}...{parent}: identical or behind) and brings in a commit the other parent does not
// hold (GET /compare/{other}...{parent}: ahead or diverged), "" for none or both. The move's head
// before it is never main's side (classify.ForwardMerge requires it to be the task's), so it is not
// compared.
func mainParent(ctx context.Context, github githubrest.Client, parents []string, main, before string) (string, error) {
	var found []string
	for i, parent := range parents {
		if parent == before {
			continue
		}
		inMain, err := github.Compare(ctx, main, parent)
		if err != nil {
			return "", err
		}
		if inMain.Status != "identical" && inMain.Status != "behind" {
			continue
		}
		brings, err := github.Compare(ctx, parents[1-i], parent)
		if err != nil {
			return "", err
		}
		if brings.Status == "ahead" || brings.Status == "diverged" {
			found = append(found, parent)
		}
	}
	if len(found) != 1 {
		return "", nil
	}
	return found[0], nil
}
