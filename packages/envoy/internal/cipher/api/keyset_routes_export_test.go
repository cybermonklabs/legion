package api

import (
	"strings"
	"time"
)

const (
	KeySetAccount      = "account"
	KeySetService      = "service"
	KeySetEdgeListener = "edge listener"
	KeySetOperator     = "operator"
	KeySetHoldRead     = "hold read"
)

var keySetClasses = map[routeAuth]string{
	authAccount:      KeySetAccount,
	authService:      KeySetService,
	authEdgeListener: KeySetEdgeListener,
	authOperator:     KeySetOperator,
	authHoldRead:     KeySetHoldRead,
}

type KeySetRoute struct {
	Method, Pattern, Class string
	Bound                  time.Duration
}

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
