package delivery

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
)

func (s *Server) ReadIssueChecks(ctx context.Context, issueKey, at string, gate *checkkit.CiGate) (checkkit.IssueCheckResults, *checkkit.ComparisonReader, error) {
	return checkkit.Of(s.Server).ReadIssueChecksView(ctx, issueKey, at, false, gate, nil, checkkit.ResultsView{EveryResult: true})
}
