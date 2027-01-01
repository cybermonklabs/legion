package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ParseIssueRepo(raw json.RawMessage, member string, code apicode.Code) (repo *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, Errorf(code, `%s must be "owner/name" or null`, member)
		}
		owner, name, err := refs.ParseGitHubRepo(strings.TrimSpace(value))
		if err != nil {
			return nil, Errorf(code, `%s must be "owner/name" (got %q)`, member, value)
		}
		canonical := owner + "/" + name
		return &canonical, nil
	})
}

type RepoScan struct {
	Own, Resolved *string `json:"-" dispatch:"private"`
	TooDeep       bool    `json:"-" dispatch:"private"`
}

func (r *RepoScan) Targets() []any { return []any{&r.Own, &r.Resolved, &r.TooDeep} }

func (r *RepoScan) Resolve(key string) (own, resolved *string, err error) {
	if r.TooDeep {
		return nil, nil, &IssueChainPastLimitError{Issue: key}
	}
	return r.Own, r.Resolved, nil
}

// IssueChainPastLimitError is the error of an issue whose stored parent chain is deeper than
// ParentDepthCap links or loops, so that its repository cannot be resolved. Create and reparent keep
// every chain they write within the limit (issuekit.RefuseParentTooDeep), so only rows written outside
// the API make one: it is stored corruption.
type IssueChainPastLimitError struct {
	Issue string
}

func (e *IssueChainPastLimitError) Error() string {
	return fmt.Sprintf("resolve the repository of %s: its parent chain is deeper than %d links or loops", e.Issue, ParentDepthCap)
}

func (e *IssueChainPastLimitError) Unwrap() error { return refs.ErrIssueRepoTooDeep }

// ChainPastLimitCause is the cause that the log line of a refused write names for an issue whose
// stored parent chain is past the limit or loops.
const ChainPastLimitCause = "parent_chain_past_limit"

// RefuseChainPastLimit answers a write about key that read an issue whose stored parent chain is past
// the limit, or loops (refs.ErrIssueRepoTooDeep: the issue an IssueChainPastLimitError names, else key),
// with the limit's refusal, ParentTooDeep, in place of a 500, and writes one log line on log that names
// the issue and the cause, since the chain is stored corruption. The refusal names the issue and how to
// bring it back within the limit. A refusal already made is returned as it is, and so is any other error.
func RefuseChainPastLimit(log *slog.Logger, key string, err error) error {
	var refused *apicode.Refused
	if !errors.Is(err, refs.ErrIssueRepoTooDeep) || errors.As(err, &refused) {
		return err
	}
	var pastLimit *IssueChainPastLimitError
	if errors.As(err, &pastLimit) {
		key = pastLimit.Issue
	}
	log.Warn("dispatch: a write read an issue whose stored parent chain is past the depth limit or loops, and was refused",
		"issue", key, "cause", ChainPastLimitCause, "code", apicode.ParentTooDeep.String())
	return &apicode.Refused{Code: apicode.ParentTooDeep, Cause: err, Message: fmt.Sprintf(
		"%v; an issue sits at most %d links below its root: move one of its ancestors so that it does", err, ParentDepthCap)}
}

func (r *RepoScan) Answer(key string) RepositoryAnswer {
	_, resolved, err := r.Resolve(key)
	return answeredRepository(key, resolved, err)
}

func answeredRepository(issueKey string, repo *string, err error) RepositoryAnswer {
	if err != nil {
		slog.Warn("dispatch: resolve the repository of a check's issue", "issue", issueKey, "error", err)
		return RepositoryAnswer{}
	}
	return RepositoryAnswer{Repo: repo, Answered: true}
}

func CheckIssueRepository(ctx context.Context, q store.Queryer, issueKey string) RepositoryAnswer {
	repo, err := refs.IssueRepository(ctx, q, issueKey)
	return answeredRepository(issueKey, repo, err)
}
