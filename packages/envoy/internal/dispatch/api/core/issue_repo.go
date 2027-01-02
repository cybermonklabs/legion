package core

import (
	"context"
	"encoding/json"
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
		return nil, nil, fmt.Errorf("resolve the repository of %s: its parent chain is deeper than %d links or loops", key, ParentDepthCap)
	}
	return r.Own, r.Resolved, nil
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

// JudgedRepository is the repository that the checks of issueKey are of. The issue can have it from an issue above it that the
// request may not see.
func JudgedRepository(ctx context.Context, q store.Queryer, issueKey string) (repo *string, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerJudgesChecks, func(q store.Queryer) (err error) {
		repo, err = refs.IssueRepository(ctx, q, issueKey)
		return err
	})
	return repo, err
}

func CheckIssueRepository(ctx context.Context, q store.Queryer, issueKey string) RepositoryAnswer {
	repo, err := JudgedRepository(ctx, q, issueKey)
	return answeredRepository(issueKey, repo, err)
}
