//go:build testhooks

package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/writes/_test/conflicts",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightDeployment,
	Description: "Test hook: {method, path, sqlstate, attempts, place, transaction, statement} has Postgres refuse a run of that method and path with sqlstate 40001 or 40P01. " +
		"attempts is 1, 2, 3 or \"every\". place is before_first_write or commit, of the run's transaction-th transaction that writes (the first without one), or before_statement, in place of the first statement that holds the fragment statement. " +
		"Answers 201 with the id that disarms it.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: s}).armWriteConflict(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeDeployment,
	Shape:      core.RouteShape{Status: http.StatusCreated, Response: writeConflictArmed{}, Request: writeConflictInput{}},
})
