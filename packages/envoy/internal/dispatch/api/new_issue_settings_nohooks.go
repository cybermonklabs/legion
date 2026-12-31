//go:build !testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

func (s *server) newIssueOverride() (core.NewIssueSettings, bool) {
	return core.NewIssueSettings{}, false
}
