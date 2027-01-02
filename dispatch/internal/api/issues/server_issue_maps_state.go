package issues

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func RegisterIssueMapsState(s *core.Server) {
	s.IssueMapWalkLimit = IssueMapWalkBound
}
