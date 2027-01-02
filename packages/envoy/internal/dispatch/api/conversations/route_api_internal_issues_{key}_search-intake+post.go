package conversations

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/search-intake", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyInternal,
		Internal:   core.InternalAddress{Programs: []core.Program{core.WebPage}},
		Sight:      core.SightPathForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerReadsNewIssueSettings},
		Description: "Post the search capture's first issue message for automatic delivery to the named session. " +
			"The session must still be configured when Dispatch records the send. Dispatch does not send it if the " +
			"recipient holds a controller role when the relay is ready to send. A repeat under the same Idempotency-Key " +
			"answers the message as it stands.",
		Recovery: core.RecoverableWrite[core.MessageRecovery]{Write: (&Server{Server: s}).postSearchIntakeMessage, Replay: (&Server{Server: s}).replayIssueMessage}.On(s),
		Resource: "search-intake", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: searchIntakeMessageInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: issueMessageResponse{}, Advice: displaymodel.WriteAdvice{},
			Refusals: []core.RouteAnswer{
				{Status: http.StatusConflict, Body: core.ErrorBody{}},
				{Status: http.StatusServiceUnavailable, Body: core.ErrorBody{}},
			},
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI,
		Refusals: MessageWriteRefusals(documentkit.IssueMissingRefusal, core.OwnerBusyRefusal, RecoveryUnreadableRefusal,
			apicode.Refusal{Condition: apicode.SearchIntakeDestinationMoved, Code: apicode.PreconditionFailed},
			apicode.Refusal{Condition: apicode.SearchIntakeReaderUnavailable, Code: apicode.EnvoyUnavailable}),
	}
})

const searchIntakeChanged = "the search intake destination changed; no conversation was started"

type searchIntakeMessageInput struct {
	Body    string `json:"body" required:"true"`
	Session string `json:"session" required:"true"`
}

func (s *Server) postSearchIntakeMessage(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.MessageRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[searchIntakeMessageInput](r)
	if input.Session == "" || strings.TrimSpace(input.Session) != input.Session {
		core.WriteError(w, r, apicode.PreconditionFailed, searchIntakeChanged)
		return
	}
	s.postIssueMessage(w, r, actor, true, core.CreateMessageInput{
		Body: input.Body, Target: new("session:" + input.Session), Delivery: new("aside"), SearchIntake: true,
	}, recovery)
}
