package issues

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type gitHubUnsubscribeInput struct {
	Topics []string `json:"topics" nullable:"false" required:"true" minItems:"1" maxItems:"500"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	server := &Server{Server: s}
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/subscribers/{session_id}/github-unsubscribe", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Ask the named session's program to stop following the GitHub pull request topics in topics. " +
			"The caller must see the issue and session. The same person credential restrictions apply as for deleting an issue subscriber: " +
			"an agent credential acting for a person gets 403 ACTOR_SESSION_MISMATCH for a Legion daemon's session, and for a session Envoy knows that another person proved. " +
			"Missing, null or empty topics, or a topic that does not name a single GitHub pull request, gives 400 INVALID_BODY. " +
			"A list of more than 500 topics or a topic past Envoy's subject size limit gives 400 CAP_EXCEEDED. " +
			"A session Envoy does not know or the caller cannot see gives 404 SUBSCRIBER_NOT_FOUND. " +
			"An unsuccessful listener lookup gives 503 ENVOY_UNAVAILABLE or ENVOY_REFILLING. " +
			"Dispatch appends subscription.remove_requested on the issue for every distinct topic named and answers 202 with those topics and write_recipients. " +
			"It asks Envoy to remove the topics from the listener's interests. The request stays open until the session's program reports it. " +
			"A repeat with the same key checks access and asks Envoy about the session again; when both pass, it returns the original request and, while the request is open, retries listener removal only if Envoy says that the session last registered more than one minute before the request.",
		Recovery: core.RecoverableWrite[core.GitHubUnsubscribeRecovery]{
			Write: server.unsubscribeGitHubTopicsV2, Replay: server.recoverGitHubUnsubscribeV2,
		}.On(s),
		AuthorizeStoredSuccess: server.authorizeStoredGitHubUnsubscribe,
		Resource:               "github-unsubscribe", Kind: routing.KindSingleton, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: gitHubUnsubscribeInput{}},
		Shape: core.RouteShape{Status: http.StatusAccepted, Response: conversationkit.GitHubUnsubscribeAnswer{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, SessionPath: "session_id",
		NoCommand: "A person calls this endpoint from a cleanup script.",
		Refusals: core.EnvoyListenerRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.ActingSessionMismatchRefusal,
			apicode.Refusal{Condition: apicode.BodyMemberInvalid, Code: apicode.InvalidBody},
			core.ValuePastBoundRefusal,
			apicode.Refusal{Condition: apicode.SessionNotSubscribed, Code: apicode.SubscriberNotFound},
			apicode.Refusal{Condition: apicode.UnsubscribeFromEarlierPage, Code: apicode.EarlierPageRefused},
		),
	}
})

func (s *Server) unsubscribeGitHubTopicsV2(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.GitHubUnsubscribeRecovery]) {
	topics, err := conversationkit.ParseGitHubPullRequestTopics(core.V2Body[gitHubUnsubscribeInput](r).Topics)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	conversationkit.Of(s.Server).UnsubscribeGitHubTopics(w, r, topics, recovery)
}

func (s *Server) recoverGitHubUnsubscribeV2(w http.ResponseWriter, r *http.Request, point core.GitHubUnsubscribeRecovery, _ []byte) {
	if answer, ok := conversationkit.Of(s.Server).RecoverGitHubUnsubscribe(w, r, point.EventID); ok {
		routing.WriteJSON(w, http.StatusAccepted, answer)
	}
}

func (s *Server) authorizeStoredGitHubUnsubscribe(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	var answer struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	if err := json.Unmarshal(stored, &answer); err != nil || len(answer.Recipients.EventIDs) != 1 || answer.Recipients.EventIDs[0] <= 0 {
		s.WriteHandlerError(w, r, errors.New("the stored GitHub unsubscribe answer does not identify its event"))
		return nil, false
	}
	_, ok := conversationkit.Of(s.Server).RecoverGitHubUnsubscribe(w, r, answer.Recipients.EventIDs[0])
	return stored, ok
}
