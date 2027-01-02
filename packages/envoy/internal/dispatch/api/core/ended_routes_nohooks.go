//go:build !testhooks

package core

import "net/http"

// ReachesEndedRoutes reports whether the handler of an ended route still answers a request. In
// production none does.
func ReachesEndedRoutes(*http.Request) bool { return false }
