package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func refuseControllerWriter(_ *Server, w http.ResponseWriter, r *http.Request, rule routing.Caller) {
	message := ControllerPublicationRefusal
	if decoded, ok := DecodedV2(r); ok && decoded.BodyRead {
		if input, ok := decoded.Body.(ProjectControllerInput); ok && controllerClears(r, input) {
			message = "only this project's Legion daemon, with its own broker credential holding legion-status, or a person, with a credential holding the " +
				model.ScopePerson + " scope, can clear its controller"
		}
	}
	WriteError(w, r, CallerRuleRefusalCode(rule), message)
}
