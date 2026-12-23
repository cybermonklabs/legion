package api

import "time"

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
