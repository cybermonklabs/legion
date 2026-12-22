package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/backlink-subscribe-hold",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: {issue} holds this process's next backlink_count subscription of the issue once it has joined the backlink count relay and before it reads the issue's generations and its reader's stored count for its first frame; 204 once armed, 409 PAUSE_ARMED while a hold of the issue is armed already. GET of the same path answers whether a subscription stands held there, and DELETE lets it go.",
	Handler:     (*server).holdBacklinkSubscribe,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusNoContent, Request: backlinkSubscribeHoldInput{}},
})

// backlinkSubscribeHoldInput is the body of POST /api/v1/_test/backlink-subscribe-hold and of POST
// /api/v2/_test/backlink-subscribe-hold.
type backlinkSubscribeHoldInput struct {
	Issue string `json:"issue" required:"true"`
}

// holdBacklinkSubscribe is POST /api/v1/_test/backlink-subscribe-hold: it arms the hold of this
// process's next backlink_count subscription of the issue (backlinkCountRelay.holdSubscribe), which
// waits once it has joined the relay, registered for every count stored from then on, and before it
// reads what its first frame carries, so a check can commit a count between the two. It answers
// 204 once the hold is armed, before any subscription reaches it: GET of the same path answers
// whether one stands there, and DELETE lets it go.
func (s *server) holdBacklinkSubscribe(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var input backlinkSubscribeHoldInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Issue == "" {
		writeError(w, r, apicode.InvalidJSON, "issue names the issue whose next backlink_count subscription the hook holds")
		return
	}
	if !s.backlinkRelay.holdSubscribe(input.Issue) {
		writeError(w, r, apicode.PauseArmed, "a hold of the next backlink_count subscription of "+input.Issue+
			" is armed already; DELETE /api/v1/_test/backlink-subscribe-hold?issue="+input.Issue+" lets it go")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
