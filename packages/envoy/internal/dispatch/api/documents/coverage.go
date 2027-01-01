package documents

import (
	"context"

	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func noCheckGap(blockID string) string {
	return blockID + " " + documentkit.NoCheckReason
}

func missingCheckGaps(coverage displaymodel.IssueCoverage) []string {
	if len(coverage.Requirements) == 0 {
		return []string{documentkit.NoRequirementsGap}
	}
	gaps := []string{}
	for _, requirement := range coverage.Requirements {
		if requirement.Checks == 0 && requirement.State != graphstore.StateProposed {
			gaps = append(gaps, noCheckGap(requirement.BlockID))
		}
	}
	return gaps
}

// approvalCoverage is what an approval request says of the requirements of the spec it asks for.
type approvalCoverage struct {
	gaps      []string
	unread    bool
	indexOwed *displaymodel.IndexOwed
}

func (s *Server) approvalCoverage(ctx context.Context, q core.Queryer, who model.Actor, artifact model.Artifact) approvalCoverage {
	if !core.IsSpecDocument(artifact) {
		return approvalCoverage{gaps: []string{}}
	}
	coverage, err := documentkit.Of(s.Server).CheckCoverage(ctx, q, who, *artifact.IssueKey)
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", artifact.ID, "error", docs.LoggedError(err))
		return approvalCoverage{gaps: []string{}, unread: true}
	}
	return approvalCoverage{gaps: missingCheckGaps(coverage), indexOwed: coverage.IndexOwed}
}
