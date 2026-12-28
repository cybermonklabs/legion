package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// OperationRig sends requests through the layers of a composed operation, on a server with a
// database that holds the projects BRK and SEEN, which are public, and HIDDEN, which is private to
// a person who is not the caller.
type OperationRig struct {
	rig    *brokerTokenRig
	caller *brokerCaller
}

const operationRigToken = "a-session-of-brk"

// NewOperationRig is a rig whose caller is a session with a credential that names BRK.
func NewOperationRig(t *testing.T) *OperationRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	for _, key := range []string{brokerTestProject, "SEEN", "HIDDEN"} {
		seedExec(t, rig.database, "the project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'bob')`, key)
	}
	seedExec(t, rig.database, "HIDDEN made private", `update projects set visibility = 'private', owner = 'bob' where key = 'HIDDEN'`)
	caller := newBrokerCaller(t)
	rig.broker.Says(operationRigToken, liveNamedToken(caller.jkt))
	return &OperationRig{rig: rig, caller: caller}
}

// Send sends one request for path to route's layers, with handler in the place that the operation's
// handler has inside Huma.
func (r *OperationRig) Send(t *testing.T, route Route, handler http.HandlerFunc, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	served := route.route
	served.Handler = handler
	mux := http.NewServeMux()
	mux.HandleFunc(served.Method+" "+served.Pattern, r.rig.served.routeHandler(served))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, r.caller.presenting(t, served.Method, path, operationRigToken, body))
	return response
}
