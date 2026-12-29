//go:build testhooks

package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
