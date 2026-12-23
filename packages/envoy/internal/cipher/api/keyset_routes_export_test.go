package api

import "time"

// The class of a KeySetRoutes row, which names the authentication of routes() that serves it.
const (
	KeySetAccount      = "account"       // accountAuth and introspectorAuth
	KeySetService      = "service"       // serviceAuth
	KeySetEdgeListener = "edge listener" // edgeListenerAuth
	KeySetOperator     = "operator"      // operatorAuth
	KeySetHoldRead     = "hold read"
)

// keySetClasses is each authentication of routes() whose caller's bearer token is checked against
// an issuer's key set, by its KeySetRoutes class.
var keySetClasses = map[routeAuth]string{
	authAccount:      KeySetAccount,
	authService:      KeySetService,
	authEdgeListener: KeySetEdgeListener,
	authOperator:     KeySetOperator,
	authHoldRead:     KeySetHoldRead,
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
