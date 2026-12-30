//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func createProofPeople(t *testing.T) peopleReviewFixture {
	t.Helper()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	return peopleReviewFixtureFor(t, tour, issue, tourSession, peopleSession(t, tour, issue, tourSession))
}

func conversationCreateProofFixtures() []createProofFixture {
	anchor := map[string]any{"artifact": "spec", "quote": "A passage"}
	mentions := []map[string]any{{"target": "session:" + tourRecipient}}
	onIssue := func(body map[string]any) func(*testing.T, *routeTour) (*routeTour, tourRequest) {
		return func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
			return tour, tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, Body: body, As: tourPerson("alice")}
		}
	}
	onAnchored := func(body map[string]any) func(*testing.T, *routeTour) (*routeTour, tourRequest) {
		return func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
			_, id := createProofAnchoredComment(t, tour, "comment")
			return tour, tourRequest{Path: map[string]string{"id": id}, Body: body, As: tourPerson("alice")}
		}
	}
	var fixtures []createProofFixture
	for _, version := range []string{"/api/v1", "/api/v2"} {
		fixtures = append(fixtures,
			createProofFixture{
				Route: "POST " + version + "/issues/{key}/comments", Variant: "anchored", Status: http.StatusCreated,
				Stores: map[string]int{"comments": 1, "doc_updates": 2},
				Setup:  onIssue(map[string]any{"body": "Say where this passage comes from.", "anchor": anchor}),
			},
			createProofFixture{
				Route: "POST " + version + "/issues/{key}/comments", Variant: "mentions-a-session", Status: http.StatusCreated,
				Stores:      map[string]int{"comments": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
				Setup:       onIssue(map[string]any{"body": "Can this ship?", "mentions": mentions}),
				ReplayMoves: []string{"deliveries"},
				ExpectEvents: func(_ *testing.T, _ *routeTour, request tourRequest) createProofEventBuilder {
					return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
						id, owner := createProofAnswerID(t, createProofAnswer(t, first), "id"), "issue:"+request.Path["key"]
						return []createProofExpectedEvent{
							createProofEventFields("comment.created", owner, map[string]any{"id": id, "body": "Can this ship?", "author.kind": "user", "author.id": "alice", "issue_key": request.Path["key"], "artifact_id": nil}),
							createProofReceipt("comment.delivery", owner, id, "session:"+tourRecipient, "steer", tourRecipient, 1),
						}
					}
				},
			},
			createProofFixture{
				Route: "POST " + version + "/issues/{key}/asks", Variant: "anchored", Status: http.StatusCreated,
				Stores: map[string]int{"asks": 1, "doc_updates": 1},
				Setup:  onIssue(map[string]any{"question": "Is this passage right?", "anchor": anchor}),
			},
			createProofFixture{
				Route: "POST " + version + "/issues/{key}/asks", Variant: "opened-by-a-session", Status: http.StatusCreated,
				Stores: map[string]int{"asks": 1, "ask_followers": 1},
				Setup: func(t *testing.T, _ *routeTour) (*routeTour, tourRequest) {
					f := createProofPeople(t)
					return f.tour, tourRequest{Path: map[string]string{"key": f.issue.Key}, Body: map[string]any{"question": "Which branch should ship?"}, As: f.architect}
				},
			},
			createProofFixture{
				Route:   "POST " + version + map[string]string{"/api/v1": "/comments/{id}/reply", "/api/v2": "/comments/{id}/replies"}[version],
				Variant: "under-an-anchored-comment", Status: http.StatusCreated,
				Stores: map[string]int{"comments": 1},
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					comment := createThreadComment(t, tour.handler, tour.issue(t).Key, map[string]any{
						"body": "Say where this passage comes from.", "anchor": anchor, "mentions": mentions, "delivery": "btw",
					}, "alice")
					settledCommentDeliveries(t, tour.database, comment.ID)
					return tour, tourRequest{Path: map[string]string{"id": comment.ID}, As: tourBearer("agent-token"), Body: map[string]any{
						"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": "It comes from the second draft.",
					}}
				},
			},
			createProofFixture{
				Route: "PATCH " + version + "/comments/{id}", Variant: "anchored-comment-edited", Status: http.StatusOK,
				Stores: map[string]int{"post_body_history": 1, "doc_updates": 1}, Replay: createProofCommentReplay,
				Setup: onAnchored(map[string]any{"body": "Say where this passage and its number come from."}),
			},
		)
	}
	return append(fixtures, createProofFixture{
		Route: "PUT /api/v2/comments/{id}/body", Variant: "anchored-comment-edited", Status: http.StatusOK,
		Stores: map[string]int{"post_body_history": 1, "doc_updates": 1},
		Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
			tour, request := onAnchored(map[string]any{"body": "Say where this passage and its number come from."})(t, tour)
			_, etag := commentBodyRead(t, tour.handler, request.Path["id"])
			request.Header = http.Header{"If-Match": {etag}}
			return tour, request
		},
	})
}
