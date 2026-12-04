//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/reset",
	Auth:        authAny,
	Description: "Test hook: {logins?} empties the database back to what the migrations, the servers' boot and the harness's people leave: every table but the boot's and the migrations' kept rows is emptied and its sequences restarted, the block schema and the rows a test dirtied are put back, and each login (alice and bob when none is named) is a person with a session at generation 0.",
	Handler:     (*server).resetTestDatabase,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}, Request: testResetInput{}},
})
