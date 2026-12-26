package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/search-intake", Auth: authAny, Sight: sightPath,
	Description: "Post the search capture's first issue message for automatic delivery to the named session. The session must still be configured for search intake. Dispatch does not send it if the recipient holds a controller role when the relay is ready to send.",
	Handler:     (*server).postSearchIntakeMessage, WriteClass: scopeProject,
	Shape: routeShape{Status: http.StatusCreated, Request: searchIntakeMessageInput{}, Response: issueMessageResponse{}, Advice: writeAdvice{}},
})

type searchIntakeMessageInput struct {
	Body    string `json:"body" required:"true"`
	Session string `json:"session" required:"true"`
}

func (s *server) postSearchIntakeMessage(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input searchIntakeMessageInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	configured, err := s.configuredNewIssue(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Session == "" || input.Session != configured.Session {
		writeError(w, r, apicode.PreconditionFailed, "the search intake destination changed; no conversation was started")
		return
	}
	s.postIssueMessage(w, r, actor, true, createMessageInput{
		Body: input.Body, Target: new("session:" + input.Session), Delivery: new("aside"), searchIntake: true,
	})
}
