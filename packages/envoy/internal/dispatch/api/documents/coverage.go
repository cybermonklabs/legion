package documents

import (
	"context"

	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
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

func (s *Server) approvalCoverage(ctx context.Context, q core.Queryer, who model.Actor, artifact model.Artifact) (gaps []string, unread bool, err error) {
	if !core.IsSpecDocument(artifact) {
		return []string{}, false, nil
	}
	coverage, err := documentkit.Of(s.Server).IssueCoverage(ctx, q, who, *artifact.IssueKey, nil)
	if _, refused := connwait.Refused(err); refused {
		return nil, false, err
	}
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", artifact.ID, "error", docs.LoggedError(err))
		return []string{}, true, nil
	}
	return missingCheckGaps(coverage), false, nil
}
