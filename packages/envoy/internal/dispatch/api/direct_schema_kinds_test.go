//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectPostKindsRefuseNewlyWaitingBlocksWithoutStoringIndexesOrEvents(t *testing.T) {
	waiting := pmdoctest.BothWaitingSchema("poll")
	ordinary := pmdoctest.WaitingCopySchema("poll")
	for _, kind := range []string{"comment", "comment correction", "message correction", "broadcast", "comment delivery reply", "message delivery reply"} {
		t.Run(kind, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, ordinary)
			tour := newRouteTour(t)
			issue := tour.issue(t)
			body := ":::ask{#q-install}\nA newly waiting question.\n:::\n"
			var request func() *httptest.ResponseRecorder
			var item string
			var table string
			switch kind {
			case "comment":
				request = func() *httptest.ResponseRecorder {
					return dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": body}, "alice")
				}
			case "comment correction":
				item, table = tour.comment(t, issue), "comments"
				request = func() *httptest.ResponseRecorder {
					return dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/comments/"+item, map[string]any{"body": body}, "alice")
				}
			case "message correction":
				item, table = tour.targetedMessage(t, issue), "messages"
				request = func() *httptest.ResponseRecorder {
					return dispatchRequest(t, tour.handler, http.MethodPatch, "/api/v1/messages/"+item, map[string]any{"body": body}, "alice")
				}
			case "broadcast":
				request = func() *httptest.ResponseRecorder {
					return dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/broadcasts", map[string]any{"body": body, "delivery": "btw", "session_ids": []string{tourRecipient}}, "alice")
				}
			case "comment delivery reply":
				item = tour.mentionedComment(t, issue)
				request = func() *httptest.ResponseRecorder {
					return sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/comments/"+item+"/reply", map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": body})
				}
			case "message delivery reply":
				item = tour.targetedMessage(t, issue)
				request = func() *httptest.ResponseRecorder {
					return sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/messages/"+item+"/reply", map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}, "attempt": 1, "body": body})
				}
			}
			awaitBackgroundWrites(t, tour.served)
			awaitSettledDocuments(t, tour.database)
			awaitRelayAndOutboxIdle(t, tour.database)
			before := directStoredCounts(t, tour.database)
			var original string
			if table != "" {
				if err := tour.database.Pool.QueryRow(context.Background(), `select body from `+table+` where id = $1`, item).Scan(&original); err != nil {
					t.Fatal(err)
				}
			}
			installAtDirectCommit(t, waiting)
			response := request()
			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "DECISION_BLOCK_IN_BODY" {
				t.Fatalf("%s=%d %s, want 400 DECISION_BLOCK_IN_BODY", kind, response.Code, response.Body.String())
			}
			if !pmdoc.TypeWaitsOnPerson("ask") {
				t.Fatal("the request never reached its schema-dependent transaction commit")
			}
			if after := directStoredCounts(t, tour.database); after != before {
				t.Fatalf("%s changed stored rows from %+v to %+v", kind, before, after)
			}
			if table != "" {
				var stored string
				if err := tour.database.Pool.QueryRow(context.Background(), `select body from `+table+` where id = $1`, item).Scan(&stored); err != nil {
					t.Fatal(err)
				}
				if stored != original {
					t.Fatalf("%s stored body %q, want original %q", kind, stored, original)
				}
			}
			docs.OnTransactionSchemaCheckForTest(nil)
		})
	}
}

type directCounts struct {
	comments, messages, broadcasts, events, commentBlocks, messageBlocks, refs, intents int
}

func directStoredCounts(t *testing.T, database *store.Store) directCounts {
	t.Helper()
	var counts directCounts
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments), (select count(*) from messages),
		       (select count(*) from broadcasts), (select count(*) from events where type like 'comment.%' or type like 'message.%' or type like 'broadcast.%' or type like 'ask.%'),
		       (select count(*) from comment_blocks), (select count(*) from message_blocks),
		       (select count(*) from refs where from_kind in ('comment', 'message', 'ask')), (select count(*) from delivery_intents)
	`).Scan(&counts.comments, &counts.messages, &counts.broadcasts, &counts.events,
		&counts.commentBlocks, &counts.messageBlocks, &counts.refs, &counts.intents); err != nil {
		t.Fatal(err)
	}
	return counts
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectAskKindsStoreNothingWhenTwoInstallsOvertakeTheirJudgments(t *testing.T) {
	for _, kind := range []string{"open", "reword", "answer", "resolve", "decline"} {
		t.Run(kind, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
			issue := createInteractionIssue(t, handler, "SCHEMA", "An unanchored ask", "Plain spec.")
			create := map[string]any{"question": "Which option?", "options": []map[string]any{{"label": "Ship"}, {"label": "Hold"}}}
			path, method, input := "/api/v1/issues/"+issue.Key+"/asks", http.MethodPost, create
			var ask model.Ask
			if kind != "open" {
				response := dispatchRequest(t, handler, method, path, create, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("seed ask=%d %s", response.Code, response.Body.String())
				}
				ask = decodeBody[model.Ask](t, response)
				path = "/api/v1/asks/" + ask.ID
				switch kind {
				case "reword":
					method, input = http.MethodPatch, map[string]any{"question": "Which option now?"}
				case "answer":
					path, input = path+"/answer", map[string]any{"selected": []string{"Ship"}, "expected_edited_at": ask.EditedAt}
				case "resolve":
					path, input = path+"/resolve", map[string]any{"kind": "resolved", "reason": "The issue no longer needs a choice."}
				case "decline":
					path, input = path+"/decline", map[string]any{"note": "Not this time."}
				}
			}
			before := directStoredCounts(t, database)
			var asksBefore int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks`).Scan(&asksBefore); err != nil {
				t.Fatal(err)
			}
			installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := dispatchRequest(t, handler, method, path, input, "alice")
			if response.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s=%d %s, want retryable 503", kind, response.Code, response.Body.String())
			}
			var asksAfter int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks`).Scan(&asksAfter); err != nil {
				t.Fatal(err)
			}
			if after := directStoredCounts(t, database); after != before || asksAfter != asksBefore {
				t.Fatalf("%s stored partial rows: counts=%+v before=%+v asks=%d before=%d", kind, after, before, asksAfter, asksBefore)
			}
			if kind != "open" {
				stored := singleAsk(t, handler, ask.ID)
				if stored.State != "open" || stored.Question != ask.Question || stored.Answer != nil {
					t.Fatalf("%s changed the ask to %+v", kind, stored)
				}
			}
			docs.OnTransactionSchemaCheckForTest(nil)
		})
	}
}
