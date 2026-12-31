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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

// ServedOperationPolicy is the policy of the operation named name, its method and its pattern, on a
// server with deps.
func ServedOperationPolicy(t *testing.T, deps core.Deps, name string) routing.Policy {
	t.Helper()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, func() { WaitBackgroundOf(t, served) })
	operation, held := api.ServerOperationsForTest(served)[name]
	if !held {
		t.Fatalf("the server holds no operation %s", name)
	}
	return operation.Policy()
}

// GoingRun is a run of alice's command bar on one server.
type GoingRun struct {
	listener *core.AgentListener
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
	return GoingRun{listener: listener, caller: core.GoingBarCaller(alice, true, "a-run")}
}

// Call is the answer to one call of the run: a read as its agent makes one, and a write as an
// approved row of its plan makes one.
func (run GoingRun) Call(ctx context.Context, method, path, body string) agentwire.CallAnswer {
	if method == http.MethodGet {
		return core.AgentListenerServeReadForTest(run.listener, ctx, run.caller, path)
	}
	call := goingplan.Call{Method: method, Path: path, Body: json.RawMessage(body)}
	answer, _, _ := api.AgentListenerSForTest(run.listener).ServeGoingWrite(ctx, run.caller, call, nil)
	return answer
}

// Paint is the body and the answer of an operation that PaintOperation declares.
type Paint struct {
	Colour string `json:"colour"`
}

// PaintInput is what the handler of such an operation reads.
type PaintInput = routing.In[struct{}, Paint]

// PaintOutput is what the handler of such an operation answers.
type PaintOutput struct {
	Status int
	Body   Paint
}

// PaintHandler is the handler of such an operation.
type PaintHandler = func(context.Context, *PaintInput) (*PaintOutput, error)

// Paints is a PaintHandler that answers 200 with no colour.
func Paints(context.Context, *PaintInput) (*PaintOutput, error) {
	return &PaintOutput{Status: http.StatusOK}, nil
}

// PaintOperation is an operation of module scratch that writes to the project its path names, with
// each field that change sets.
func PaintOperation(change func(*routing.Operation[PaintInput, PaintOutput])) routing.Operation[PaintInput, PaintOutput] {
	operation := routing.Operation[PaintInput, PaintOutput]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/projects/{key}/paints", Description: "Paint the project."},
		Policy: routing.Policy{
			Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath,
			Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		},
		Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: Paint{}},
		Answers: routing.AnswerSet{Status: http.StatusOK, Response: Paint{}},
	}
	if change != nil {
		change(&operation)
	}
	return routing.Declare(routing.NewSet("scratch", routing.Policy{}), operation)
}

// MovedGoingRoute is a route that ToolRow, a row of the going table, names by package api's own
// declaration, and the operation of module scratch that a test serves in the route's place.
type MovedGoingRoute struct {
	AtV1, AtV2, ToolRow string
	Binding             routing.Binding
}

// MovedGoingRoutes are the going table's routes that a test moves to module scratch.
func MovedGoingRoutes() []MovedGoingRoute {
	var moved []MovedGoingRoute
	for _, route := range []struct {
		path, row string
		policy    routing.Policy
	}{
		{"/issues/{key}/result-carries", "dispatch_result: its row 2", routing.Policy{ProjectOf: routing.ProjectPathIssue}},
		{"/artifacts/{id}/restores", "dispatch_artifact_restore: its row 1",
			routing.Policy{ProjectOf: routing.ProjectPathArtifact, IDs: &routing.IDRoute{Reason: "a document id"}}},
	} {
		moved = append(moved, MovedGoingRoute{
			AtV1: "POST /api/v1" + route.path, AtV2: "POST /api/v2" + route.path, ToolRow: route.row,
			Binding: routing.Bind(PaintOperation(func(operation *routing.Operation[PaintInput, PaintOutput]) {
				operation.Huma.Path = route.path
				operation.Policy = route.policy
				operation.Policy.Caller, operation.Policy.Sight = routing.Caller{Kind: routing.CallerSignedIn}, routing.SightPath
				operation.Policy.Scope = routing.ScopeProject
			}), Paints, routing.Hooks{
				Project: func(context.Context, routing.PathValues) (string, bool, error) { return "SEEN", false, nil },
			}),
		})
	}
	return moved
}

// NameOperationInGoingTable gives the reference of moved's operation, until t ends, to each row of
// the /api/v1 going table that names the row of package api it replaces, as the change that moves
// that route does. Every server of the process reads the table as it starts, so t runs beside no
// other test.
func NameOperationInGoingTable(t *testing.T, moved MovedGoingRoute) {
	t.Helper()
	var replaced core.RouteRef
	for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
		if route.Method+" "+route.Pattern == moved.AtV1 {
			replaced = route.Ref
		}
	}
	renamed := false
	for _, rows := range api.GoingToolRoutesForTest {
		for index := range rows {
			if rows[index].Route == replaced {
				rows[index].Route, renamed = core.OperationRouteRef(moved.Binding.Facts()), true
				testcleanup.Add(t, func() { rows[index].Route = replaced })
			}
		}
	}
	if !renamed {
		t.Fatalf("no row of the going table names %s", moved.AtV1)
	}
}

// MoveGoingRoutes names the operation of each of MovedGoingRoutes in the going table until t ends,
// and answers the operations' bindings and the rows that they replace.
func MoveGoingRoutes(t *testing.T) (bindings []routing.Binding, rows []string) {
	t.Helper()
	for _, moved := range MovedGoingRoutes() {
		NameOperationInGoingTable(t, moved)
		bindings, rows = append(bindings, moved.Binding), append(rows, moved.AtV1, moved.AtV2)
	}
	return bindings, rows
}
