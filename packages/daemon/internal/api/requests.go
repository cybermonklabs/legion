package api

import "reflect"

type AcceptedField struct {
	Route    string
	Field    string
	LeftAt   int
	Ignoring string
}

func AcceptedByName() []AcceptedField { return registry().acceptedByName }

var frozenAcceptedByName = []AcceptedField{
	{Route: "POST /legion/v1/handoff/complete", Field: "ready", LeftAt: stateMachineContract,
		Ignoring: "a plugin from 46 to 85 sends ready on every handoff_complete: false, its default, " +
			"meant what a completion means now, so it is read and ignored; true armed the daemon's merge of the pull request, " +
			"which no daemon at contract 86 or later makes, so true is refused (READY_RETIRED)"},
}

const childRouteRemovedContract = 205

func RemovedRoutes() map[string]int { return registry().removedRoutes }

var frozenRemovedRoutes = map[string]int{
	"POST /legion/v1/children/park": childRouteRemovedContract,
}

var requestDecoded func(pattern string, into reflect.Type)
