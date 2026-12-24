package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/_test/backlink-subscribe-hold",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: whether a backlink_count subscription of ?issue= stands at this process's hold now, joined to the relay and before its reads: {held: true|false}.",
	Handler:     (*server).backlinkSubscribeHeld,
	TestHook:    true,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: backlinkSubscribeHoldState{}, Params: backlinkSubscribeHoldQuery{},
	},
})

type backlinkSubscribeHoldQuery struct {
	// Issue is the key of the issue whose subscription the hold stops.
	Issue string `query:"issue"`
}

type backlinkSubscribeHoldState struct {
	Held bool `json:"held"`
}

func (s *server) backlinkSubscribeHeld(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	issue, ok := subscribeHoldIssue(w, r, "reads")
	if !ok {
		return
	}
	WriteJSON(w, http.StatusOK, backlinkSubscribeHoldState{Held: s.backlinkRelay.subscribeHeld(issue)})
}

func subscribeHoldIssue(w http.ResponseWriter, r *http.Request, what string) (string, bool) {
	issue := r.URL.Query().Get("issue")
	if issue == "" {
		writeError(w, r, apicode.InvalidQuery, "issue names the issue whose held backlink_count subscription the hook "+what)
		return "", false
	}
	return issue, true
}
