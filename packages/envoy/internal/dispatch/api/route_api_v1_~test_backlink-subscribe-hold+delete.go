package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/_test/backlink-subscribe-hold",
	Auth:        authAny,
	Description: "Test hook: let go the backlink_count subscription of ?issue= that this process's hold stopped, which then reads and sends its first frame, and disarm the hold; 204 whether or not one was held.",
	Handler:     (*server).releaseBacklinkSubscribe,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Params: backlinkSubscribeHoldQuery{}},
})

// releaseBacklinkSubscribe is DELETE /api/v1/_test/backlink-subscribe-hold: the subscription of
// ?issue= that the hold POST of the same path armed stopped goes on to its reads and its first
// frame (backlinkCountRelay.releaseSubscribe), and a hold no subscription reached yet is disarmed.
func (s *server) releaseBacklinkSubscribe(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	issue := r.URL.Query().Get("issue")
	if issue == "" {
		writeError(w, r, apicode.InvalidQuery, "issue names the issue whose held backlink_count subscription the hook lets go")
		return
	}
	s.backlinkRelay.releaseSubscribe(issue)
	w.WriteHeader(http.StatusNoContent)
}
