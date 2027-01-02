//go:build !testhooks

package issues

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"net/http"
)

func (*Server) aroundNewIssueSettings(read func(*http.Request) (core.NewIssueSettings, error)) func(*http.Request) (core.NewIssueSettings, error) {
	return read
}
