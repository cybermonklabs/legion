//go:build !testhooks

package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (*Server) aroundNewIssueSettings(read func(*http.Request) (core.NewIssueSettings, error)) func(*http.Request) (core.NewIssueSettings, error) {
	return read
}
