package intake

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ciRepoPattern is the `owner/name` shape Dispatch reads a `ci_repo` in (its
// refs.ParseExternalRepo): halves free of `/` and of RE2's `\s`, the name free of `#`.
var ciRepoPattern = regexp.MustCompile(`^([^/\s]+)/([^/\s#]+)$`)

// ciRepoScope is the repository a check's `ci_repo` scopes it to, read as Dispatch reads it
// (its api.ciRepoScopeOf): trimmed, lower-cased, one trailing `.git` trimmed off the name, so
// `Acme/Widgets.GIT` scopes to `acme/widgets`. A value of another shape keeps its trimmed,
// lower-cased form, which names no repository, and "" is no scope.
func ciRepoScope(raw string) string {
	repo := strings.TrimSpace(raw)
	if match := ciRepoPattern.FindStringSubmatch(repo); match != nil {
		return strings.ToLower(strings.TrimSpace(match[1])) + "/" +
			strings.TrimSuffix(strings.ToLower(strings.TrimSpace(match[2])), ".git")
	}
	return strings.ToLower(repo)
}

// ReadVerificationBranches reads a numbered version so a concurrent draft cannot supply its checks.
func ReadVerificationBranches(ctx context.Context, client dispatch.Client, issue, artifact string, version int) ([]plan.CheckBranches, error) {
	doc, err := client.PlanDocument(ctx, artifact, version)
	if err != nil {
		return nil, fmt.Errorf("read Verification %s at version %d: %w", artifact, version, err)
	}
	if doc.IssueKey != issue {
		return nil, fmt.Errorf("Verification %s at version %d is not a document of %s", artifact, version, issue)
	}
	var checks []plan.CheckBranches
	for _, block := range doc.Blocks {
		if branches := block.Attributes["branches"]; block.Type == record.CheckBlockType && branches != "" {
			checks = append(checks, plan.CheckBranches{Check: block.ID, Branches: branches, Repo: ciRepoScope(block.Attributes["ci_repo"]), Version: version})
		}
	}
	return checks, nil
}
