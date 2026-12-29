package api

import (
	"net/http"
	"testing"
)

// The routes are v2 only and must neither replay answers from the person-wide cache
// nor accept a session selector in the query.
func TestSessionMoveRoutesKeepOutOfTheResponseCache(t *testing.T) {
	wanted := map[string]bool{
		"/api/v2/session-moves":         false,
		"/api/v2/session-moves/consume": false,
		"/api/v2/session-moves/assign":  false,
	}
	for _, route := range (&server{}).routes() {
		if _, wantedRoute := wanted[route.Pattern]; wantedRoute && route.Method == http.MethodPost && route.Version == apiV2 {
			wanted[route.Pattern] = true
			if keyedMethod(route) {
				t.Errorf("POST %s would use the person-wide request key cache", route.Pattern)
			}
			if !route.NoSession {
				t.Errorf("POST %s would accept a session selector", route.Pattern)
			}
		}
	}
	for path, found := range wanted {
		if !found {
			t.Errorf("POST %s is not mounted", path)
		}
	}
}
