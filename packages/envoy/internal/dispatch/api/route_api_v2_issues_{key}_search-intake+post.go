package api

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/search-intake", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Post the search capture's first issue message for automatic delivery to the named session. " +
			"The session must still be configured when Dispatch records the send. Dispatch does not send it if the " +
			"recipient holds a controller role when the relay is ready to send. A repeat under the same Idempotency-Key " +
			"answers the message as it stands.",
		Handler:  s.postSearchIntakeMessage,
		Resource: "search-intake", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: searchIntakeMessageInput{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: issueMessageResponse{}, Advice: writeAdvice{},
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: errorBody{}},
				{Status: http.StatusServiceUnavailable, Body: errorBody{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathIssue, OAuthScopes: v2PersonScope,
		Replay: replayRecovered(s, s.replayIssueMessage),
		Refusals: messageWriteRefusals(issueMissingRefusal,
			apicode.Refusal{Condition: apicode.SearchIntakeDestinationMoved, Code: apicode.PreconditionFailed},
			apicode.Refusal{Condition: apicode.SearchIntakeReaderUnavailable, Code: apicode.EnvoyUnavailable}),
	}
})

const searchIntakeChanged = "the search intake destination changed; no conversation was started"

type searchIntakeMessageInput struct {
	Body    string `json:"body" required:"true"`
	Session string `json:"session" required:"true"`
}

func (s *server) postSearchIntakeMessage(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	if !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := v2Body[searchIntakeMessageInput](r)
	if input.Session == "" || strings.TrimSpace(input.Session) != input.Session {
		writeError(w, r, apicode.PreconditionFailed, searchIntakeChanged)
		return
	}
	s.postIssueMessage(w, r, actor, true, createMessageInput{
		Body: input.Body, Target: new("session:" + input.Session), Delivery: new("aside"), searchIntake: true,
	})
}
