//go:build testhooks

package routetour

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func init() { addTourSteps("threads", threadsTourSteps) }

func threadsTourSteps() []testserver.TourStep {
	alice := testserver.TourPerson("alice")
	recipient := testserver.TourBearer("agent-token")
	asRecipient := map[string]any{"kind": "session", "id": apitest.TourRecipient}
	commentMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.CommentNotFound}}
	messageMissing := []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.MessageNotFound}}
	issueMissing := []testserver.TourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	on := func(param string, object func(*testing.T, *testserver.RouteTour) string, query url.Values, body any, as testserver.TourCaller) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{param: object(t, tour)}, Query: query, Body: body, As: as}
		}
	}
	comment := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Comment(t, tour.CommentIssue(t)) }
	mentioned := func(t *testing.T, tour *testserver.RouteTour) string {
		return tour.MentionedComment(t, tour.CommentIssue(t))
	}
	targeted := func(t *testing.T, tour *testserver.RouteTour) string { return tour.TargetedMessage(t, tour.Issue(t)) }
	issueKey := func(t *testing.T, tour *testserver.RouteTour) string { return tour.Issue(t).Key }
	threadFollower := func(session func() string) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"id": comment(t, tour), "session_id": session()}, As: alice}
		}
	}
	commentState := func(name string, object func(*testing.T, *testserver.RouteTour) string, body map[string]any) testserver.TourStep {
		return testserver.TourStep{
			Method: http.MethodPut, Pattern: "/comments/{id}/state", Name: name, Status: http.StatusOK,
			Setup: on("id", object, nil, body, alice), Missing: commentMissing,
		}
	}
	return []testserver.TourStep{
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
			Setup: on("id", func(t *testing.T, tour *testserver.RouteTour) string {
				return tour.EditedComment(t, tour.CommentIssue(t))
			}, nil, nil, alice),
			Missing: commentMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/comments/{id}/corrections", Name: "a deleted comment's, from an after", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				id := tour.EditedComment(t, tour.CommentIssue(t))
				if deleted := apitest.DispatchRequest(t, tour.Handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice"); deleted.Code != http.StatusOK {
					t.Fatalf("delete comment: %d %s", deleted.Code, deleted.Body.String())
				}
				after := apitest.DriveClock(-time.Hour, time.RFC3339Nano) + ",1"
				return testserver.TourRequest{Path: map[string]string{"id": id}, Query: url.Values{"after": {after}, "limit": {"1"}}, As: alice}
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
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				request := threadFollower(func() string { return apitest.TourSession })(t, tour)
				apitest.WantStatus(t, "follow the thread that the step leaves", apitest.DispatchRequest(t, tour.Handler, http.MethodPut,
					"/api/v2/comments/"+request.Path["id"]+"/followers/"+request.Path["session_id"], nil, "alice"), http.StatusOK)
				return request
			},
			Missing: commentMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/comments/{id}/body", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				id := comment(t, tour)
				_, etag := testserver.CommentBodyRead(t, tour.Handler, id)
				return testserver.TourRequest{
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
		commentState("open", func(t *testing.T, tour *testserver.RouteTour) string {
			return tour.ResolvedComment(t, tour.CommentIssue(t))
		},
			map[string]any{"state": "open"}),
		commentState("accepted", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Suggestion(t, tour.Issue(t), true) },
			map[string]any{"state": "accepted"}),
		commentState("rejected", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Suggestion(t, tour.Issue(t), false) },
			map[string]any{"state": "rejected"}),
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comments", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Comment(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comments", Name: "one document's, a page of one", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Suggestion(t, issue, true)
				return testserver.TourRequest{
					Path: map[string]string{"key": issue.Key}, Query: url.Values{"artifact": {issue.Document}, "limit": {"1"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comment-threads", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Comment(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/comment-threads", Name: "one document's that a person is in, in a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Suggestion(t, issue, true)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{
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
			Setup:   on("id", func(t *testing.T, tour *testserver.RouteTour) string { return tour.EditedMessage(t, tour.Issue(t)) }, nil, nil, alice),
			Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/messages/{id}", Name: "a direct conversation read as its session, with the blocks",
			Status: http.StatusOK, Unowned: true,
			Setup: on("id", func(t *testing.T, tour *testserver.RouteTour) string { return tour.DirectMessage(t) },
				url.Values{"session": {apitest.TourRecipient}, "include": {"blocks"}}, nil, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodPost, Pattern: "/messages/{id}/deliveries", Status: http.StatusCreated,
			Setup: on("id", targeted, nil, map[string]any{"delivery": "btw"}, alice), Missing: messageMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/messages/{id}/deliveries/{attempt}/state", Status: http.StatusOK, Unowned: true,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"id": tour.DirectMessage(t), "attempt": "1"},
					Body: map[string]any{"state": "accepted", "actor": asRecipient}, As: recipient,
				}
			},
			Missing: []testserver.TourMissing{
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
			Setup: on("id", func(t *testing.T, tour *testserver.RouteTour) string { return tour.AnsweredMessage(t, tour.Issue(t)) },
				url.Values{"follow_up": {"true"}}, map[string]any{"actor": asRecipient, "attempt": 1, "body": "Still green."}, recipient),
			Missing: messageMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/messages", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.TargetedMessage(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/message-threads", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.TargetedMessage(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/message-threads", Name: "one author's that a person is in, in a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.TargetedMessage(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, Query: url.Values{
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
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.DirectMessage(t)
				return testserver.TourRequest{Path: map[string]string{"session_id": apitest.TourRecipient}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/messages", Name: "the unread ones", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{Path: map[string]string{"session_id": apitest.TourRecipient}, Query: url.Values{"unread": {"true"}}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/messages", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"session_id": apitest.TourRecipient},
					Body: map[string]any{"body": "A BTW the tour sends.", "delivery": "btw"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Path: map[string]string{"session_id": apitest.InterruptTestSession},
					Body: map[string]any{"turn_id": "turn-already-ended"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/agents/{session_id}/interrupts", Name: "a stop that withdraws a message", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				message := testserver.SendWithdrawalMessage(t, tour.Handler, "", apitest.TourRecipient)
				apitest.SeedExec(t, tour.Database, "the session the message reached", `update message_deliveries set session_id = $2 where message_id = $1::uuid`,
					message.ID, apitest.OtherInterruptTestSession)
				apitest.SetStopped(t, tour.AgentStream, apitest.OtherInterruptTestSession, message.ID)
				return testserver.TourRequest{
					Path: map[string]string{"session_id": apitest.OtherInterruptTestSession},
					Body: map[string]any{"turn_id": "turn-the-tour-stops"}, As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/broadcasts", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				tour.Broadcast(t)
				return testserver.TourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/broadcasts", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				return testserver.TourRequest{
					Body: map[string]any{"body": "The tour passes through.", "delivery": "btw", "session_ids": []string{apitest.TourRecipient}},
					As:   alice,
				}
			},
			ReplayMoves: []string{"recipients.*.message.deliveries"},
		},
		{
			Method: http.MethodGet, Pattern: "/broadcasts/{id}", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Broadcast(t) }, nil, nil, alice),
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.BroadcastNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/handoffs/{id}", Status: http.StatusOK,
			Setup:   on("id", func(t *testing.T, tour *testserver.RouteTour) string { return tour.Handoff(t, tour.Issue(t)) }, nil, nil, alice),
			Missing: []testserver.TourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.HandoffNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Handoff(t, issue)
				return testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: alice}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs", Name: "a phase's latest, with its body", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				tour.Handoff(t, issue)
				tour.Handoff(t, issue)
				return testserver.TourRequest{
					Path:  map[string]string{"key": issue.Key},
					Query: url.Values{"phase": {"plan"}, "sort": {"-version"}, "limit": {"1"}, "include": {"body"}}, As: alice,
				}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/handoffs/bodies", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
				issue := tour.Issue(t)
				return testserver.TourRequest{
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
