//go:build testhooks

package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/testcall"
)

// ReachesEndedRoutes reports whether the handler of an ended route still answers r, as it does for a
// request that a test wrote.
func ReachesEndedRoutes(r *http.Request) bool { return testcall.Sent(r) }
