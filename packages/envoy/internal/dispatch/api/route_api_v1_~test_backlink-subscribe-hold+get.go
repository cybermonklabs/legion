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

// backlinkSubscribeHoldQuery is the query of GET and DELETE /api/v1/_test/backlink-subscribe-hold
// and of GET and DELETE /api/v2/_test/backlink-subscribe-hold.
type backlinkSubscribeHoldQuery struct {
	// Issue is the key of the issue whose subscription the hold stops.
	Issue string `query:"issue"`
}

// backlinkSubscribeHoldState is the body GET /api/v1/_test/backlink-subscribe-hold answers.
type backlinkSubscribeHoldState struct {
	Held bool `json:"held"`
}

// backlinkSubscribeHeld is GET /api/v1/_test/backlink-subscribe-hold: whether a backlink_count
// subscription of ?issue= waits at the hold POST of the same path armed on this process now
// (backlinkCountRelay.subscribeHeld), which a check polls before it commits the count the held
// subscription's first frame must carry. A subscription that ended while it stood there stands
// there no more.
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

// subscribeHoldIssue is the ?issue= GET and DELETE of /api/v1/_test/backlink-subscribe-hold read,
// or false once it has answered 400 INVALID_QUERY for none: what names what the hook does with the
// held subscription, for that refusal.
func subscribeHoldIssue(w http.ResponseWriter, r *http.Request, what string) (string, bool) {
	issue := r.URL.Query().Get("issue")
	if issue == "" {
		writeError(w, r, apicode.InvalidQuery, "issue names the issue whose held backlink_count subscription the hook "+what)
		return "", false
	}
	return issue, true
}
