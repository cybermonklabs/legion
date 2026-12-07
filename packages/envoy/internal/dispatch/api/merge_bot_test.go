package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestTheMergeBotReadsAnswerNotBuiltToEveryCaller: GET /api/v2/merge-bot/groups and GET
// /api/v2/merge-bot/shadow, declared and not built yet, answer an authenticated caller 501
// NOT_BUILT and a caller with no identity 401 NO_IDENTITY, and /api/v1 serves neither. A row left
// undeclared answers each request 404 NO_ROUTE and fails the first assertion; a handler that skips
// the identity check answers the second request 501 and fails the second; a row served in both
// versions answers the /api/v1 request 501 and fails the third.
func TestTheMergeBotReadsAnswerNotBuiltToEveryCaller(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, path := range []string{"/api/v2/merge-bot/groups", "/api/v2/merge-bot/shadow"} {
		target := path + "?repo=cybermonklabs/legion&day=2026-12-07"
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusNotImplemented, "NOT_BUILT")
		assertRankRouteRefusal(t, dispatchRequest(t, handler, http.MethodGet, target, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
		if v1 := dispatchRequest(t, handler, http.MethodGet, strings.Replace(target, "/api/v2/", "/api/v1/", 1), nil, "alice"); v1.Code != http.StatusNotFound {
			t.Errorf("GET %s at /api/v1 = %d %s; want 404, a row /api/v2 alone serves", path, v1.Code, v1.Body.String())
		}
	}
}
