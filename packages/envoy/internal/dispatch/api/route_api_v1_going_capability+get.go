package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/going/capability",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Whether this deployment has a text model configured, {model_configured}, and the card's answer apart, {answer: {configured, model}}, which names the model the command bar's model group asks so an operator compares deployments. can_change says whether this server plans the changes a going run asks for. can_answer says whether it answers the questions a going run asks, from the routes the person may read: both models are set and its answer code is mounted. No endpoint or credential can appear in it. Any caller Dispatch admits reads it, a pod's own agent token included.",
	Handler:     (*server).getGoingCapability,
	Successor:   successorIs(http.MethodGet, "/settings/text-model"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: goingCapability{}},
})
