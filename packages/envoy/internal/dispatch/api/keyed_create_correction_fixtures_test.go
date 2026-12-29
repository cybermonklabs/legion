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
				Route:           endpoint.route,
				Variant:         "new-body-correction-history",
				Setup:           step.setup,
				Status:          step.Status,
				Primary:         []string{"post_body_history"},
				ReplayMoves:     step.ReplayMoves,
				Replay:          endpoint.replay,
				AckRowFields:    []string{endpoint.owner},
				Source:          "routes_v2_tour_threads_test.go: threadsTourSteps; routes_v2_tour_fixtures_test.go: routeTour.comment; routeTour.targetedMessage; comment_body_test.go: commentBodyRead; post_history.go: postBodyHistoryStep; comment_actions.go: editCommentAs; message_corrections.go: editMessageAs/deleteMessageAs; comment_delete.go: deleteCommentAs",
				NaturalIdentity: "the edit or delete inserts a new post_body_history primary identity; its " + endpoint.owner + " names the existing post id carried by the successful ACK",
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
				Status:          http.StatusOK,
				Primary:         []string{"post_body_history", "comment_mentions", "comment_deliveries", "delivery_intents"},
				ReplayMoves:     []string{"deliveries"},
				Replay:          endpoint.replay,
				AckRowFields:    []string{"comment_id", "post_id"},
				Source:          "comment_body_mentions_test.go: TestCommentEditChangesWhoItNamesAndCommitsTheAddedMentionsIntent; routes_v2_tour_threads_test.go: threadsTourSteps; routes_v2_tour_fixtures_test.go: tourDeliveryListener; comment_actions.go: editCommentAs; delivery_intents.go: queueMentionAttempt/queueMentionIntents",
				NaturalIdentity: "a body edit adds a previously absent session target, its first comment delivery attempt and delivery intent beside a new correction-history row; comment_id and post_id carry the acknowledged comment id; the declared comment reread refreshes delivery outcomes after the relay settles them",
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
		Status:          http.StatusOK,
		Primary:         []string{"post_body_history", "doc_updates", "artifact_versions"},
		ReplayMoves:     []string{"anchor.orphaned"},
		Replay:          createProofOrphanedReplay,
		AckRowFields:    []string{"comment_id", "artifact_id"},
		Source:          "comment_delete_test.go: TestDeleteCommentRejectsItsPendingSuggestion/an insert suggestion; anchors_test.go: writeBrowserMark/browserSuggestionAttrs; routes_v2_tour_fixtures_test.go: routeTour.issue; comment_delete.go: deleteCommentAs; Docs.RejectDeletedCommentSuggestion/SettleVersion; comment_queries.go: rereadDeletedComment/freshComment; docs/anchor_refresh.go: refreshAnchors",
		NaturalIdentity: "rejecting a still-present browser insert suggestion removes its quoted text and writes a document update and settled artifact version plus correction history; history.comment_id matches ACK id and document rows.artifact_id match ACK anchor.artifact_id; the declared deleted-comment reread loads the persisted anchor orphaning produced by document settlement",
	})

	for _, route := range []string{"PATCH /api/v1/asks/{id}", "PATCH /api/v2/asks/{id}"} {
		fixtures = append(fixtures, createProofFixture{
			Route:   route,
			Variant: "block-backed-reword-new-document-version",
			Setup: func(t *testing.T, tour *routeTour) (*routeTour, tourRequest) {
				issue, id := seedBlockAsk(t, tour.handler, "A keyed block ask reword", "decision", transportAsk, "Which transport?")
				awaitSettled(t, tour.database, issue.PrimaryArtifactID)
				return tour, tourRequest{
					Path: map[string]string{"id": id},
					Body: map[string]any{"question": "Which transport ships first?"},
					As:   tourPerson("alice"),
				}
			},
			Status:          http.StatusOK,
			Primary:         []string{"doc_updates", "artifact_versions"},
			AckRowFields:    []string{"artifact_id"},
			Source:          "content_write_routes_test.go: TestOnlyDeclaredRoutesWriteContent PATCH ask probes; ask_block_edit_settlement_test.go: seedBlockAsk/transportAsk/TestEditedBlockAskSurvivesTheNextDocumentSettlement; ask_block_mention_test.go: TestAMentionInsideAnAskBlockMakesOneEdgeAndOneBacklink reword; asks.go: writeAskEdit; docs/ask_block_text.go: SetAskBlockText",
			NaturalIdentity: "the existing ask is held in a real document block; a changed question calls SetAskBlockText and creates a document update and settled artifact version; bind the acknowledged ask id through asks.id and asks.block_artifact_id to each created document row.artifact_id because model.Ask.BlockArtifactID is not serialized",
		})
	}
	return fixtures
}
