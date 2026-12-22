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

// MergeResult is GitHub's answer to a merge of one branch into another that is no error.
type MergeResult int

const (
	// MergeJoined is a merge commit on the base, whose parents are the base's head and the head's.
	MergeJoined MergeResult = iota + 1
	// MergeNothing is a head the base holds already: no commit, and no ref moved.
	MergeNothing
	// MergeConflict is a head whose changes conflict with the base's: the base is left where it was.
	MergeConflict
)

// String is the result's name, as a test or a log line reads it.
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

// Merge merges head, a branch or a full commit id, into base on repo, whose REST API github calls,
// with message as the merge commit's message (POST /repos/{owner}/{repo}/merges). GitHub's 201 is
// MergeJoined with the created commit's id, its 204 MergeNothing and its 409 MergeConflict with no
// commit id, none of them an error. Every other answer is an error naming the repository, the base
// and the head: an answer other than 2xx wraps
// GitHub's *githubrest.Answer (a 404 for a base or head GitHub does not have among them), and any
// other 2xx names its status. The API takes no idempotency key, so a caller that may send a merge
// again sends the commit it read (Head) rather than the branch, and the merge sent again joins the
// same work.
//
// The message is published on GitHub as a created ref's name is, so it passes the deployment's
// private-name rules before anything is sent, as Create's ref name does: rules, the rule set the
// daemon compiled from the deployment's rule file at boot, run alone (leakguard.RuleSet.Check). A
// message they match, and a rule pass that could not be made to run, are each an error, and
// nothing is sent. Nil rules are a deployment that names no rule file, and no private-name rule
// runs. Either way the merge reads no environment: the rules are what its caller hands it, never a
// rule file its process's environment may point at.
func Merge(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, base, head, message string, rules *leakguard.RuleSet) (MergeResult, string, error) {
	failed := func(err error) error {
		return fmt.Errorf("merge %s into %s on %s: %w", head, base, repo, err)
	}
	if rules != nil {
		if err := rules.Check(ctx, "the write", leakguard.Record{Label: "the merge's commit message", Text: message}); err != nil {
			return 0, "", failed(err)
		}
	}
	var merged struct {
		SHA string `json:"sha"`
	}
	status, err := github.PostStatus(ctx, "/merges", map[string]string{"base": base, "head": head, "commit_message": message}, &merged)
	var answer *githubrest.Answer
	switch {
	case err == nil && status == http.StatusCreated:
		if merged.SHA == "" {
			return 0, "", failed(errNoCommit)
		}
		return MergeJoined, merged.SHA, nil
	case err == nil && status == http.StatusNoContent:
		return MergeNothing, "", nil
	case err == nil:
		return 0, "", failed(fmt.Errorf("GitHub answered %d, which is neither a merge commit (201) nor nothing to merge (204)", status))
	case errors.As(err, &answer) && answer.Status == http.StatusConflict:
		return MergeConflict, "", nil
	default:
		return 0, "", failed(err)
	}
}

// Head is the commit branch of repo stands at, read through github, the repository's REST API, for
// a merge to send as its head (Merge). A branch GitHub does not have is an error naming it, which
// NoBranch tells, not an empty commit, and so is every other answer than 2xx, which wraps GitHub's
// *githubrest.Answer.
func Head(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, branch string) (string, error) {
	commit, found, err := refCommit(ctx, github, repo, branch)
	if err == nil && !found {
		err = fmt.Errorf("read refs/heads/%s of %s: %w", branch, repo, errNoRef)
	}
	return commit, err
}

// errNoRef is Head's answer for a branch GitHub does not have: errNoCommit, told apart from an
// answer of a branch that names no commit.
var errNoRef = fmt.Errorf("%w", errNoCommit)

// NoBranch says whether err is Head's answer for a branch GitHub does not have.
func NoBranch(err error) bool {
	return errors.Is(err, errNoRef)
}
