package issues

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type gitHubUnsubscribeInput struct {
	Topics []string `json:"topics" nullable:"false" required:"true" minItems:"1"`
}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/subscribers/{session_id}/github-unsubscribe", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Ask the named session's program to stop following the GitHub pull request topics in topics. " +
			"The caller must see the issue and session. The same person credential restrictions apply as for deleting an issue subscriber. " +
			"An empty list or a topic that does not name a GitHub pull request gives 400 INVALID_BODY. " +
			"Dispatch reads the session's listener interests using a concrete subject for each requested topic and records only topics listed by exact name. " +
			"With no exact topic it answers 404 SUBSCRIBER_NOT_FOUND. If the listener read fails it answers 503 ENVOY_UNAVAILABLE. " +
			"Dispatch appends subscription.remove_requested on the issue and answers 202 with the recorded topics and write_recipients. " +
			"It asks Envoy to remove the recorded topics from the listener's interests. The request stays open until the session's program reports it. " +
			"A repeat with the same key can retry a failed listener removal while the request is open.",
		Handler:                (&Server{Server: s}).unsubscribeGitHubTopicsV2,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeGitHubUnsubscribeReplay,
		Resource:               "github-unsubscribe", Kind: routing.KindSingleton, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: gitHubUnsubscribeInput{}},
		Shape: core.RouteShape{Status: http.StatusAccepted, Response: conversationkit.GitHubUnsubscribeAnswer{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue, SessionPath: "session_id",
		NoCommand: "program-only:github-unsubscribe",
		Refusals: core.UnsubscribeRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, core.ActingSessionMismatchRefusal,
			apicode.Refusal{Condition: apicode.BodyMemberInvalid, Code: apicode.InvalidBody},
		),
	}
})

func (s *Server) unsubscribeGitHubTopicsV2(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	actor, ok := s.gitHubUnsubscribeRemover(w, r, key)
	if !ok {
		return
	}
	topics, err := conversationkit.ParseGitHubPullRequestTopics(core.V2Body[gitHubUnsubscribeInput](r).Topics)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	conversationkit.Of(s.Server).UnsubscribeTopics(w, r, actor, core.IssueOwner(key), topics)
}

func (s *Server) gitHubUnsubscribeRemover(w http.ResponseWriter, r *http.Request, key string) (model.Actor, bool) {
	if _, ok := s.RequireSeenIssue(w, r, key); !ok {
		return model.Actor{}, false
	}
	return conversationkit.Of(s.Server).SubscriptionRemover(w, r, nil)
}

func (s *Server) authorizeGitHubUnsubscribeReplay(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	ctx, err := s.CallerAfterWait(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	r = r.WithContext(ctx)
	key, sessionID := r.PathValue("key"), r.PathValue("session_id")
	actor, ok := s.gitHubUnsubscribeRemover(w, r, key)
	if !ok {
		return nil, false
	}
	subscribers := conversationkit.Of(s.Server)
	after, err := subscribers.SeenSubscriber(ctx, w, sessionID)
	if err != nil {
		s.WriteEnvoyError(w, r, err)
		return nil, false
	}
	if after != ctx {
		r = r.WithContext(after)
		if _, ok := s.RequireSeenIssue(w, r, key); !ok {
			return nil, false
		}
	}
	var answer struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}
	if json.Unmarshal(stored, &answer) == nil {
		if ids := answer.Recipients.EventIDs; len(ids) == 1 && ids[0] > 0 {
			subscribers.RetryUnsubscribeTopics(core.OutlivingTheClient(r), actor, core.IssueOwner(key), ids[0], sessionID)
		}
	}
	return stored, true
}
