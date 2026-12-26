package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// parseIssueRepo accepts any owner/name GitHub could hold (refs.ParseGitHubRepo), mapped to a
// project or not (migration 20261112004945), so a write stores an issue's own repository with the
// issue's row.
func parseIssueRepo(raw json.RawMessage, member string, code apicode.Code) (repo *string, provided bool, err error) {
	return decodeTriState(raw, nil, func(raw json.RawMessage) (*string, error) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, errorf(code, `%s must be "owner/name" or null`, member)
		}
		owner, name, err := refs.ParseGitHubRepo(strings.TrimSpace(value))
		if err != nil {
			return nil, errorf(code, `%s must be "owner/name" (got %q)`, member, value)
		}
		canonical := owner + "/" + name
		return &canonical, nil
	})
}

type repoScan struct {
	own, resolved *string
	tooDeep       bool
}

func (r *repoScan) targets() []any { return []any{&r.own, &r.resolved, &r.tooDeep} }

func (r *repoScan) resolve(key string) (own, resolved *string, err error) {
	if r.tooDeep {
		return nil, nil, fmt.Errorf("resolve the repository of %s: its parent chain is deeper than %d links or loops", key, parentDepthCap)
	}
	return r.own, r.resolved, nil
}

func (r *repoScan) answer(key string) repositoryAnswer {
	_, resolved, err := r.resolve(key)
	return answeredRepository(key, resolved, err)
}

func answeredRepository(issueKey string, repo *string, err error) repositoryAnswer {
	if err != nil {
		slog.Warn("dispatch: resolve the repository of a check's issue", "issue", issueKey, "error", err)
		return repositoryAnswer{}
	}
	return repositoryAnswer{repo: repo, answered: true}
}

func checkIssueRepository(ctx context.Context, q store.Queryer, issueKey string) repositoryAnswer {
	repo, err := refs.IssueRepository(ctx, q, issueKey)
	return answeredRepository(issueKey, repo, err)
}
