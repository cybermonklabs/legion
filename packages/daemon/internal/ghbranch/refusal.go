package ghbranch

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
)

type RefusalKind string

const (
	RefusedName             RefusalKind = "name-refused"
	RefusedForbidden        RefusalKind = "forbidden"
	RefusedNotFound         RefusalKind = "not-found"
	RefusedConflict         RefusalKind = "conflict"
	RefusedUnprocessable    RefusalKind = "unprocessable"
	RefusedNoBase           RefusalKind = "no-base"
	RefusedNoCommit         RefusalKind = "no-commit"
	RefusedNoNodeID         RefusalKind = "no-node-id"
	RefusedCompareStatus    RefusalKind = "compare-status"
	RefusedGraphQLForbidden RefusalKind = "graphql-forbidden"
	RefusedGraphQLNotFound  RefusalKind = "graphql-not-found"
)

type Refusal struct {
	Kind RefusalKind
	Err  error
}

func (r *Refusal) Error() string { return r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }

func PermanentRefusal(err error) (RefusalKind, bool) {
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		return "", false
	}
	return refusal.Kind, true
}

var (
	errNoBase        = errors.New("GitHub has no such branch")
	errNoCommit      = errors.New("GitHub named no commit")
	errNoNodeID      = errors.New("GitHub named none")
	errCompareStatus = errors.New("GitHub answered the status")
)

type mutationFailure struct{ err error }

func (m mutationFailure) Error() string { return m.err.Error() }

func (m mutationFailure) Unwrap() error { return m.err }

func withRefusal(err error) error {
	if err == nil {
		return nil
	}
	if kind, ok := refusalKind(err); ok {
		return &Refusal{Kind: kind, Err: err}
	}
	return err
}

func refusalKind(err error) (RefusalKind, bool) {
	var named *leakguard.Refusal
	switch {
	case errors.As(err, &named):
		return RefusedName, true
	case errors.Is(err, errNoBase):
		return RefusedNoBase, true
	case errors.Is(err, errNoCommit):
		return RefusedNoCommit, true
	case errors.Is(err, errNoNodeID):
		return RefusedNoNodeID, true
	case errors.Is(err, errCompareStatus):
		return RefusedCompareStatus, true
	}
	var mutation mutationFailure
	ofMutation := errors.As(err, &mutation)
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		if answer.RateLimited {
			return "", false
		}
		switch {
		case ofMutation && answer.Status == http.StatusForbidden:
			return RefusedGraphQLForbidden, true
		case ofMutation && answer.Status == http.StatusNotFound:
			return RefusedGraphQLNotFound, true
		case ofMutation:
			return "", false
		case answer.Status == http.StatusForbidden:
			return RefusedForbidden, true
		case answer.Status == http.StatusNotFound:
			return RefusedNotFound, true
		case answer.Status == http.StatusConflict:
			return RefusedConflict, true
		case answer.Status == http.StatusUnprocessableEntity:
			return RefusedUnprocessable, true
		}
		return "", false
	}
	var answered githubrest.GraphQLErrors
	if ofMutation && errors.As(err, &answered) {
		for _, refusal := range answered {
			switch refusal.Type {
			case "FORBIDDEN", "INSUFFICIENT_SCOPES":
				return RefusedGraphQLForbidden, true
			case "NOT_FOUND":
				return RefusedGraphQLNotFound, true
			}
		}
	}
	return "", false
}
