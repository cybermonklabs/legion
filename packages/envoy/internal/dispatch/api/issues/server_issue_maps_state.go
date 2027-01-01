package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func RegisterIssueMapsState(s *core.Server) {
	s.IssueMapWalkLimit = IssueMapWalkBound
}
