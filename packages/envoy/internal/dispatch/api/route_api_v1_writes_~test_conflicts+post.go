package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/writes/_test/conflicts",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightDeployment,
	Description: "Test hook: {method, path, sqlstate, attempts, place, transaction, statement} has Postgres refuse a run of that method and path with sqlstate 40001 or 40P01. " +
		"attempts is 1, 2, 3 or \"every\". place is before_first_write or commit, of the run's transaction-th transaction that writes (the first without one), or before_statement, in place of the first statement that holds the fragment statement. " +
		"Answers 201 with the id that disarms it.",
	Handler:    (*server).armWriteConflict,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusCreated, Response: writeConflictArmed{}, Request: writeConflictInput{}},
})
