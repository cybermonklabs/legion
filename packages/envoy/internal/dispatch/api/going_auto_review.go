package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// autoReviewRoutes is the "<method> <pattern>" of each mounted route whose own declaration says
// Auto-review may run it.
func autoReviewRoutes(routes []core.ApiRoute) map[string]bool {
	declared := make(map[string]bool)
	for _, route := range routes {
		if route.AutoReview {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	return declared
}
