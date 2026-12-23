// keyset_routes_export_test.go hands this package's external tests the rows of the broker's route
// table whose caller presents an identity token the broker checks against an issuer's key set, so
// a test that calls each such route reads them from routes() and calls a route added later to one
// of those classes too.
package api

import (
	"strings"
	"time"
)

// The class of a KeySetRoutes row, which names the authentication of routes() that serves it.
const (
	KeySetAccount      = "account"       // accountAuth and introspectorAuth
	KeySetService      = "service"       // serviceAuth
	KeySetEdgeListener = "edge listener" // edgeListenerAuth
	KeySetOperator     = "operator"      // operatorAuth
)

// keySetClasses is each authentication of routes() whose caller's bearer token is checked against
// an issuer's key set, by its KeySetRoutes class.
var keySetClasses = map[routeAuth]string{
	authAccount:      KeySetAccount,
	authService:      KeySetService,
	authEdgeListener: KeySetEdgeListener,
	authOperator:     KeySetOperator,
}

// KeySetRoute is one row of routes() whose caller's bearer token the broker checks against an
// issuer's key set: its method, its pattern, its class (KeySetAccount, KeySetService,
// KeySetEdgeListener or KeySetOperator) and its bound (routeHandler.bound), zero for a row that
// runs under wire.RequestDeadline alone.
type KeySetRoute struct {
	Method, Pattern, Class string
	Bound                  time.Duration
}

// KeySetRoutes is every row of routes() that accountAuth, introspectorAuth, serviceAuth,
// edgeListenerAuth or operatorAuth serves, in the table's order.
func KeySetRoutes() []KeySetRoute {
	var rows []KeySetRoute
	for _, route := range routes() {
		if class, ok := keySetClasses[route.Handler.auth]; ok {
			rows = append(rows, KeySetRoute{Method: route.Method, Pattern: route.Pattern, Class: class, Bound: route.Handler.bound})
		}
	}
	return rows
}

// BucketIsolationRoutes is the registered account, service, operator, edge-listener and
// approval-page traffic. Public sign-in routes are included because their handlers spend the
// account bucket without an authentication adapter. The stylesheet spends no such bucket.
func BucketIsolationRoutes() []KeySetRoute {
	rows := KeySetRoutes()
	for _, route := range routes() {
		if route.Handler.auth == authSignIn || route.Handler.auth == authNone && strings.HasPrefix(route.Pattern, signInRoutes) {
			rows = append(rows, KeySetRoute{Method: route.Method, Pattern: route.Pattern})
		}
	}
	return rows
}
