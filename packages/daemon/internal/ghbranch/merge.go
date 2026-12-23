package ghbranch

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

type MergeResult int

const (
	MergeJoined MergeResult = iota + 1
	MergeNothing
	MergeConflict
)

func (m MergeResult) String() string {
	switch m {
	case MergeJoined:
		return "joined"
	case MergeNothing:
		return "nothing to merge"
	case MergeConflict:
		return "conflict"
	default:
		return fmt.Sprintf("MergeResult(%d)", int(m))
	}
}

func Merge(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, base, head, message string, rules *leakguard.RuleSet) (MergeResult, error) {
	failed := func(err error) error {
		return fmt.Errorf("merge %s into %s on %s: %w", head, base, repo, err)
	}
	if rules != nil {
		if err := rules.Check(ctx, "the write", leakguard.Record{Label: "the merge's commit message", Text: message}); err != nil {
			return 0, failed(err)
		}
	}
	status, err := github.PostStatus(ctx, "/merges", map[string]string{"base": base, "head": head, "commit_message": message}, nil)
	var answer *githubrest.Answer
	switch {
	case err == nil && status == http.StatusCreated:
		return MergeJoined, nil
	case err == nil && status == http.StatusNoContent:
		return MergeNothing, nil
	case err == nil:
		return 0, failed(fmt.Errorf("GitHub answered %d, which is neither a merge commit (201) nor nothing to merge (204)", status))
	case errors.As(err, &answer) && answer.Status == http.StatusConflict:
		return MergeConflict, nil
	default:
		return 0, failed(err)
	}
}

func Head(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, error) {
	commit, found, err := refCommit(ctx, github, repo, branch)
	if err == nil && !found {
		err = fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, errNoRef)
	}
	return commit, err
}

var errNoRef = fmt.Errorf("%w", errNoCommit)

func NoBranch(err error) bool {
	return errors.Is(err, errNoRef)
}
