//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (tour *RouteTour) ResolvedComment(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.Comment(t, issue)
	if resolved := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/comments/"+id+"/resolve", nil, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve comment: %d %s", resolved.Code, resolved.Body.String())
	}
	return id
}

func (tour *RouteTour) Suggestion(t *testing.T, issue apitest.TourIssue, anchored bool) string {
	t.Helper()
	input := map[string]any{"body": "Say it plainer.", "suggestion": map[string]any{"replace_with": "A paragraph"}}
	if anchored {
		input["anchor"] = map[string]any{"artifact": "spec", "quote": "A passage"}
	}
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", input, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create suggestion: %d %s", created.Code, created.Body.String())
	}
	AwaitSettled(t, tour.Database, issue.Document)
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) MentionedComment(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Can the tour ship?", "mentions": []map[string]any{{"target": "session:" + apitest.TourRecipient}}, "delivery": "btw",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create mentioned comment: %d %s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
	SettledCommentDeliveries(t, tour.Database, id)
	return id
}

func (tour *RouteTour) AnsweredMessage(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.TargetedMessage(t, issue)
	SettledMessageDelivery(t, tour.Database, id, 1)
	if replied := apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/messages/"+id+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "attempt": 1, "body": "Green.",
	}); replied.Code != http.StatusCreated {
		t.Fatalf("reply to message: %d %s", replied.Code, replied.Body.String())
	}
	return id
}

func (tour *RouteTour) DirectMessage(t *testing.T) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/agents/"+apitest.TourRecipient+"/messages", map[string]any{
		"body": "Where does the tour go next?", "delivery": "aside",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("send direct message: %d %s", created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[model.Message](t, created).ID
	return id
}

func (tour *RouteTour) Broadcast(t *testing.T) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": "The tour is passing through.", "delivery": "btw", "session_ids": []string{apitest.TourRecipient},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("send broadcast: %d %s", created.Code, created.Body.String())
	}
	AwaitBackgroundWrites(t, tour.Served)
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) Handoff(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	created := apitest.SessionRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/handoffs/plan", map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.TourRecipient}, "body": `{"plan":"the tour"}`,
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("record handoff: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) EditedComment(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.Comment(t, issue)
	if edited := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/comments/"+id,
		map[string]any{"body": "A toured comment, corrected."}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit comment: %d %s", edited.Code, edited.Body.String())
	}
	return id
}

func (tour *RouteTour) EditedMessage(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.TargetedMessage(t, issue)
	if edited := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/messages/"+id,
		map[string]any{"body": "Is the tour green yet?"}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit message: %d %s", edited.Code, edited.Body.String())
	}
	return id
}
