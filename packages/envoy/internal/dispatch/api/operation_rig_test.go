package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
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

// Deps are the dependencies of the rig's server, for a server composed over its database.
func (r *OperationRig) Deps() Deps { return r.rig.deps }

// Request is one request of the rig's caller, with a proof of its own.
func (r *OperationRig) Request(t *testing.T, method, path string, body any) *http.Request {
	t.Helper()
	return r.caller.presenting(t, method, path, operationRigToken, body)
}

// ServedOperationPolicy is the policy of the operation named name, its method and its pattern, on a
// server with deps.
func ServedOperationPolicy(t *testing.T, deps Deps, name string) Policy {
	t.Helper()
	served := register(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, served.waitBackground)
	operation, held := served.operations[name]
	if !held {
		t.Fatalf("the server holds no operation %s", name)
	}
	return operation.policy()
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
	mux.ServeHTTP(response, r.Request(t, served.Method, path, body))
	return response
}
