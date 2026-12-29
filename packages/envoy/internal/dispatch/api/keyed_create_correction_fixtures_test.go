//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func correctionCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, endpoint := range []struct {
		route   string
		method  string
		pattern string
		owner   string
		replay  func(*testing.T, *store.Store, *httptest.ResponseRecorder, *httptest.ResponseRecorder)
	}{
		{"PATCH /api/v1/comments/{id}", http.MethodPatch, "/comments/{id}", "comment_id", createProofCommentReplay},
		{"PATCH /api/v2/comments/{id}", http.MethodPatch, "/comments/{id}", "comment_id", createProofCommentReplay},
		{"PUT /api/v2/comments/{id}/body", http.MethodPut, "/comments/{id}/body", "comment_id", nil},
		{"PATCH /api/v1/messages/{id}", http.MethodPatch, "/messages/{id}", "message_id", nil},
		{"PATCH /api/v2/messages/{id}", http.MethodPatch, "/messages/{id}", "message_id", nil},
		{"DELETE /api/v2/comments/{id}", http.MethodDelete, "/comments/{id}", "comment_id", nil},
		{"DELETE /api/v2/messages/{id}", http.MethodDelete, "/messages/{id}", "message_id", nil},
	} {
		for _, step := range threadsTourSteps() {
			if step.Method != endpoint.method || step.Pattern != endpoint.pattern {
				continue
			}
			fixtures = append(fixtures, createProofFixture{
				Route:       endpoint.route,
				Variant:     "new-body-correction-history",
				Setup:       step.setup,
				Status:      step.Status,
				Stores:      map[string]int{"post_body_history": 1},
				ReplayMoves: step.ReplayMoves,
				Replay:      endpoint.replay,
			})
			if endpoint.owner != "comment_id" || endpoint.method == http.MethodDelete {
				continue
			}
			fixtures = append(fixtures, createProofFixture{
				Route:   endpoint.route,
				Variant: "edit-adds-delivery-target",
				Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
					tour, request := step.setup(t, tour)
					request.Body = map[string]any{"body": "[planner](dispatch://agent/" + tourRecipient + ") please look."}
					return tour, request
				},
				Status:      http.StatusOK,
				Stores:      map[string]int{"post_body_history": 1, "comment_mentions": 1, "comment_deliveries": 1, "delivery_intents": 1},
				ReplayMoves: []string{"deliveries"},
				Replay:      endpoint.replay,
			})
		}
	}

	fixtures = append(fixtures, createProofFixture{
		Route:   "DELETE /api/v2/comments/{id}",
		Variant: "pending-browser-insert-suggestion-new-document-version",
		Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
			service, ok := documentServiceOf(tour.served.deps.Docs)
			if !ok {
				t.Fatalf("browser suggestion setup needs a document service, got %T", tour.served.deps.Docs)
			}
			issue := tour.issue(t)
			writeBrowserMark(t, tour.database, service, issue.Document, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: "m-insert",
				Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
			}, "A passage ")
			comment := createThreadComment(t, tour.handler, issue.Key, map[string]any{
				"body":       "Remove this pending insertion.",
				"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
				"suggestion": map[string]string{"replace_with": ""},
			}, "alice")
			awaitSettled(t, tour.database, issue.Document)
			return tour, tourRequest{Path: map[string]string{"id": comment.ID}, As: tourPerson("alice")}
		},
		Status:      http.StatusOK,
		Stores:      map[string]int{"post_body_history": 1, "doc_updates": 2, "artifact_versions": 1},
		ReplayMoves: []string{"anchor.orphaned"},
		Replay:      createProofOrphanedReplay,
	})

	for _, route := range []string{"PATCH /api/v1/asks/{id}", "PATCH /api/v2/asks/{id}"} {
		fixtures = append(fixtures, createProofFixture{
			Route:   route,
			Variant: "block-backed-reword-new-document-version",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				id := tour.questionBlock(t, tour.issue(t))
				return tour, tourRequest{
					Path: map[string]string{"id": id},
					Body: map[string]any{"question": "Which way does the block go now?"},
					As:   tourPerson("alice"),
				}
			},
			Status: http.StatusOK,
			Stores: map[string]int{"doc_updates": 1, "artifact_versions": 1},
		})
	}
	return fixtures
}
