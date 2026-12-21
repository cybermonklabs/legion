package intake

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ciRepoScope is the repository a check's `ci_repo` scopes it to, read as Dispatch and the
// daemon's close read (record.CloseFacts.CheckMerge) read it, so `Acme/Widgets.GIT` scopes to
// `acme/widgets`; "" is no scope. A value that is only `.git` stays a scope naming no repository,
// as in Dispatch, rather than becoming no scope.
func ciRepoScope(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	return cmp.Or(ghconfig.RepositoryName(trimmed), strings.ToLower(trimmed))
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
