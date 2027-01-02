//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// AgentSettingStep names the tour's step of PATCH /api/v2/agents/{session_id} in which a person
// changes a setting, apart from the step in which a session reports its held messages.
const AgentSettingStep = "a person's change of the model"

func init() { addTourSteps("threads", threadsTourSteps) }

func threadsTourSteps() []TourStep {
	alice := TourPerson("alice")
	recipient := TourBearer("agent-token")
	asRecipient := map[string]any{"kind": "session", "id": apitest.TourRecipient}
	commentMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.CommentNotFound}}
	messageMissing := []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound}}
	issueMissing := []TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	on := func(param string, object func(*testing.T, *RouteTour) string, query url.Values, body any, as TourCaller) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{param: object(t, tour)}, Query: query, Body: body, As: as}
		}
	}
	comment := func(t *testing.T, tour *RouteTour) string { return tour.Comment(t, tour.CommentIssue(t)) }
	mentioned := func(t *testing.T, tour *RouteTour) string { return tour.MentionedComment(t, tour.CommentIssue(t)) }
	targeted := func(t *testing.T, tour *RouteTour) string { return tour.TargetedMessage(t, tour.Issue(t)) }
	directPost := func(t *testing.T, tour *RouteTour) string {
		return writtenPostID(t, "the tour's direct post", apitest.DispatchRequest(t, tour.Handler, http.MethodPost,
			"/api/v2/agents/"+apitest.TourRecipient+"/comments", map[string]any{"body": "A direct post the tour answers.", "delivery": "btw"}, "alice"),
			http.StatusCreated)
	}
	issueKey := func(t *testing.T, tour *RouteTour) string { return tour.Issue(t).Key }
	threadFollower := func(session func() string) func(*testing.T, *RouteTour) TourRequest {
		return func(t *testing.T, tour *RouteTour) TourRequest {
			return TourRequest{Path: map[string]string{"id": comment(t, tour), "session_id": session()}, As: alice}
		}
	}
	commentState := func(name string, object func(*testing.T, *RouteTour) string, body map[string]any) TourStep {
		return TourStep{
			Method: http.MethodPut, Pattern: "/comments/{id}/state", Name: name, Status: http.StatusOK,
			Setup: on("id", object, nil, body, alice), Missing: commentMissing,
		}
	}
	return []TourStep{
		{
			Method: http.MethodGet, Pattern: "/comments/{id}", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}", Name: "with its blocks", Status: http.StatusOK,
			Setup: on("id", comment, url.Values{"include": {"blocks"}}, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/comments/{id}", Status: http.StatusOK,
			Setup: on("id", comment, nil, map[string]any{"body": "A toured comment, edited."}, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/comments/{id}", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/corrections", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *RouteTour) string { return tour.editedComment(t, tour.CommentIssue(t)) }, nil, nil, alice),
			Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/corrections", Name: "a deleted comment's, from an after", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				id := tour.editedComment(t, tour.CommentIssue(t))
				if deleted := apitest.DispatchRequest(t, tour.Handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice"); deleted.Code != http.StatusOK {
					t.Fatalf("delete comment: %d %s", deleted.Code, deleted.Body.String())
				}
				after := apitest.DriveClock(-time.Hour, time.RFC3339Nano) + ",1"
				return TourRequest{Path: map[string]string{"id": id}, Query: url.Values{"after": {after}, "limit": {"1"}}, As: alice}
			},
			Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/body", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/followers", Status: http.StatusOK,
			Setup: on("id", comment, nil, nil, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/followers/{session_id}", Status: http.StatusOK,
			Setup:   threadFollower(func() string { return "session-tour-follower-" + uuid.NewString()[:8] }),
			Missing: commentMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/comments/{id}/followers/{session_id}", Status: http.StatusNoContent,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				request := threadFollower(func() string { return apitest.TourSession })(t, tour)
				apitest.WantStatus(t, "follow the thread that the step leaves", apitest.DispatchRequest(t, tour.Handler, http.MethodPut,
					"/api/v2/comments/"+request.Path["id"]+"/followers/"+request.Path["session_id"], nil, "alice"), http.StatusOK)
				return request
			},
			Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/body", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				id := comment(t, tour)
				_, etag := CommentBodyRead(t, tour.Handler, id)
				return TourRequest{
					Path: map[string]string{"id": id}, Body: map[string]any{"body": "A toured comment, saved over the body it read."},
					As: alice, Header: http.Header{"If-Match": {etag}},
				}
			},
			Missing: commentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/comments/{id}/deliveries", Status: http.StatusCreated,
			Setup: on("id", mentioned, nil, map[string]any{"delivery": "btw"}, alice), Missing: commentMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/comments/{id}/replies", Status: http.StatusCreated,
			Setup: on("id", mentioned, nil, map[string]any{
				"actor": asRecipient, "attempt": 1, "body": "The tour can ship.",
			}, recipient),
			Missing: commentMissing,
		},
		commentState("resolved", comment, map[string]any{"state": "resolved"}),
		commentState("open", func(t *testing.T, tour *RouteTour) string { return tour.ResolvedComment(t, tour.CommentIssue(t)) },
			map[string]any{"state": "open"}),
		commentState("accepted", func(t *testing.T, tour *RouteTour) string { return tour.Suggestion(t, tour.Issue(t), true) },
			map[string]any{"state": "accepted"}),
		commentState("rejected", func(t *testing.T, tour *RouteTour) string { return tour.Suggestion(t, tour.Issue(t), false) },
			map[string]any{"state": "rejected"}),
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Comment(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comments", Name: "one document's, a page of one", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Suggestion(t, issue, true)
				return TourRequest{
					Path: map[string]string{"key": issue.Key}, Query: url.Values{"artifact": {issue.Document}, "limit": {"1"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comment-threads", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Comment(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comment-threads", Name: "one document's that a person is in, in a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Suggestion(t, issue, true)
				return TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{
					"artifact": {issue.Document}, "person": {"in"}, "author": {"alice"},
					"after": {"2025-01-01T00:00:00.000000Z," + uuid.NewString()}, "before": {"2999-01-01T00:00:00.000000Z," + uuid.NewString()},
				}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/comments", Status: http.StatusCreated,
			Setup: on("key", issueKey, nil, map[string]any{"body": "A comment the tour leaves on an issue."}, alice), Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}", Status: http.StatusOK,
			Setup: on("id", targeted, nil, nil, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/messages/{id}", Status: http.StatusOK,
			Setup: on("id", targeted, nil, map[string]any{"body": "Is the tour green yet?"}, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodDelete, Pattern: "/messages/{id}", Status: http.StatusOK,
			Setup: on("id", targeted, nil, nil, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}/corrections", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *RouteTour) string { return tour.editedMessage(t, tour.Issue(t)) }, nil, nil, alice),
			Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}", Name: "a direct conversation read as its session, with the blocks",
			Status: http.StatusOK, Unowned: true,
			Setup: on("id", func(t *testing.T, tour *RouteTour) string { return tour.DirectMessage(t) },
				url.Values{"session": {apitest.TourRecipient}, "include": {"blocks"}}, nil, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Status: http.StatusCreated,
			Setup: on("id", targeted, nil, map[string]any{"delivery": "btw"}, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/messages/{id}/deliveries/{attempt}/state", Status: http.StatusOK, Unowned: true,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"id": tour.DirectMessage(t), "attempt": "1"},
					Body: map[string]any{"state": "accepted", "actor": asRecipient}, As: recipient,
				}
			},
			Missing: []TourMissing{
				{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound},
				{Param: "attempt", Value: "9", Code: apicode.DeliveryNotFound},
			},
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/replies", Status: http.StatusCreated,
			Setup:   on("id", targeted, nil, map[string]any{"actor": asRecipient, "attempt": 1, "body": "Green."}, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/replies", Name: "a follow-up", Status: http.StatusCreated,
			Setup: on("id", func(t *testing.T, tour *RouteTour) string { return tour.answeredMessage(t, tour.Issue(t)) },
				url.Values{"follow_up": {"true"}}, map[string]any{"actor": asRecipient, "attempt": 1, "body": "Still green."}, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/messages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.TargetedMessage(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/message-threads", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.TargetedMessage(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/message-threads", Name: "one author's that a person is in, in a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.TargetedMessage(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{
					"person": {"in"}, "author": {"alice"},
					"after": {"2025-01-01T00:00:00.000000Z," + uuid.NewString()}, "before": {"2999-01-01T00:00:00.000000Z," + uuid.NewString()},
				}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/messages", Status: http.StatusCreated,
			Setup: on("key", issueKey, nil, map[string]any{
				"body": "A message the tour posts.", "target": "session:" + apitest.TourRecipient, "delivery": "btw",
			}, alice),
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.DirectMessage(t)
				return TourRequest{Path: map[string]string{"session_id": apitest.TourRecipient}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Name: "the unread ones", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{Path: map[string]string{"session_id": apitest.TourRecipient}, Query: url.Values{"unread": {"true"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/messages", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"session_id": apitest.TourRecipient},
					Body: map[string]any{"body": "A BTW the tour sends.", "delivery": "btw"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				directPost(t, tour)
				return TourRequest{Path: map[string]string{"session_id": apitest.TourRecipient}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/comments", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"session_id": apitest.TourRecipient},
					Body: map[string]any{"body": "A direct post the tour sends.", "delivery": "btw"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/comments/{id}/direct-replies", Status: http.StatusCreated,
			Setup: on("id", directPost, nil, map[string]any{
				"actor": asRecipient, "attempt": 1, "body": "The tour's direct post is answered.",
			}, recipient),
			Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/deliveries/{attempt}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				post := writtenPostID(t, "the tour's direct post to take", apitest.DispatchRequest(t, tour.Handler, http.MethodPost,
					"/api/v2/agents/"+apitest.TourRecipient+"/comments", map[string]any{"body": "A direct post the tour takes.", "delivery": "steer"}, "alice"),
					http.StatusCreated)
				return TourRequest{
					Path: map[string]string{"id": post, "attempt": "1"},
					Body: map[string]any{"state": "accepted", "actor": asRecipient}, As: recipient,
				}
			},
			Missing: []TourMissing{
				{Param: "id", Value: uuid.NewString(), Code: apicode.CommentNotFound},
				{Param: "attempt", Value: "9", Code: apicode.DeliveryNotFound},
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"session_id": apitest.InterruptTestSession},
					Body: map[string]any{"turn_id": "turn-already-ended"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Name: "a stop that withdraws a message", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				message := SendWithdrawalMessage(t, tour.Handler, "", apitest.TourRecipient)
				apitest.SeedExec(t, tour.Database, "the session the message reached", `update comment_deliveries set session_id = $2 where comment_id = $1::uuid`,
					message.ID, apitest.OtherInterruptTestSession)
				apitest.SetStopped(t, tour.AgentStream, apitest.OtherInterruptTestSession, message.ID)
				return TourRequest{
					Path: map[string]string{"session_id": apitest.OtherInterruptTestSession},
					Body: map[string]any{"turn_id": "turn-the-tour-stops"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/rewinds", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"session_id": apitest.InterruptTestSession},
					Body: map[string]any{"cursor": "before:1", "seq": 1}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/rewinds", Name: "a take back that withdraws a message", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				message := SendWithdrawalMessage(t, tour.Handler, "", apitest.TourRecipient)
				apitest.SeedExec(t, tour.Database, "the session the message reached", `update comment_deliveries set session_id = $2 where comment_id = $1::uuid`,
					message.ID, apitest.OtherInterruptTestSession)
				tour.AgentStream.SetTakeBack(apitest.OtherInterruptTestSession, []string{message.ID}, nil)
				return TourRequest{
					Path: map[string]string{"session_id": apitest.OtherInterruptTestSession},
					Body: map[string]any{"cursor": "before:1", "seq": 1}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPatch, Pattern: "/agents/{session_id}", Name: AgentSettingStep, Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Path: map[string]string{"session_id": apitest.InterruptTestSession},
					Body: map[string]any{"model": "opus"}, As: alice,
				}
			},
			RefusesUndeclared: true, UndeclaredCode: apicode.InvalidBody,
		},
		{
			Method: http.MethodGet, Pattern: "/broadcasts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				tour.broadcast(t)
				return TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/broadcasts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				return TourRequest{
					Body: map[string]any{"body": "The tour passes through.", "delivery": "btw", "session_ids": []string{apitest.TourRecipient}},
					As:   alice,
				}
			},
			ReplayMoves: []string{"recipients.*.message.deliveries"},
		},
		{
			Method: http.MethodGet, Pattern: "/broadcasts/{id}", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *RouteTour) string { return tour.broadcast(t) }, nil, nil, alice),
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.BroadcastNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/handoffs/{id}", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *RouteTour) string { return tour.Handoff(t, tour.Issue(t)) }, nil, nil, alice),
			Missing: []TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.HandoffNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Handoff(t, issue)
				return TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs", Name: "a phase's latest, with its body", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				tour.Handoff(t, issue)
				tour.Handoff(t, issue)
				return TourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"phase": {"plan"}, "sort": {"-version"}, "limit": {"1"}, "include": {"body"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs/bodies", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *RouteTour) TourRequest {
				issue := tour.Issue(t)
				return TourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"ids": {tour.Handoff(t, issue) + "," + uuid.NewString()}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/issues/{key}/handoffs", Status: http.StatusCreated,
			Setup:   on("key", issueKey, nil, map[string]any{"actor": asRecipient, "phase": "plan", "body": `{"plan":"the tour"}`}, recipient),
			Missing: issueMissing,
		},
	}
}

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

func (tour *RouteTour) answeredMessage(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.TargetedMessage(t, issue)
	AwaitRelayAndOutboxIdle(t, tour.Database)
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

func (tour *RouteTour) broadcast(t *testing.T) string {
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

func (tour *RouteTour) editedComment(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.Comment(t, issue)
	if edited := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/comments/"+id,
		map[string]any{"body": "A toured comment, corrected."}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit comment: %d %s", edited.Code, edited.Body.String())
	}
	return id
}

func (tour *RouteTour) editedMessage(t *testing.T, issue apitest.TourIssue) string {
	t.Helper()
	id := tour.TargetedMessage(t, issue)
	if edited := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/messages/"+id,
		map[string]any{"body": "Is the tour green yet?"}, "alice"); edited.Code != http.StatusOK {
		t.Fatalf("edit message: %d %s", edited.Code, edited.Body.String())
	}
	return id
}
