package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const anchorEventSpec = "Intro.\n\nAlpha beta.\n\nOutro.\n"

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

func peerDeletesTheAnchoredBlock(t *testing.T, rig *anchorRig) {
	t.Helper()
	peer := rig.peer(t)
	peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
	peer.barrier(t)
}

func rowAnchor(t *testing.T, database *store.Store, table, id string) (anchorFields, bool) {
	t.Helper()
	var encoded []byte
	if err := database.Pool.QueryRow(context.Background(),
		`select anchor from `+table+` where id = $1`, id).Scan(&encoded); err != nil {
		t.Fatalf("read the anchor of the %s row %s: %v", table, id, err)
	}
	return decodeAnchorFields(t, "the "+table+" row", encoded)
}

type carriedAnchor struct {
	event   int64
	anchor  anchorFields
	carries bool
}

type kindEvent struct {
	ID      int64
	Payload []byte
}

func kindEventsAfter(t *testing.T, database *store.Store, kind, id string, after int64) []kindEvent {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, payload from events
		where type = $1 and payload->>'id' = $2 and id > $3 order by id
	`, kind, id, after)
	if err != nil {
		t.Fatalf("read the %s events of %s after the event %d: %v", kind, id, after, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[kindEvent])
	if err != nil {
		t.Fatalf("read the %s events of %s after the event %d: %v", kind, id, after, err)
	}
	if len(stored) == 0 {
		t.Fatalf("the write stored no %s of %s after the event %d", kind, id, after)
	}
	return stored
}

func requireAppendedBefore(t *testing.T, database *store.Store, id, first, then string) {
	t.Helper()
	earlier, later := kindEventsAfter(t, database, first, id, 0)[0], kindEventsAfter(t, database, then, id, 0)[0]
	if later.ID < earlier.ID {
		t.Errorf("the write appended %s as event %d and %s as event %d, want %s first", then, later.ID, first, earlier.ID, first)
	}
}

func eventAnchors(t *testing.T, database *store.Store, kind, id string, after int64) []carriedAnchor {
	t.Helper()
	stored := kindEventsAfter(t, database, kind, id, after)
	carried := make([]carriedAnchor, 0, len(stored))
	for _, event := range stored {
		var payload struct {
			Anchor json.RawMessage `json:"anchor"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the %s event %d (%s): %v", kind, event.ID, event.Payload, err)
		}
		anchor, carries := decodeAnchorFields(t, fmt.Sprintf("the %s event %d", kind, event.ID), payload.Anchor)
		carried = append(carried, carriedAnchor{event: event.ID, anchor: anchor, carries: carries})
	}
	return carried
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

func requireEventCarriesTheRowsAnchor(t *testing.T, database *store.Store, kind string, write anchoredEventWrite) {
	t.Helper()
	held, holds := rowAnchor(t, database, write.table, write.id)
	for _, event := range eventAnchors(t, database, kind, write.id, write.after) {
		switch {
		case holds != event.carries:
			t.Errorf("the %s %d of %s carries an anchor (%t) while its row holds one (%t): %s against %s",
				kind, event.event, write.id, event.carries, holds, event.anchor, held)
		case holds && event.anchor.String() != held.String():
			t.Errorf("the %s %d of %s carries %s, want %s, the anchor its write left on the row",
				kind, event.event, write.id, event.anchor, held)
		}
	}
}

func requireAnswerCarriesTheRowsAnchor(t *testing.T, database *store.Store, what, table, id string, answered *model.Anchor) {
	t.Helper()
	held, holds := rowAnchor(t, database, table, id)
	if (answered != nil) != holds {
		t.Errorf("%s of %s carries an anchor (%t) while its row holds one (%t): %+v against %s", what, id, answered != nil, holds, answered, held)
		return
	}
	if answered == nil {
		return
	}
	carried := anchorFields{Quote: answered.Quote, Orphaned: answered.Orphaned, BlockID: answered.BlockID}
	if carried.String() != held.String() {
		t.Errorf("%s of %s carries %s, want %s, the anchor its write left on the row", what, id, carried, held)
	}
}

type anchoredEventWrite struct {
	table, id string
	after     int64
}

type anchoredEventRow struct {
	writer  string
	event   string
	options testServerOptions
	run     func(t *testing.T, rig *anchorRig, world *asOfThreadWorld) anchoredEventWrite
}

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
				return anchoredEventWrite{table: "comments", id: decodeBody[model.Comment](t, answered).ID}
			},
		},
		{
			writer: "the body edit", event: "comment.edited", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
				edited := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/comments/"+comment.ID,
					map[string]any{"body": "On beta, rewritten."}, "alice")
				if edited.Code != http.StatusOK {
					t.Fatalf("edit the comment's body: status=%d body=%s", edited.Code, edited.Body.String())
				}
				requireAnswerCarriesTheRowsAnchor(t, rig.database, "the PATCH answer", "comments", comment.ID,
					decodeBody[model.Comment](t, edited).Anchor)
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
				answered := deleteThreadComment(t, rig.handler, comment.ID, "alice")
				requireAnswerCarriesTheRowsAnchor(t, rig.database, "the DELETE answer", "comments", comment.ID, answered.Anchor)
				return anchoredEventWrite{table: "comments", id: comment.ID}
			},
		},
		{
			writer: "the route's refresh event", event: "comment.anchor_refreshed", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				comment := rig.comment(t, "On beta.", "beta", nil)
				peerDeletesTheAnchoredBlock(t, rig)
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
			writer: "the issue's close, after a peer's edit its settlement missed", event: "ask.resolved", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, world *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				rig.edit(t, "write an ask block the close withdraws", map[string]any{"op": "insert", "after": "end", "markdown": closingDecisionBlock})
				peer := rig.peer(t)
				gate := &settleGate{API: world.served.deps.Docs, settled: make(chan struct{}), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(gate.release) })
				testcleanup.Add(t, release)
				world.served.deps.Docs = gate

				closed := startJSONRequest(t, testwait.Context(t), rig.handler, http.MethodPatch,
					"/api/v1/issues/"+rig.key, map[string]any{"status": "done"})
				testwait.Receive(t, "the close to settle the issue's documents", gate.settled)
				peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
				peer.barrier(t)
				release()
				if answer := testwait.Receive(t, "the close to answer once the peer's deletion reached the room", closed); answer.Code != http.StatusOK {
					t.Fatalf("close the issue: status=%d body=%s", answer.Code, answer.Body.String())
				}
				return anchoredEventWrite{table: "asks", id: ask.ID}
			},
		},
		{
			writer: "the issue's reopen, after a peer's edit while it was closed", event: "ask.opened", options: peerOptions,
			run: func(t *testing.T, rig *anchorRig, _ *asOfThreadWorld) anchoredEventWrite {
				ask := rig.ask(t, "Is beta right?", "beta")
				rig.edit(t, "write an ask block the close withdraws and the reopen restores",
					map[string]any{"op": "insert", "after": "end", "markdown": closingDecisionBlock})
				peer := rig.peer(t)
				rig.postPatch(t, "close the issue", "/api/v1/issues/"+rig.key, map[string]any{"status": "done"})
				peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
				peer.barrier(t)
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

func restoreAskBlock(t *testing.T, handler http.Handler, artifactID string) {
	t.Helper()
	restored := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
	}, "alice")
	if restored.Code != http.StatusOK {
		t.Fatalf("restore the ask block: status=%d body=%s", restored.Code, restored.Body.String())
	}
}

func (r *anchorRig) postPatch(t *testing.T, what, target string, body any) {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodPatch, target, body, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
	}
}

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

func requireOrphanedBefore(t *testing.T, database *store.Store, when, kind, id string, after int64, want bool) {
	t.Helper()
	stands, carried, flag := refreshEventOrphanedBefore(t, database, kind, id, after)
	if !stands || !carried || flag != want {
		t.Errorf("%s: the newest %s of %s stands (%t) and carries orphaned_before (%t) as %t; want one carrying %t, the flag the refresh read on the row",
			when, kind, id, stands, carried, flag, want)
	}
}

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

		requireOrphanedBefore(t, rig.database, "after the block of an orphan was deleted",
			"comment.anchor_refreshed", comment.ID, before, true)
		if cleared := rig.clearEvents(t, comment.ID); !slices.Contains(cleared, held) {
			t.Errorf("the clear's events carry the cleared block ids %v, want the %q the row held among them", cleared, held)
		}
	})
}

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

type markReadGate struct {
	docs.API
	read    chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *markReadGate) VerifyMark(ctx context.Context, artifactID string, kind docs.MarkKind, id string) (docs.Anchored, error) {
	anchored, err := g.API.VerifyMark(ctx, artifactID, kind, id)
	g.once.Do(func() {
		close(g.read)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return anchored, err
}

const closingDecisionBlock = ":::ask{#closing-decision urgency=\"high\" multiple=\"false\"}\nShip it now?\n:::\n"

type settleGate struct {
	docs.API
	settled chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *settleGate) SettleIssueDocuments(ctx context.Context, issueKey string) error {
	err := g.API.SettleIssueDocuments(ctx, issueKey)
	g.once.Do(func() {
		close(g.settled)
		select {
		case <-g.release:
		case <-ctx.Done():
		}
	})
	return err
}

func TestACreateFromAMarkIDTakesTheBlockAPeerMovedTheMarkTo(t *testing.T) {
	t.Parallel()
	const markID, moved = "m-browser", "later-half"
	anchor := map[string]any{"artifact": "spec", "mark_id": markID}
	for _, create := range []struct {
		name, route, table, event, refreshed string
		kind                                 docs.MarkKind
		body                                 map[string]any
	}{
		{name: "a comment", route: "comments", table: "comments", event: "comment.created", refreshed: "comment.anchor_refreshed",
			kind: docs.MarkComment, body: map[string]any{"body": "On beta.", "anchor": anchor}},
		{name: "an ask", route: "asks", table: "asks", event: "ask.opened", refreshed: "ask.anchor_refreshed",
			kind: docs.MarkAsk, body: map[string]any{"question": "Is beta right?", "anchor": anchor}},
	} {
		t.Run(create.name, func(t *testing.T) {
			rig, world := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
			writeBrowserMark(t, rig.database, rig.documents, rig.spec, docs.MarkSpec{
				Kind: create.kind, ID: markID, By: model.Actor{Kind: "user", ID: "alice"},
			}, "beta")
			held := rig.blockID(t, "Alpha beta.")
			peer := rig.peer(t)
			gate := &markReadGate{API: world.served.deps.Docs, read: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(gate.release) })
			testcleanup.Add(t, release)
			world.served.deps.Docs = gate

			created := startJSONRequest(t, testwait.Context(t), rig.handler, http.MethodPost,
				"/api/v1/issues/"+rig.key+"/"+create.route, create.body)
			testwait.Receive(t, "the create to read the browser's mark", gate.read)
			peer.edit(t, func(tree *pmdoc.Node) error { return splitPeerBlock(tree, "beta", moved) })
			peer.barrier(t)
			release()
			answer := testwait.Receive(t, "the create to answer once the peer's split reached the room", created)
			if answer.Code != http.StatusCreated {
				t.Fatalf("create %s from the browser's mark: status=%d body=%s", create.name, answer.Code, answer.Body.String())
			}
			written := decodeBody[struct {
				ID     string        `json:"id"`
				Anchor *model.Anchor `json:"anchor"`
			}](t, answer)

			if written.Anchor == nil || written.Anchor.BlockID == nil || *written.Anchor.BlockID != moved {
				t.Errorf("the 201 answer carries the anchor %+v, want block_id %q, the half the peer's split moved the mark to from %q",
					written.Anchor, moved, held)
			}
			if row, holds := rowAnchor(t, rig.database, create.table, written.ID); !holds || row.BlockID == nil || *row.BlockID != moved {
				t.Errorf("the %s row holds %s, want block_id %q", create.table, row, moved)
			}
			for _, event := range eventAnchors(t, rig.database, create.event, written.ID, 0) {
				if !event.carries || event.anchor.BlockID == nil || *event.anchor.BlockID != moved {
					t.Errorf("the %s event %d carries %s, want block_id %q", create.event, event.event, event.anchor, moved)
				}
			}
			requireAppendedBefore(t, rig.database, written.ID, create.event, create.refreshed)
		})
	}

	t.Run("a comment whose block the peer deleted", func(t *testing.T) {
		rig, world := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		writeBrowserMark(t, rig.database, rig.documents, rig.spec, docs.MarkSpec{
			Kind: docs.MarkComment, ID: markID, By: model.Actor{Kind: "user", ID: "alice"},
		}, "beta")
		held := rig.blockID(t, "Alpha beta.")
		peer := rig.peer(t)
		gate := &markReadGate{API: world.served.deps.Docs, read: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(gate.release) })
		testcleanup.Add(t, release)
		world.served.deps.Docs = gate

		created := startJSONRequest(t, testwait.Context(t), rig.handler, http.MethodPost,
			"/api/v1/issues/"+rig.key+"/comments", map[string]any{"body": "On beta.", "anchor": anchor})
		testwait.Receive(t, "the create to read the browser's mark", gate.read)
		peer.edit(t, func(tree *pmdoc.Node) error { return dropPeerBlock(tree, "Alpha ") })
		peer.barrier(t)
		release()
		answer := testwait.Receive(t, "the create to answer once the peer's deletion reached the room", created)
		if answer.Code != http.StatusCreated {
			t.Fatalf("create the comment from the browser's mark: status=%d body=%s", answer.Code, answer.Body.String())
		}
		written := decodeBody[struct {
			ID     string        `json:"id"`
			Anchor *model.Anchor `json:"anchor"`
		}](t, answer)

		if row, holds := rowAnchor(t, rig.database, "comments", written.ID); !holds || row.BlockID != nil || !row.Orphaned {
			t.Errorf("the comments row holds %s, want it orphaned and naming no block", row)
		}
		rig.requireCleared(t, "after the create whose refresh cleared the block id", "comments", written.ID, held)
		requireAnswerCarriesTheRowsAnchor(t, rig.database, "the 201 answer", "comments", written.ID, written.Anchor)
		requireEventCarriesTheRowsAnchor(t, rig.database, "comment.created", anchoredEventWrite{table: "comments", id: written.ID})
		requireAppendedBefore(t, rig.database, written.ID, "comment.created", "comment.anchor_refreshed")
		if cleared := rig.clearEvents(t, written.ID); !slices.Contains(cleared, held) {
			t.Errorf("the comment's events record the clears %v, want one of %q", cleared, held)
		}
	})

	t.Run("an ask whose block the peer deleted, closed before the block comes back", func(t *testing.T) {
		rig, world := newAnchorEventRig(t, testServerOptions{settle: time.Hour, documentSocket: true}, anchorEventSpec)
		writeBrowserMark(t, rig.database, rig.documents, rig.spec, docs.MarkSpec{
			Kind: docs.MarkAsk, ID: markID, By: model.Actor{Kind: "user", ID: "alice"},
		}, "beta")
		held := rig.blockID(t, "Alpha beta.")
		peer := rig.peer(t)
		gate := &markReadGate{API: world.served.deps.Docs, read: make(chan struct{}), release: make(chan struct{})}
		release := sync.OnceFunc(func() { close(gate.release) })
		testcleanup.Add(t, release)
		world.served.deps.Docs = gate

		created := startJSONRequest(t, testwait.Context(t), rig.handler, http.MethodPost,
			"/api/v1/issues/"+rig.key+"/asks", map[string]any{"question": "Is beta right?", "anchor": anchor})
		testwait.Receive(t, "the create to read the browser's mark", gate.read)
		var deleted *pmdoc.Node
		peer.edit(t, func(tree *pmdoc.Node) error {
			index, block, err := peerBlock(tree, "Alpha ")
			if err != nil {
				return err
			}
			deleted = block
			replaceChild(tree, index)
			return nil
		})
		peer.barrier(t)
		release()
		answer := testwait.Receive(t, "the create to answer once the peer's deletion reached the room", created)
		if answer.Code != http.StatusCreated {
			t.Fatalf("create the ask from the browser's mark: status=%d body=%s", answer.Code, answer.Body.String())
		}
		written := decodeBody[struct {
			ID     string        `json:"id"`
			Anchor *model.Anchor `json:"anchor"`
		}](t, answer)

		var stored, latest int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select (select (anchor->>'version')::int from asks where id = $1),
				(select max(number) from artifact_versions where artifact_id = $2)
		`, written.ID, rig.spec).Scan(&stored, &latest); err != nil {
			t.Fatalf("read the ask's stored anchor version and the document's latest version: %v", err)
		}
		if stored != latest || written.Anchor == nil || written.Anchor.Version != latest {
			t.Errorf("the ask's row stores anchor version %d and the 201 answer carries %+v, want version %d, the one the create's snapshot wrote",
				stored, written.Anchor, latest)
		}
		if row, holds := rowAnchor(t, rig.database, "asks", written.ID); !holds || row.BlockID != nil || !row.Orphaned {
			t.Errorf("the asks row holds %s, want it orphaned and naming no block", row)
		}
		rig.requireCleared(t, "after the create whose refresh cleared the block id", "asks", written.ID, held)
		requireEventCarriesTheRowsAnchor(t, rig.database, "ask.opened", anchoredEventWrite{table: "asks", id: written.ID})
		requireAppendedBefore(t, rig.database, written.ID, "ask.opened", "ask.anchor_refreshed")
		if cleared := rig.clearEvents(t, written.ID); !slices.Contains(cleared, held) {
			t.Errorf("the ask's events record the clears %v, want one of %q", cleared, held)
		}

		rig.post(t, "resolve the ask", "/api/v1/asks/"+written.ID+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Decided elsewhere."})
		peer.edit(t, func(tree *pmdoc.Node) error {
			index, intro, err := peerBlock(tree, "Intro")
			if err != nil {
				return err
			}
			replaceChild(tree, index, intro, deleted)
			return nil
		})
		peer.barrier(t)
		rig.settlePeerUpdates(t)
		placed := rig.blockID(t, "Alpha beta.")
		if row, holds := rowAnchor(t, rig.database, "asks", written.ID); !holds || row.BlockID == nil || *row.BlockID != placed {
			t.Errorf("after the block came back and the settlement ran, the closed ask's row holds %s, want block_id %q, the block holding its mark",
				row, placed)
		}
	})
}
