//go:build !testhooks

package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *Server) newIssueOverride() (core.NewIssueSettings, bool) {
	return core.NewIssueSettings{}, false
}
