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

func (s *Server) approvalCoverage(ctx context.Context, q core.Queryer, who model.Actor, artifact model.Artifact) (gaps []string, unread bool) {
	if !core.IsSpecDocument(artifact) {
		return []string{}, false
	}
	coverage, err := documentkit.Of(s.Server).IssueCoverage(ctx, q, who, *artifact.IssueKey, nil)
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", artifact.ID, "error", docs.LoggedError(err))
		return []string{}, true
	}
	return missingCheckGaps(coverage), false
}
