package api

import "reflect"

type AcceptedField struct {
	Route    string
	Field    string
	LeftAt   int
	Ignoring string
}

func AcceptedByName() []AcceptedField { return registry().acceptedByName }

var frozenAcceptedByName []AcceptedField

const childRouteRemovedContract = 205

func RemovedRoutes() map[string]int { return registry().removedRoutes }

var frozenRemovedRoutes = map[string]int{
	"POST /legion/v1/children/park": childRouteRemovedContract,
}

var requestDecoded func(pattern string, into reflect.Type)
