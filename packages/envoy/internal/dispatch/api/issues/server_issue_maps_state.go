package issues

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func RegisterIssueMapsState(s *core.Server) {
	s.IssueMapWalkLimit = IssueMapWalkBound
}
