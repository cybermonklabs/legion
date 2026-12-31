package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) ReadIssueChecks(ctx context.Context, issueKey, at string, readOnly bool, gate *checkkit.CiGate, trees *texttrees.Reader) (checkkit.IssueCheckResults, *checkkit.ComparisonReader, error) {
	return checkkit.Of(s.Server).ReadIssueChecksView(ctx, issueKey, at, readOnly, gate, trees, checkkit.ResultsView{EveryResult: true})
}
