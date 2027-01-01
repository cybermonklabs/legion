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

// CoveredDocument is what the coverage of an approval request reads of the document that it names.
type CoveredDocument struct {
	id     string
	specOf *string
}

// CoveredDocumentOf takes those facts from the document's row.
func CoveredDocumentOf(artifact model.Artifact) CoveredDocument {
	covered := CoveredDocument{id: artifact.ID}
	if core.IsSpecDocument(artifact) {
		covered.specOf = artifact.IssueKey
	}
	return covered
}

func (s *Server) approvalCoverage(ctx context.Context, q core.Queryer, who model.Actor, document CoveredDocument) (gaps []string, unread bool) {
	if document.specOf == nil {
		return []string{}, false
	}
	coverage, err := documentkit.Of(s.Server).IssueCoverage(ctx, q, who, *document.specOf, nil)
	if err != nil {
		slog.Warn("dispatch: read the coverage an approval request reports", "artifact", document.id, "error", docs.LoggedError(err))
		return []string{}, true
	}
	return missingCheckGaps(coverage), false
}
