package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// anchorEventSpec is the document every row of the inventory anchors in: the comment and the ask
// of a row stand on beta, in the paragraph a peer deletes before the row's writer runs.
const anchorEventSpec = "Intro.\n\nAlpha beta.\n\nOutro.\n"

// anchorFields are the three fields of an anchor that a write leaves and a state event carries:
// the as-of read takes the newest state event's anchor (asof.CommentStateTypes,
// asof.AskStateTypes), so an event built before the write's own refresh names at a cut a quote,
// a flag or a block the row no longer holds.
type anchorFields struct {
	Quote    string  `json:"quote"`
	Orphaned bool    `json:"orphaned"`
	BlockID  *string `json:"block_id"`
}

func (a anchorFields) String() string {
	block := "null"
	if a.BlockID != nil {
		block = strconv.Quote(*a.BlockID)
	}
	return fmt.Sprintf("quote %q orphaned %t block_id %s", a.Quote, a.Orphaned, block)
}

// newAnchorEventRig is an anchorRig for one row of the inventory, with the as-of world of the
// same server: the rows that read at a cut need the server Register mounted.
func newAnchorEventRig(t *testing.T, options testServerOptions, markdown string) (*anchorRig, *asOfThreadWorld) {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	documents, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the server's document service is %T, want *docs.Service", deps.Docs)
	}
	issue := createInteractionIssue(t, handler, "ANCE", "Anchored events", markdown)
	rig := &anchorRig{
		handler: handler, database: database, documents: documents,
		key: issue.Key, spec: issue.PrimaryArtifactID,
	}
	return rig, &asOfThreadWorld{handler: handler, served: served}
}

// peerDeletesTheAnchoredBlock takes the anchored paragraph out of the live document through a
// browser peer, with no settlement after it: the writer that runs next refreshes the anchors in
// its own transaction, which is where an event built before that refresh is left stale.
func peerDeletesTheAnchoredBlock(t *testing.T, rig *anchorRig) {
	t.Helper()
	peer := rig.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
	peer.barrier(t)
}

// rowAnchor is the anchor the row holds now, and whether it holds one at all.
func rowAnchor(t *testing.T, database *store.Store, table, id string) (anchorFields, bool) {
	t.Helper()
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select anchor from `+table+` where id = $1`, id).Scan(&encoded); err != nil {
		t.Fatalf("read the anchor of the %s row %s: %v", table, id, err)
	}
	return decodeAnchorFields(t, "the "+table+" row", encoded)
}

// eventAnchor is the anchor the newest event of kind naming the row id carries, and whether that
// event's payload holds one at all. It fails the row where no such event stands after the event
// id after.
func eventAnchor(t *testing.T, database *store.Store, kind, id string, after int64) (anchorFields, bool) {
	t.Helper()
	var eventID int64
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select id, payload->'anchor' from events
		where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
	`, kind, id, after).Scan(&eventID, &payload); err != nil {
		t.Fatalf("the writer emitted no %s of %s after the event %d: %v", kind, id, after, err)
	}
	return decodeAnchorFields(t, "the "+kind+" event", payload)
}

func decodeAnchorFields(t *testing.T, what string, encoded []byte) (anchorFields, bool) {
	t.Helper()
	if len(encoded) == 0 || string(encoded) == "null" {
		return anchorFields{}, false
	}
	var anchor anchorFields
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode the anchor of %s (%s): %v", what, encoded, err)
	}
	return anchor, true
}

// requireEventCarriesTheRowsAnchor holds the writer's event to the anchor its own write left: the
// row's quote, orphaned flag and block id as the row holds them after the commit. A row that
// holds no anchor asks that the event carries none either.
func requireEventCarriesTheRowsAnchor(t *testing.T, database *store.Store, kind string, write anchoredEventWrite) {
	t.Helper()
	carried, carries := eventAnchor(t, database, kind, write.id, write.after)
	held, holds := rowAnchor(t, database, write.table, write.id)
	switch {
	case holds != carries:
		t.Errorf("the %s of %s carries an anchor (%t) while its row holds one (%t): %s against %s",
			kind, write.id, carries, holds, carried, held)
	case holds && carried.String() != held.String():
		t.Errorf("the %s of %s carries %s, want %s, the anchor its write left on the row",
			kind, write.id, carried, held)
	}
}

// anchoredEventWrite is what one row's fixture reached: the table and id of the row whose anchor
// the event must carry, and the event id the writer's event stands after, which a row whose
// fixture writes that event type more than once names.
type anchoredEventWrite struct {
	table, id string
	after     int64
}

// anchoredEventRow is one writer of a state event the as-of read takes: its name, the event it
// writes, the server options its fixture needs, and the fixture itself, which reaches a
// successful call of that writer.
type anchoredEventRow struct {
	writer  string
	event   string
	options testServerOptions
	run     func(t *testing.T, rig *anchorRig, world *asOfThreadWorld) anchoredEventWrite
}

// anchoredEventRows is one row per writer of a comment's or an ask's state events, the events the
// as-of read takes a row's state from. Each row's fixture reaches a successful call of its
// writer, and the test holds the event that writer emitted to the anchor its write left.
func anchoredEventRows(t *testing.T) []anchoredEventRow {
	peerOptions := testServerOptions{settle: time.Hour, documentSocket: true}
	settling := testServerOptions{settle: 20 * time.Millisecond, documentSocket: true}
	return []anchoredEventRow{
		{
			writer: "the comment create", event: "comment.created", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "a reply that reopens", event: "comment.reopened", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				peerDeletesTheAnchoredBlock(t, rig)
				rig.post(t, "reply to the resolved comment", "/api/v1/issues/"+rig.key+"/comments",
					map[string]any{"body": "Not settled yet.", "reply_to": comment.ID})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the delivery reply", event: "comment.answered",
			options: testServerOptions{settle: time.Hour, documentSocket: true, envoyURL: failingSendListener(t, "anchor-answerer")},
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.key+"/comments", map[string]any{
					"body":     "Look at beta when you can.",
					"anchor":   map[string]any{"artifact": "spec", "quote": "beta"},
					"mentions": []map[string]string{{"target": "session:anchor-answerer"}},
				}, "alice")
				if created.Code != http.StatusCreated {
					t.Fatalf("create the mentioned comment: status=%d body=%s", created.Code, created.Body.String())
				}
				comment := decodeBody[model.Comment](t, created)
				peerDeletesTheAnchoredBlock(t, rig)
				answered := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "anchor-answerer"}, "attempt": 1, "body": "Looked, and it holds.",
				})
				if answered.Code != http.StatusCreated {
					t.Fatalf("the session's answer to its mention: status=%d body=%s", answered.Code, answered.Body.String())
				}
				// The event carries the reply, whose own anchor is none, as its row's is.
				return anchoredEventWrite{table: "comments", id: decodeBody[model.Comment](t, answered).ID}
			},
		},
		{
			writer: "the body edit", event: "comment.edited", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
				rig.postPatch(t, "edit the comment's body", "/api/v1/comments/"+comment.ID,
					map[string]any{"body": "On beta, rewritten."})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the reopen", event: "comment.reopened", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				peerDeletesTheAnchoredBlock(t, rig)
				rig.post(t, "reopen the comment", "/api/v1/comments/"+comment.ID+"/reopen", map[string]any{})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the resolve", event: "comment.resolved", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
				rig.post(t, "resolve the comment", "/api/v1/comments/"+comment.ID+"/resolve", map[string]any{})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the accept", event: "suggestion.accepted", options: testServerOptions{settle: time.Hour},
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				// The suggestion keeps its mark, and its replace_with writes a callout under an
				// id of its own in the whole of the marked block's place.
				suggestion := rig.suggestion(t, "Alpha beta.", calloutHolding("written-callout", "Replaced."), nil)
				rig.post(t, "accept the suggestion over the whole block",
					"/api/v1/comments/"+suggestion.ID+"/accept", map[string]any{})
				return anchoredEventWrite{table: "comments", id: suggestion.ID}
			},
		},
		{
			writer: "the reject", event: "suggestion.rejected", options: testServerOptions{settle: time.Hour},
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				suggestion := rig.suggestion(t, "beta", "beta and more", nil)
				rig.post(t, "reject the suggestion",
					"/api/v1/comments/"+suggestion.ID+"/reject", map[string]any{})
				return anchoredEventWrite{table: "comments", id: suggestion.ID}
			},
		},
		{
			writer: "the delete", event: "comment.deleted", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
				deleteThreadComment(t, rig.handler, comment.ID, "alice")
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the route's refresh event", event: "comment.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
				// The body edit's refresh takes the edited comment's own pending event builder,
				// so this comment.anchor_refreshed is the route's and not the refresh's own.
				rig.postPatch(t, "edit the comment's body", "/api/v1/comments/"+comment.ID,
					map[string]any{"body": "On beta, rewritten."})
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the refresh's own", event: "comment.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
				rig.settlePeerUpdates(t)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the ask create", event: "ask.opened", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the ask edit", event: "ask.edited", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
					"question": "Is beta still right?",
				}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("edit the ask: status=%d body=%s", edited.Code, edited.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the answer", event: "ask.answered", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				rig.post(t, "answer the ask", "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
					"text": "It is right.", "expected_edited_at": rig.readAsk(t, ask.ID).EditedAt,
				})
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the resolve of an ask", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				resolveAskAs("resolved")(t, rig.handler, rig.key, ask.ID)
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the decline of an ask", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				declined := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/decline", map[string]any{
					"reason": "Not mine to answer.",
				}, "alice")
				if declined.Code != http.StatusOK {
					t.Fatalf("decline the ask: status=%d body=%s", declined.Code, declined.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "asked-of", event: "ask.asked_of", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				handed := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/asks/"+ask.ID+"/asked-of", map[string]any{
					"asked_of": "bob",
				}, "alice")
				if handed.Code != http.StatusOK {
					t.Fatalf("hand the ask to a person: status=%d body=%s", handed.Code, handed.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the issue's close", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				// The close settles the issue's documents before it opens its transaction, so the
				// anchor is refreshed before the withdrawal reads the ask.
				rig.postPatch(t, "close the issue", "/api/v1/issues/"+rig.key, map[string]any{"status": "done"})
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the issue's reopen", event: "ask.opened", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				held := *ask.Anchor.BlockID
				peerDeletesTheAnchoredBlock(t, rig)
				rig.postPatch(t, "close the issue", "/api/v1/issues/"+rig.key, map[string]any{"status": "done"})
				// The row the close left, which the reopen's own event must carry again: its
				// anchor is cleared, since the block the ask stood in is gone.
				closed, _ := rowAnchor(t, rig.database, "asks", ask.ID)
				if !closed.Orphaned || closed.BlockID != nil {
					t.Errorf("after the close the ask's row reads %s, want it orphaned and naming no block", closed)
				}
				rig.requireCleared(t, "after the close", "asks", ask.ID, held)
				after := lastEventID(t, rig.database)
				rig.postPatch(t, "reopen the issue", "/api/v1/issues/"+rig.key, map[string]any{"status": "todo"})
				return anchoredEventWrite{table: "asks", id: ask.ID, after: after}
			},
		},
		{
			writer: "the ask refresh's own", event: "ask.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				peerDeletesTheAnchoredBlock(t, rig)
				rig.settlePeerUpdates(t)
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the approval request", event: "ask.opened", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				// The server makes an approval request with no anchor, so the event and the row
				// both hold none.
				request := requestApproval(t, rig.handler, rig.spec)
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the approval request's hand-back", event: "ask.handed_back", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				request := requestApproval(t, rig.handler, rig.spec)
				reviseDocument(t, rig.handler, rig.spec, "Outro.", "Outro, revised.", 2)
				handed := sessionRequest(t, rig.handler, http.MethodPost,
					"/api/v1/artifacts/"+rig.spec+"/approval-requests", map[string]any{"actor": sessionActor()})
				if handed.Code != http.StatusCreated && handed.Code != http.StatusOK {
					t.Fatalf("hand the approval request back: status=%d body=%s", handed.Code, handed.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the approval ask's edit", event: "ask.edited", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				request := requestApproval(t, rig.handler, rig.spec)
				reviseDocument(t, rig.handler, rig.spec, "Outro.", "Outro, revised.", 2)
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the carry's answer", event: "ask.answered", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				reviewDocument(t, rig.handler, rig.spec, "alice", "approved", "")
				reviseDocument(t, rig.handler, rig.spec, "Outro.", "Outro, revised.", 2)
				request := requestApproval(t, rig.handler, rig.spec)
				reviseDocument(t, rig.handler, rig.spec, "Outro, revised.", "Outro.", 3)
				return anchoredEventWrite{table: "asks", id: request.ID}
			},
		},
		{
			writer: "the ask block's settlement", event: "ask.opened", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				_, askID := seedBlockAsk(t, rig.handler, "A settled ask block", "decision", transportAsk, "Which transport?")
				return anchoredEventWrite{table: "asks", id: askID}
			},
		},
		{
			writer: "the ask block's restoration", event: "ask.opened", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				issue, askID := seedBlockAsk(t, rig.handler, "A retracted ask block", "decision", transportAsk, "Which transport?")
				removeBlockAsABrowserDoes(t, rig.documents, issue.PrimaryArtifactID, "decision")
				settleDocument(t, rig.handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
				after := lastEventID(t, rig.database)
				restoreAskBlock(t, rig.handler, issue.PrimaryArtifactID)
				settleDocument(t, rig.handler, issue.PrimaryArtifactID, issue.Key, "after-restore")
				return anchoredEventWrite{table: "asks", id: askID, after: after}
			},
		},
		{
			writer: "the ask block's edit", event: "ask.edited", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				issue, askID := seedBlockAsk(t, rig.handler, "An edited ask block", "decision", transportAsk, "Which transport?")
				edited := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "replace", "find": "Which transport?", "with": "Which transport ships first?"}},
				}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("edit the ask block's question: status=%d body=%s", edited.Code, edited.Body.String())
				}
				settleDocument(t, rig.handler, issue.PrimaryArtifactID, issue.Key, "after-edit")
				return anchoredEventWrite{table: "asks", id: askID}
			},
		},
		{
			writer: "the ask block's retraction", event: "ask.resolved", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				issue, askID := seedBlockAsk(t, rig.handler, "A deleted ask block", "decision", transportAsk, "Which transport?")
				removeBlockAsABrowserDoes(t, rig.documents, issue.PrimaryArtifactID, "decision")
				settleDocument(t, rig.handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
				return anchoredEventWrite{table: "asks", id: askID}
			},
		},
		{
			writer: "the ask block's restored answer", event: "ask.answered", options: settling,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				issue, askID := seedBlockAsk(t, rig.handler, "A restored answer", "decision", transportAsk, "Which transport?")
				before := readBlockAsk(t, rig.handler, askID)
				rig.post(t, "answer the block ask", "/api/v1/asks/"+askID+"/answer", map[string]any{
					"selected": []string{"REST"}, "expected_edited_at": before.EditedAt,
				})
				deleted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
					"ops": []map[string]string{{"op": "delete", "block": "decision"}},
				}, "bob")
				if deleted.Code != http.StatusOK {
					t.Fatalf("delete the answered block: status=%d body=%s", deleted.Code, deleted.Body.String())
				}
				settleDocument(t, rig.handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
				// A row written before settlement's current rule: the retraction stands while the
				// answer survives only in the events, which the restoration answers again.
				if _, err := rig.database.Pool.Exec(context.Background(), `
					update asks
					set state = 'resolved', answer = null,
						resolution = jsonb_build_object('kind', 'retracted',
							'reason', 'removed from the document in version 3',
							'actor', jsonb_build_object('kind', 'system', 'id', 'document-settlement'), 'at', now())
					where id = $1
				`, askID); err != nil {
					t.Fatalf("seed the legacy settlement retraction: %v", err)
				}
				after := lastEventID(t, rig.database)
				restoreAskBlock(t, rig.handler, issue.PrimaryArtifactID)
				settleDocument(t, rig.handler, issue.PrimaryArtifactID, issue.Key, "after-restore")
				return anchoredEventWrite{table: "asks", id: askID, after: after}
			},
		},
	}
}

// restoreAskBlock writes the ask block back into the document, as a person undoing its deletion
// does.
func restoreAskBlock(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	restored := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
	}, "alice")
	if restored.Code != http.StatusOK {
		t.Fatalf("restore the ask block: status=%d body=%s", restored.Code, restored.Body.String())
	}
}

// postPatch sends one PATCH of the API's own routes as alice and fails the row unless it was
// taken.
func (r *anchorRig) postPatch(t *testing.T, what, target string, body any) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodPatch, target, body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

// Every writer of a state event the as-of read takes carries the anchor its own write left. The
// as-of read of a comment or an ask at a cut takes the newest state event's anchor
// (asof.CommentStateTypes, asof.AskStateTypes), so a payload a route built before its own
// transaction's anchor refresh would name at that cut a quote, an orphaned flag or a block the
// write had already taken off the row. One row per writer, each fixture reaching a successful
// call of that writer, and the test fails for a state type no row names.
func TestEveryWriterOfAnAnchoredStateEventCarriesTheAnchorTheWriteLeft(t *testing.T) {
	t.Parallel()
	rows := anchoredEventRows(t)

	named := map[string]bool{}
	for _, row := range rows {
		named[row.event] = true
	}
	for _, kind := range slices.Concat(asof.CommentStateTypes(), asof.AskStateTypes()) {
		if !named[kind] {
			t.Errorf("no row names a writer of %s, which the as-of read takes a row's state from", kind)
		}
	}

	for _, row := range rows {
		t.Run(row.writer+" ("+row.event+")", func(t *testing.T) {
			rig, world := newAnchorEventRig(t, row.options, anchorEventSpec)
			write := row.run(t, rig, world)
			requireEventCarriesTheRowsAnchor(t, rig.database, row.event, write)
		})
	}

	// The accept and the reject of a suggestion whose mark is gone answer 409 ANCHOR_ORPHANED and
	// commit the orphaning with a comment.anchor_refreshed of their own, built from the comment
	// the write read before recordOrphanedCommentAnchor set the flag: the event carries the
	// orphaned row, says the flag it read, and a cut before the 409 reads the anchor as not
	// orphaned. The reopen row below it is the one writer whose fixture needs a server of its
	// own, with the roots of The Spec configured.

	// The reopen of an issue whose approval request its close withdrew judges that request again,
	// and leaves it resolved where the document breaks the form of The Spec. The ask.resolved is
	// the reopen's own, not the close's, and the request holds no anchor: the event holds none
	// either.
	t.Run("the issue's reopen that leaves a request resolved (ask.resolved)", func(t *testing.T) {
		fault := formFaults[0]
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentSocket: true, settle: 20 * time.Millisecond})
		documents, ok := tree.deps.Docs.(*docs.Service)
		if !ok {
			t.Fatalf("the server's document service is %T, want *docs.Service", tree.deps.Docs)
		}
		issue := createFormIssue(t, tree.handler, tree.root, "A request the reopen leaves resolved", fault.document(fault.clean))
		request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil)).Ask.ID
		peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
		testcleanup.Add(t, peer.close)
		closeIssueThroughPatch(t, tree.handler, tree.database, issue.Key)
		// The document breaks the form while the issue is closed, as version 2, which the reopen
		// judges the withdrawn request against.
		closed := closedEditFixture{
			handler: tree.handler, database: tree.database, documents: documents,
			spec: issue.PrimaryArtifactID, peer: peer,
		}
		if version := settleClosedEdit(t, closed, func(document *pmdoc.Node) error {
			pmdoc.Walk(document, func(node *pmdoc.Node) bool {
				if node.Type != "requirement" {
					return true
				}
				node.Children[0].Children[0].Text = fault.broken
				return false
			})
			return nil
		}); version != 2 {
			t.Fatalf("the closed issue's settlement wrote version %d, want version 2", version)
		}
		after := lastEventID(t, tree.database)

		if reopened := dispatchRequest(t, tree.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice"); reopened.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", reopened.Code, reopened.Body.String())
		}

		requireEventCarriesTheRowsAnchor(t, tree.database, "ask.resolved",
			anchoredEventWrite{table: "asks", id: request, after: after})
	})

	for _, refusal := range []struct{ name, route string }{
		{name: "the accept's orphaning", route: "accept"},
		{name: "the reject's orphaning", route: "reject"},
	} {
		t.Run(refusal.name+" (comment.anchor_refreshed)", func(t *testing.T) {
			rig, world := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
			writeBrowserMark(t, rig.database, rig.documents, rig.spec, docs.MarkSpec{
				Kind: docs.MarkSuggestion, ID: "m-orphaned",
				Attrs: browserSuggestionAttrs("m-orphaned", "user:alice", "replace"),
			}, "beta")
			created := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.key+"/comments", map[string]any{
				"body": "Suggested.", "anchor": map[string]any{"artifact": "spec", "mark_id": "m-orphaned"},
				"actor": sessionActor(), "suggestion": map[string]string{"replace_with": "gamma"},
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("record the browser's suggestion mark: status=%d body=%s", created.Code, created.Body.String())
			}
			suggestion := decodeBody[model.Comment](t, created)
			peer := rig.peer(t)
			peer.edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
			peer.barrier(t)
			world.settle(t)
			before := databaseCut(t, rig.database)

			refused := dispatchRequest(t, rig.handler, http.MethodPost,
				"/api/v1/comments/"+suggestion.ID+"/"+refusal.route, map[string]any{}, "alice")
			if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"ANCHOR_ORPHANED"`) {
				t.Fatalf("%s a suggestion whose mark is gone: status=%d body=%s, want 409 ANCHOR_ORPHANED",
					refusal.route, refused.Code, refused.Body.String())
			}

			requireEventCarriesTheRowsAnchor(t, rig.database, "comment.anchor_refreshed",
				anchoredEventWrite{table: "comments", id: suggestion.ID})
			requireOrphanedBefore(t, rig.database, "after the 409 that orphaned the suggestion",
				"comment.anchor_refreshed", suggestion.ID, 0, false)
			world.settle(t)
			doc, absent := world.readAt(t, "/api/v1/comments/"+suggestion.ID, before)
			flag, ok := memberOf(doc, "comment", "anchor", "orphaned")
			if !ok || flag != false || namedAbsent(absent, "/comment/anchor/orphaned") {
				t.Errorf("at a cut before the 409 the anchor reads orphaned %v (held=%t), with %v absent; want false, and given",
					flag, ok, absent)
			}
		})
	}
}

// refreshEventOrphanedBefore reads the newest anchor-refresh event of kind naming the row id that
// stands after the event after: whether such an event stands at all, whether its payload carries
// orphaned_before, and the flag it carries. A refresh that changes neither the quote nor the
// orphaned flag writes no event at the base, so a row holds the two apart.
func refreshEventOrphanedBefore(t *testing.T, database *store.Store, kind, id string, after int64) (bool, bool, bool) {
	t.Helper()
	var stands bool
	var flag *bool
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) > 0, bool_or((payload->>'orphaned_before')::boolean) from (
			select payload from events
			where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
		) newest
	`, kind, id, after).Scan(&stands, &flag); err != nil {
		t.Fatalf("read the orphaned_before of the newest %s of %s: %v", kind, id, err)
	}
	if flag == nil {
		return stands, false, false
	}
	return stands, true, *flag
}

// refreshEventBlockID is the block id the newest anchor-refresh event of kind naming the row id
// after the event after names, "" for none, and whether such an event stands at all.
func refreshEventBlockID(t *testing.T, database *store.Store, kind, id string, after int64) (string, bool) {
	t.Helper()
	var stands bool
	var block *string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) > 0, max(payload->'anchor'->>'block_id') from (
			select payload from events
			where type = $1 and payload->>'id' = $2 and id > $3 order by id desc limit 1
		) newest
	`, kind, id, after).Scan(&stands, &block); err != nil {
		t.Fatalf("read the block id of the newest %s of %s: %v", kind, id, err)
	}
	if block == nil {
		return "", stands
	}
	return *block, stands
}

// requireOrphanedBefore holds the newest anchor-refresh event of the row, written after the event
// after, to carrying orphaned_before as want: the flag the refresh read on the row before it
// wrote the row again.
func requireOrphanedBefore(t *testing.T, database *store.Store, when, kind, id string, after int64, want bool) {
	t.Helper()
	stands, carried, flag := refreshEventOrphanedBefore(t, database, kind, id, after)
	if !stands || !carried || flag != want {
		t.Errorf("%s: the newest %s of %s stands (%t) and carries orphaned_before (%t) as %t; want one carrying %t, the flag the refresh read on the row",
			when, kind, id, stands, carried, flag, want)
	}
}

// A refresh event says the orphaned flag it read on the row, in the payload field orphaned_before,
// so that an as-of read can tell a restoration from a refresh that kept an orphan. The rows read
// the raw payloads the two commits write: a first orphaning carries the field as false, an
// explicit restoration of the mark carries it true, and the two refreshes that write no event at
// all at the base - a split that moves an attached anchor's block id, and a clear of an
// already-orphaned row - write one at the head.
func TestARefreshEventSaysTheOrphanedFlagItRead(t *testing.T) {
	t.Parallel()

	t.Run("a first orphaning, for a comment and for an ask", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		ask := rig.ask(t, "Is beta right?", "beta")
		before := lastEventID(t, rig.database)
		peerDeletesTheAnchoredBlock(t, rig)
		rig.settlePeerUpdates(t)

		requireOrphanedBefore(t, rig.database, "after the deletion that orphaned it",
			"comment.anchor_refreshed", comment.ID, before, false)
		requireOrphanedBefore(t, rig.database, "after the deletion that orphaned it",
			"ask.anchor_refreshed", ask.ID, before, false)
	})

	t.Run("an explicit restoration of the mark, for a comment and for an ask", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		ask := rig.ask(t, "Is beta right?", "beta")
		peer := rig.peer(t)
		peer.edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		if read := rig.readComment(t, comment.ID); read.Anchor == nil || !read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v before the restoration, want it orphaned", read.Anchor)
		}
		before := lastEventID(t, rig.database)

		// The rows' own marks come back, which is the one way an orphan attaches again.
		peer.edit(t, func(tree *pmdoc.Node) error {
			return restoreMarkedRun(tree, "beta", []pmdoc.Mark{
				{Type: string(docs.MarkComment), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(comment.Anchor.MarkID)}}},
				{Type: string(docs.MarkAsk), Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(ask.Anchor.MarkID)}}},
			})
		})
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		if read := rig.readComment(t, comment.ID); read.Anchor == nil || read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v after the restoration, want it attached again", read.Anchor)
		}

		requireOrphanedBefore(t, rig.database, "after the restoration of its mark",
			"comment.anchor_refreshed", comment.ID, before, true)
		requireOrphanedBefore(t, rig.database, "after the restoration of its mark",
			"ask.anchor_refreshed", ask.ID, before, true)
	})

	t.Run("a split that moves an attached anchor's block id", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		before := lastEventID(t, rig.database)
		peer := rig.peer(t)
		peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", "later-half") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		// The base writes no event at all here: the quote and the orphaned flag are as they were,
		// and only the block id moved.
		requireOrphanedBefore(t, rig.database, "after the split that moved its block id",
			"comment.anchor_refreshed", comment.ID, before, false)
		if moved, stands := refreshEventBlockID(t, rig.database, "comment.anchor_refreshed", comment.ID, before); stands &&
			moved != "later-half" {
			t.Errorf("the split's comment.anchor_refreshed names the block %q, want the later half's id", moved)
		}
	})

	t.Run("a clear of an already-orphaned row", func(t *testing.T) {
		rig, _ := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		comment := rig.comment(t, "On beta.", "beta", nil)
		held := *comment.Anchor.BlockID
		peer := rig.peer(t)
		// The marked words alone go first, which orphans the comment while its block stands.
		peer.edit(t, func(tree *pmdoc.Node) error { return dropMarkedRuns(tree) })
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		if read := rig.readComment(t, comment.ID); read.Anchor == nil || !read.Anchor.Orphaned {
			t.Fatalf("the comment reads %+v, want it orphaned before its block goes", read.Anchor)
		}
		before := lastEventID(t, rig.database)

		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha") })
		peer.barrier(t)
		rig.settlePeerUpdates(t)

		// The base writes no event here either: the row was orphaned already, and only the block
		// id the clear took changed.
		requireOrphanedBefore(t, rig.database, "after the block of an orphan was deleted",
			"comment.anchor_refreshed", comment.ID, before, true)
		if cleared := rig.clearEvents(t, comment.ID); !slices.Contains(cleared, held) {
			t.Errorf("the clear's events carry the cleared block ids %v, want the %q the row held among them", cleared, held)
		}
	})
}

// restoreMarkedRun writes the words a comment or an ask was written about back into the block
// they stood in, under the marks that covered them: the one edit that attaches an orphan again.
func restoreMarkedRun(tree *pmdoc.Node, words string, marks []pmdoc.Mark) error {
	for _, child := range tree.Children {
		if !strings.HasPrefix(blockText(child), "Alpha") {
			continue
		}
		child.Children = append(child.Children, &pmdoc.Node{
			Type: "text", Text: " " + words, Marks: marks,
		})
		return nil
	}
	return fmt.Errorf("the document holds no block the marks of %q stood in", words)
}
