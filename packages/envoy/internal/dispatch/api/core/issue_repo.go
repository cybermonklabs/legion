package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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

type repoScan struct {
	Own, Resolved *string `json:"-" dispatch:"private"`
	TooDeep       bool    `json:"-" dispatch:"private"`
}

func (r *repoScan) targets() []any { return []any{&r.Own, &r.Resolved, &r.TooDeep} }

func (r *repoScan) resolve(key string) (own, resolved *string, err error) {
	if r.TooDeep {
		return nil, nil, fmt.Errorf("resolve the repository of %s: %w", key, refs.ErrIssueRepoTooDeep)
	}
	return r.Own, r.Resolved, nil
}

func (r *repoScan) answer(ctx context.Context, key string) RepositoryAnswer {
	_, resolved, err := r.resolve(key)
	return answeredRepository(ctx, key, resolved, err)
}

func answeredRepository(ctx context.Context, issueKey string, repo *string, err error) RepositoryAnswer {
	if err != nil {
		accesslog.Logger(ctx).Warn("dispatch: resolve the repository of a check's issue", "issue", issueKey, "error", err)
		return RepositoryAnswer{}
	}
	return RepositoryAnswer{Repo: repo, answered: true}
}

func CheckIssueRepository(ctx context.Context, q store.Queryer, issueKey string) RepositoryAnswer {
	repo, err := refs.IssueRepository(ctx, q, issueKey)
	return answeredRepository(ctx, issueKey, repo, err)
}
