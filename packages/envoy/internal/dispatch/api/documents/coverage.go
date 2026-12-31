package documents

import (
	"context"

	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func noCheckGap(blockID string) string {
	return blockID + " " + core.NoCheckReason
}

func missingCheckGaps(coverage displaymodel.IssueCoverage) []string {
	if len(coverage.Requirements) == 0 {
		return []string{core.NoRequirementsGap}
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

func (s *Server) approvalCoverageOf(ctx context.Context, q core.Queryer, who model.Actor, id string) (approvalCoverage, error) {
	artifact, err := s.LoadArtifact(ctx, q, id)
	if err != nil {
		return approvalCoverage{}, err
	}
	if !core.IsSpecDocument(artifact) {
		return approvalCoverage{gaps: []string{}}, nil
	}
	coverage, err := s.CheckCoverage(ctx, q, who, *artifact.IssueKey)
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", artifact.ID, "error", docs.LoggedError(err))
		return approvalCoverage{gaps: []string{}, unread: true}, nil
	}
	return approvalCoverage{gaps: missingCheckGaps(coverage), indexOwed: coverage.IndexOwed}, nil
}
