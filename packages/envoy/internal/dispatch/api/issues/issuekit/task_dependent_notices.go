package issuekit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
)

// SettleCheckDefectsOf reads the issue's checks as its verified close compares them and settles the
// notices of their defects (settleCheckDefects). A failed read or write leaves the notices owed: the
// next settlement, at the issue's next after_merge failure or verified close request, sends them.
func (s *Server) SettleCheckDefectsOf(ctx context.Context, issue string) {
	checks, err := s.CheckDefectChecks(ctx, issue)
	if err != nil {
		s.Log().Warn("dispatch: read the checks of an issue to settle its check defect notices", "issue", issue, "error", err)
		return
	}
	checkkit.Of(s.Server).SettleCheckDefectsOfForAPI(ctx, issue, checks)
}
