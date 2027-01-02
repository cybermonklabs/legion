//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// OperationRig sends requests through the layers of a composed operation, on a server with a
// database that holds the projects BRK and SEEN, which are public, and HIDDEN, which is private to
// a person who is not the caller, each with one issue.
type OperationRig struct {
	rig    *BrokerTokenRig
	caller *BrokerCaller
}

const operationRigToken = "a-session-of-brk"

// NewOperationRig is a rig whose caller is the session apitest.BrokerTestSession, with a credential
// that names BRK.
func NewOperationRig(t *testing.T) *OperationRig {
	t.Helper()
	rig := NewBrokerTokenRig(t)
	for _, key := range []string{apitest.BrokerTestProject, "SEEN", "HIDDEN"} {
		apitest.SeedExec(t, rig.Database, "the project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'bob')`, key)
		apitest.SeedExec(t, rig.Database, "the issue of "+key, `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ($1::text || '-1', $1::text, 1, 'One', 'todo', '{"kind":"user","id":"bob"}', 'U')`, key)
	}
	apitest.SeedExec(t, rig.Database, "HIDDEN made private", `update projects set visibility = 'private', owner = 'bob' where key = 'HIDDEN'`)
	caller := NewBrokerCaller(t)
	rig.Broker.Says(operationRigToken, apitest.LiveNamedToken(caller.Jkt))
	return &OperationRig{rig: rig, caller: caller}
}

// Deps are the dependencies of the rig's server, for a server composed over its database.
func (r *OperationRig) Deps() core.Deps { return r.rig.Deps }

// Request is one request of the rig's caller, with a proof of its own.
func (r *OperationRig) Request(t *testing.T, method, path string, body any) *http.Request {
	t.Helper()
	return r.caller.Presenting(t, method, path, operationRigToken, body)
}

// Send sends one request for path to route's layers, with handler in the place that the operation's
// handler has inside Huma.
func (r *OperationRig) Send(t *testing.T, route core.Route, handler http.HandlerFunc, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	served := route.Route
	served.Handler = handler
	mux := http.NewServeMux()
	mux.HandleFunc(served.Method+" "+served.Pattern, api.ServerRouteHandlerForTest(r.rig.Served, served))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, r.Request(t, served.Method, path, body))
	return response
}

// ServedOperationPolicy is the policy of the operation named name, its method and its pattern, on the
// server with deps.
func ServedOperationPolicy(t *testing.T, composition app.Composition, name string) routing.Policy {
	t.Helper()
	served := composition.MountForTest(http.NewServeMux(), t.Context())
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	operation, held := api.ServerOperationsForTest(served)[name]
	if !held {
		t.Fatalf("the server holds no operation %s", name)
	}
	return operation.Policy()
}

// GoingRun is a run of alice's command bar on one server.
type GoingRun struct {
	listener *going.AgentListener
	caller   core.ResolvedCaller
}

// NewGoingRun is a run on the server of background.
func NewGoingRun(t *testing.T, background api.Background) GoingRun {
	t.Helper()
	listener, err := background.ListenAgent("")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	alice := model.Actor{Kind: "user", ID: "alice", Credential: core.PersonCredentialForTest, Proven: true}
	return GoingRun{listener: listener, caller: going.GoingBarCaller(alice, true, "a-run")}
}

// Call is the answer to one call of the run: a read as its agent makes one, and a write as an
// approved row of its plan makes one, with the check of its approval, which stands, at its commit.
func (run GoingRun) Call(ctx context.Context, method, path, body string) agentwire.CallAnswer {
	if method == http.MethodGet {
		return going.AgentListenerServeReadForTest(run.listener, ctx, run.caller, path)
	}
	call := goingplan.Call{Method: method, Path: path, Body: json.RawMessage(body)}
	approvalStands := func(context.Context, pgx.Tx) error { return nil }
	answer, _, _ := going.ServeGoingWriteForTest(api.AgentListenerSForTest(run.listener).Server, ctx, run.caller, call, nil, approvalStands)
	return answer
}

// Paint is the body and the answer of an operation that PaintOperation declares.
type Paint struct {
	Colour string `json:"colour"`
}

// PaintInput is what the handler of such an operation reads.
type PaintInput struct {
	Key  string `path:"key"`
	Body Paint
}

// PaintByID is the input of an operation that reads the path's id alone.
type PaintByID struct {
	ID string `path:"id"`
}

// PaintOutput is what the handler of such an operation answers.
type PaintOutput struct {
	Status int
	Body   Paint
}

// PaintHandler is the handler of such an operation.
type PaintHandler = func(context.Context, *PaintInput) (*PaintOutput, error)

// Paints answers 200 with no colour.
func Paints[I any](context.Context, *I) (*PaintOutput, error) {
	return &PaintOutput{Status: http.StatusOK}, nil
}

// PaintOperation is an operation of module scratch that writes to the project its path names, with
// each field that change sets.
func PaintOperation(change func(*routing.Operation[PaintInput, PaintOutput])) routing.Operation[PaintInput, PaintOutput] {
	return PaintOperationOf(change)
}

// PaintOperationOf is PaintOperation for the input I, whose path change sets.
func PaintOperationOf[I any](change func(*routing.Operation[I, PaintOutput])) routing.Operation[I, PaintOutput] {
	operation := routing.Operation[I, PaintOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/paints", Description: "Paint the project."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		},
	}
	if change != nil {
		change(&operation)
	}
	return routing.Declare(routing.NewSet("scratch", routing.Policy{}), operation)
}

// MovedGoingRoutes are operations of module scratch that serve two routes which the going table
// names, each with the Going declaration of the row of package api that it replaces, and those rows.
func MovedGoingRoutes() (bindings []routing.Binding, rows []string) {
	hooks := routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) { return "SEEN", false, nil },
	}
	const carries, restores = "/issues/{key}/result-carries", "/artifacts/{id}/restores"
	rowsAt := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		rowsAt[route.Method+" "+route.Pattern] = route
	}
	bindings = []routing.Binding{
		routing.Bind(PaintOperation(func(operation *routing.Operation[PaintInput, PaintOutput]) {
			operation.Huma.Path, operation.Policy.ProjectOf = carries, routing.ProjectPathIssue
			operation.Policy.Going = rowsAt[http.MethodPost+" /api/v2"+carries].Going
		}), Paints, hooks),
		routing.Bind(PaintOperationOf(func(operation *routing.Operation[PaintByID, PaintOutput]) {
			operation.Huma.Path, operation.Policy.ProjectOf = restores, routing.ProjectPathArtifact
			operation.Policy.IDs = &routing.IDRoute{Reason: "a document id"}
			operation.Policy.Going = rowsAt[http.MethodPost+" /api/v2"+restores].Going
		}), Paints, hooks),
	}
	for _, path := range []string{carries, restores} {
		rows = append(rows, "POST /api/v1"+path, "POST /api/v2"+path)
	}
	return bindings, rows
}
