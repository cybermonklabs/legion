package ghbranch

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

// RefusalKind is why a create of an issue's branch failed in a way the same create meets again
// (Refusal): what GitHub answered, or that the deployment's rules refuse the branch's name.
type RefusalKind string

const (
	// RefusedName is a branch name the deployment's private-name rules match (leakguard.Refusal):
	// the name is the issue's own, so every retry sends the same one.
	RefusedName RefusalKind = "name-refused"
	// RefusedForbidden is a REST call GitHub answered 403 that is no rate limit: the App lacks a
	// permission the call needs, which only a person grants.
	RefusedForbidden RefusalKind = "forbidden"
	// RefusedNotFound is a REST call GitHub answered 404: a repository the App cannot see, or a
	// base branch GitHub does not have.
	RefusedNotFound RefusalKind = "not-found"
	// RefusedConflict is a REST call GitHub answered 409: a repository with no commit, which holds
	// nothing to start a branch at.
	RefusedConflict RefusalKind = "conflict"
	// RefusedUnprocessable is a create GitHub answered 422 with anything but "Reference already
	// exists", which Create reads as the branch it was asked for.
	RefusedUnprocessable RefusalKind = "unprocessable"
	// RefusedNoCommit is a read of the base branch's ref that GitHub answered with no commit.
	RefusedNoCommit RefusalKind = "no-commit"
)

// Refusal is a failure of Create that the same call meets again, with its kind: GitHub's verdict on
// the App, the repository or the request, or the deployment's rules on the branch's name. Err is
// the failure as the call met it, and its text is the refusal's.
type Refusal struct {
	Kind RefusalKind
	Err  error
}

func (r *Refusal) Error() string { return r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

// PermanentRefusal is the kind of refusal err carries, and whether it carries one: a failure of
// Create that a retry meets again (Refusal).
func PermanentRefusal(err error) (RefusalKind, bool) {
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		return "", false
	}
	return refusal.Kind, true
}

// errNoCommit is the end of Create's error when GitHub's read of the base names no commit, so the
// error's text is as it was, and refusalKind reads its kind from it.
var errNoCommit = errors.New("GitHub named no commit")

// withRefusal is err as Create returns it: a *Refusal of err's kind where a retry meets it again
// (refusalKind), and err as it is otherwise.
func withRefusal(err error) error {
	if err == nil {
		return nil
	}
	if kind, ok := refusalKind(err); ok {
		return &Refusal{Kind: kind, Err: err}
	}
	return err
}

// refusalKind is the kind of refusal err is, and whether it is one a retry meets again. These are
// GitHub's documented refusals of the calls Create makes, and the deployment's rules:
//
//   - a REST answer that is no rate limit: 403 (the App lacks the permission), 404 (a repository
//     the App cannot see, or a base GitHub does not have), 409 (a repository with no commit) and
//     422 (a create GitHub will not take);
//   - an answer that lacks what the call needs: no commit;
//   - a branch name the deployment's rules match.
//
// Nothing else is. A rate limit of the API (a 429, the secondary limit's 403), a 5xx, a 401 for a
// token GitHub did not take, and a call that got no answer may each pass on a retry, as the
// merge-state reads read GitHub's answers (internal/daemon's queryGate.settle): an answer of
// GitHub's own is GitHub's verdict, and no answer is no verdict.
func refusalKind(err error) (RefusalKind, bool) {
	var named *leakguard.Refusal
	switch {
	case errors.As(err, &named):
		return RefusedName, true
	case errors.Is(err, errNoCommit):
		return RefusedNoCommit, true
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		if answer.RateLimited {
			return "", false
		}
		switch answer.Status {
		case http.StatusForbidden:
			return RefusedForbidden, true
		case http.StatusNotFound:
			return RefusedNotFound, true
		case http.StatusConflict:
			return RefusedConflict, true
		case http.StatusUnprocessableEntity:
			return RefusedUnprocessable, true
		}
	}
	return "", false
}
