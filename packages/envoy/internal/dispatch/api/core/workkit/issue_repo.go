package workkit

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/resultkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/speckit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func ParseIssueRepo(raw json.RawMessage, member string, code apicode.Code) (repo *string, provided bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, wirekit.Errorf(code, `%s must be "owner/name" or null`, member)
		}
		owner, name, err := refs.ParseGitHubRepo(strings.TrimSpace(value))
		if err != nil {
			return nil, wirekit.Errorf(code, `%s must be "owner/name" (got %q)`, member, value)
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
		return nil, nil, fmt.Errorf("resolve the repository of %s: its parent chain is deeper than %d links or loops", key, speckit.ParentDepthCap)
	}
	return r.Own, r.Resolved, nil
}

func (r *RepoScan) Answer(key string) resultkit.RepositoryAnswer {
	_, resolved, err := r.Resolve(key)
	return answeredRepository(key, resolved, err)
}

func answeredRepository(issueKey string, repo *string, err error) resultkit.RepositoryAnswer {
	if err != nil {
		slog.Warn("dispatch: resolve the repository of a check's issue", "issue", issueKey, "error", err)
		return resultkit.RepositoryAnswer{}
	}
	return resultkit.RepositoryAnswer{Repo: repo, Answered: true}
}

func CheckIssueRepository(ctx context.Context, q store.Queryer, issueKey string) resultkit.RepositoryAnswer {
	repo, err := refs.IssueRepository(ctx, q, issueKey)
	return answeredRepository(issueKey, repo, err)
}
