package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// OperationRig sends requests through the layers of a composed operation, on a server with a
// database that holds the projects BRK and SEEN, which are public, and HIDDEN, which is private to
// a person who is not the caller, each with one issue.
type OperationRig struct {
	rig    *brokerTokenRig
	caller *brokerCaller
}

const operationRigToken = "a-session-of-brk"

// OperationRigSession is the one session that the credential of a rig's caller proves.
const OperationRigSession = brokerTestSession

// NewOperationRig is a rig whose caller is a session with a credential that names BRK.
func NewOperationRig(t *testing.T) *OperationRig {
	t.Helper()
	rig := newBrokerTokenRigOn(t, testServerOptions{})
	for _, key := range []string{brokerTestProject, "SEEN", "HIDDEN"} {
		seedExec(t, rig.database, "the project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'bob')`, key)
		seedExec(t, rig.database, "the issue of "+key, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1::text || '-1', $1::text, 1, 'One', 'todo', '{"kind":"user","id":"bob"}', 'U')`, key)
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

// GoingRun is a run of alice's command bar on one server.
type GoingRun struct {
	listener *AgentListener
	caller   resolvedCaller
}

// NewGoingRun is a run on the server of background.
func NewGoingRun(t *testing.T, background Background) GoingRun {
	t.Helper()
	listener, err := background.ListenAgent("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	alice := model.Actor{Kind: "user", ID: "alice", Credential: personCredential, Proven: true}
	return GoingRun{listener: listener, caller: goingBarCaller(alice, true, "a-run")}
}

// Call is the answer to one call of the run: a read as its agent makes one, and a write as an
// approved row of its plan makes one.
func (run GoingRun) Call(ctx context.Context, method, path, body string) agentwire.CallAnswer {
	if method == http.MethodGet {
		return run.listener.serveRead(ctx, run.caller, path)
	}
	call := goingplan.Call{Method: method, Path: path, Body: json.RawMessage(body)}
	return run.listener.s.serveGoingWrite(ctx, run.caller, call, nil)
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
