//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Every writer of an ask's answer state writes it on the ask's node first (asks.Settle), and the
// asks row is the projection of what it wrote. After each writer the
// node's answer_state, its answer's words, selection and time, its answered_by and decided_by, and
// its resolution read what the row reads, the answer_state carrying the event that write appended
// as its cause. The writers: the answer route, a change of the answer, the resolve route, the
// decline route, each of them again through PUT /api/v2/asks/{id}/state (putAskStateV2), an
// issue's close (its withdrawal) and its reopen, the reopen's resolution of an approval request
// whose documents break the form of The Spec, the approval carry's answer of an open approval
// request, and settlement's retraction of an ask whose block left its document and its restoration
// when the block comes back.
func TestEveryWriterOfAnAnswerWritesItOnTheNode(t *testing.T) {
	t.Parallel()
	t.Run("the ask routes and an issue's close and reopen", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "NODE", "Answers on the node", "A spec")

		answered := createChangeableAsk(t, handler, issue.Key)
		first := answerAskForChange(t, handler, answered.ID, "alice", "Ship", nil)
		requireTheAnswerOnTheNode(t, database, "the answer route", answered.ID, "ask.answered")
		firstAt := timestampValue(first.Answer.At)
		answerAskForChange(t, handler, answered.ID, "alice", "Hold", &firstAt)
		requireTheAnswerOnTheNode(t, database, "a change of the answer", answered.ID, "ask.answered")

		resolved := createChangeableAsk(t, handler, issue.Key)
		if response := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+resolved.ID+"/resolve", map[string]any{
			"kind": "resolved", "reason": "Settled in the thread.", "actor": sessionActor(),
		}); response.Code != http.StatusOK {
			t.Fatalf("resolve the ask: status=%d body=%s", response.Code, response.Body.String())
		}
		requireTheAnswerOnTheNode(t, database, "the resolve route", resolved.ID, "ask.resolved")

		declined := createChangeableAsk(t, handler, issue.Key)
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+declined.ID+"/decline",
			map[string]any{"note": "Not mine to answer."}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("decline the ask: status=%d body=%s", response.Code, response.Body.String())
		}
		requireTheAnswerOnTheNode(t, database, "the decline route", declined.ID, "ask.resolved")

		// PUT /api/v2/asks/{id}/state, the successor of the answer, resolve and decline routes, writes
		// through the same writers (recordAnswer, recordResolution, recordDecline), on the node first.
		state := func(what, askID string, body map[string]any) model.Ask {
			t.Helper()
			response := dispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
			}
			return decodeBody[model.Ask](t, response)
		}
		answeredV2 := createChangeableAsk(t, handler, issue.Key)
		firstV2 := state("PUT /api/v2/asks/{id}/state answered", answeredV2.ID,
			map[string]any{"state": "answered", "selected": []string{"Ship"}, "expected_edited_at": nil})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state answered", answeredV2.ID, "ask.answered")
		if firstV2.Answer == nil {
			t.Fatalf("PUT /api/v2/asks/{id}/state answered answers no answer")
		}
		state("PUT /api/v2/asks/{id}/state answered, a change", answeredV2.ID, map[string]any{
			"state": "answered", "selected": []string{"Hold"}, "expected_edited_at": nil,
			"expected_answer_at": timestampValue(firstV2.Answer.At),
		})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state answered, a change", answeredV2.ID, "ask.answered")
		resolvedV2 := createChangeableAsk(t, handler, issue.Key)
		state("PUT /api/v2/asks/{id}/state resolved", resolvedV2.ID, map[string]any{"state": "resolved", "reason": "Settled in the thread."})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state resolved", resolvedV2.ID, "ask.resolved")
		declinedV2 := createChangeableAsk(t, handler, issue.Key)
		state("PUT /api/v2/asks/{id}/state declined", declinedV2.ID, map[string]any{"state": "declined", "reason": "Not mine to answer."})
		requireTheAnswerOnTheNode(t, database, "PUT /api/v2/asks/{id}/state declined", declinedV2.ID, "ask.resolved")

		withdrawn := createChangeableAsk(t, handler, issue.Key)
		closeIssue(t, handler, issue.Key)
		requireTheAnswerOnTheNode(t, database, "an issue's close", withdrawn.ID, "ask.resolved")
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", response.Code, response.Body.String())
		}
		requireTheAnswerOnTheNode(t, database, "an issue's reopen", withdrawn.ID, "ask.opened")
		requireTheAnswerOnTheNode(t, database, "the answered ask beside the reopen", answered.ID, "ask.answered")
	})

	t.Run("a reopen that leaves an approval request resolved for the form of The Spec", func(t *testing.T) {
		// The request opens over a clean spec, and a browser edit breaks the form of the spec while
		// the issue is closed, at version 2. The reopen judges the request at version 2 and leaves
		// it resolved, with the findings as its reason, in the reopener's name
		// (prepareRestoration): its node holds that resolution under the reopen's ask.resolved,
		// and no answer.
		fault := formFaults[0]
		tree := newSpecFormTree(t, testServerOptions{specRoots: "ACME-1", documentSocket: true, settle: 20 * time.Millisecond})
		documents := tree.deps.Docs.(*docs.Service)
		issue := createFormIssue(t, tree.handler, tree.root, "A request the reopen leaves resolved", fault.document(fault.clean))
		request := requireFormRequestOpened(t, requestFormApproval(t, tree.handler, issue.PrimaryArtifactID, nil)).Ask.ID
		peer := connectBrowserPeer(t, documents, issue.PrimaryArtifactID)
		closeIssueThroughPatch(t, tree.handler, tree.database, issue.Key)
		closed := closedEditFixture{handler: tree.handler, database: tree.database, documents: documents, spec: issue.PrimaryArtifactID, peer: peer}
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
		seq := lastIssueSeq(t, tree.database, issue.Key)
		if response := dispatchRequest(t, tree.handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", response.Code, response.Body.String())
		}
		requireLeftResolved(t, tree.handler, tree.database, issue.Key, seq, request, strings.Join(fault.lines(2), "\n"), model.Actor{Kind: "user", ID: "alice"})
		requireTheAnswerOnTheNode(t, tree.database, "a reopen's resolution of an approval request for the form", request, "ask.resolved")
	})

	t.Run("the approval carry", func(t *testing.T) {
		// The carry that answers an open approval request here is the restore's: the agent's undo
		// of its edit holds the approved text. (A person's answer writes one version, its block's
		// kept state alone, which R5's case carries; this document holds no ask block.)
		handler, database, _ := settlingCarryDocuments(t, 20*time.Millisecond)
		issue := createInteractionIssue(t, handler, "TEST", "The carry's answer on the node", "A spec\n")
		reviewDocument(t, handler, issue.PrimaryArtifactID, "alice", "approved", "")
		reviseDocument(t, handler, issue.PrimaryArtifactID, "A spec", "A revised spec", 2)
		request := requestApproval(t, handler, issue.PrimaryArtifactID)
		reviseDocument(t, handler, issue.PrimaryArtifactID, "A revised spec", "A spec", 3)
		requireReviewCarriedWith(t, handler, issue.PrimaryArtifactID, 3, 1, restoreSentence(1), &request.ID)
		requireTheAnswerOnTheNode(t, database, "the approval carry's answer", request.ID, "ask.answered")
	})

	t.Run("settlement's retraction and restoration", func(t *testing.T) {
		handler, database, documentService := blockAskHandlerWithDocuments(t)
		issue, askID := seedBlockAsk(t, handler, "A block ask retracted and restored", "decision", transportAsk, "Which transport?")
		removeBlockAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "decision")
		settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
		requireTheAnswerOnTheNode(t, database, "settlement's retraction", askID, "ask.resolved")
		if restored := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}},
		}, "alice"); restored.Code != http.StatusOK {
			t.Fatalf("restore the ask block: status=%d body=%s", restored.Code, restored.Body.String())
		}
		settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-restore")
		requireTheAnswerOnTheNode(t, database, "settlement's restoration", askID, "ask.opened")
	})
}
