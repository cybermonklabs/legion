//go:build !testhooks

package issues

import "github.com/sjawhar/envoy/internal/dispatch/api/core"

func (*Server) aroundNewIssueSettings(read func() (core.NewIssueSettings, error)) (core.NewIssueSettings, error) {
	return read()
}
