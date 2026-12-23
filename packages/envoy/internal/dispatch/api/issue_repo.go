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

// server keeps in one place: refs.IssueRepository reads the same terms for a single key, for the
// record route and the pull-request head attribution, and the results read scans them beside the
// issue's Verification document (verificationDocumentOfRead), so an issue read and those cannot
// name different repositories for the same issue.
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

// answer is the scanned resolve in checkIssueRepository's three states (answeredRepository).
func (r *repoScan) answer(key string) repositoryAnswer {
	_, resolved, err := r.resolve(key)
	return answeredRepository(key, resolved, err)
}

// answeredRepository is the resolve of issueKey's repository, repo or err, in checkIssueRepository's
// three states: the repository, nil answered where none resolves, and nil unanswered, logged, where
// the resolve did not answer.
func answeredRepository(issueKey string, repo *string, err error) repositoryAnswer {
	if err != nil {
		slog.Warn("dispatch: resolve the repository of a check's issue", "issue", issueKey, "error", err)
		return repositoryAnswer{}
	}
	return repositoryAnswer{repo: repo, answered: true}
}

// The record route resolves through this one function, and the results read through the same
// terms in its read of the Verification document, answered in the same three states
// (repoScan.answer): two hand-kept copies of this resolve are how a refusal and a result's answer
// come to name different repositories.
// proof that the repository holds no such commit (results_linked.go, refuseUnknownCommit).
func checkIssueRepository(ctx context.Context, q store.Queryer, issueKey string) repositoryAnswer {
	repo, err := refs.IssueRepository(ctx, q, issueKey)
	return answeredRepository(issueKey, repo, err)
}
