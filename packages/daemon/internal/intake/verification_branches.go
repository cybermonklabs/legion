package intake

import (
	"context"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
			checks = append(checks, plan.CheckBranches{Check: block.ID, Branches: branches, Repo: strings.TrimSpace(block.Attributes["ci_repo"]), Version: version})
		}
	}
	return checks, nil
}
