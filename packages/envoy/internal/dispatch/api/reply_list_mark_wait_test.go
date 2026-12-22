package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// An index that changes a block a reply names marks the reply's comment list under the list's
// watermark row (refs.ItemIndexing.Queue), which a writer of the list holds to its commit. Each
// writer below holds no lock the list's other writers take first, so the mark is a try: here a
// transaction holds the list's watermark row past five seconds, as a mention sender of an earlier
// build holds it to its commit, and each writer's transaction that meets it rolls back, waits for
// the row outside any transaction (store.Pool.WaitForRefusedTry) and writes again once the row is
// let go (storetest.Invocation.MovedWait).

// heldReplyList holds the watermark row of issueKey's comment list.
func heldReplyList(issueKey string) storetest.InvocationHold {
	return storetest.InvocationRows(`select 1 from comment_watermarks where issue_key = '` + issueKey + `' for update`)
}

// The reconciliation of an ask whose block index is owed rewrites the part a reply names
// (refs.IndexOwedItemBlocks): its stored excerpt is one an older build cut.
func TestTheReconciliationOfAnOwedAskWaitsForAHeldReplyListOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the package's tests beside it could stretch.
	const application = "reply-list-reconcile"
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "MARKRECON", "A held reply list", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Which day do we ship?",
		map[string]string{"label": "Monday", "description": "Ship at the start of the week."},
		map[string]string{"label": "Tuesday"})
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Monday works for us.", "ask_id": ask.ID, "reply_to_block": "b2",
	}, "alice")
	ctx := context.Background()
	if tag, err := database.Pool.Exec(ctx, `update ask_blocks set excerpt = 'As an older build cut it.' where ask_id = $1::uuid and block_id = 'b2'`,
		ask.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write b2 of ask %s as an older build cut it: %s, %v", ask.ID, tag, err)
	}
	if tag, err := database.Pool.Exec(ctx, `update ask_block_state set body_sha256 = 'an older build''s sum', owed_at = now() where ask_id = $1::uuid`,
		ask.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("owe ask %s its block index: %s, %v", ask.ID, tag, err)
	}
	storetest.RecordInvocationWrites(t, database, "ask_blocks")
	named := storetest.InvocationStore(t, database, application)
	err, invocation := storetest.WitnessInvocation(t, database, application, heldReplyList(issue.Key), func(ctx context.Context) error {
		indexed, err := refs.IndexOwedItemBlocks(ctx, named.Pool, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask.ID}, testOrigins)
		if err == nil && !indexed {
			t.Errorf("the reconciliation indexed nothing of ask %s, which owed its index", ask.ID)
		}
		return err
	})
	if err != nil {
		t.Fatalf("the reconciliation of ask %s: %v", ask.ID, err)
	}
	invocation.RequireMovedWait(t)
}

// The boot's restoration of a decided ask's wording writes the question part a reply names
// (docs.Service.RestoreDecidedWordings).
func TestTheRestorationOfADecidedWordingWaitsForAHeldReplyListOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the package's tests beside it could stretch.
	const application = "reply-list-restore"
	handler, database := newInteractionHandler(t, nil)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "MARKREST", "A held reply list", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Ship on Monday?",
		map[string]string{"label": "Yes", "description": "Monday."},
		map[string]string{"label": "No", "description": "Later."})
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the question.", "ask_id": ask.ID, "reply_to_block": "b1",
	}, "alice")
	answerPartAsk(t, handler, ask, "alice", []string{"Yes"}, "")
	rewordAsAnEarlierRelease(t, database, issue.Key, ask, "Ship on Tuesday?",
		[]model.AskOption{{Label: "Tuesday", Description: "Ship it."}, {Label: "No", Description: "Later."}})
	if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool, refs.OwedItemBlock{Kind: refs.ItemAsk, ID: ask.ID}, testOrigins); err != nil || !indexed {
		t.Fatalf("the reconciliation indexed the reworded ask = %v (%v), want it indexed", indexed, err)
	}
	storetest.RecordInvocationWrites(t, database, "asks", "ask_blocks")
	named := storetest.InvocationStore(t, database, application)
	restoring := docs.New(docs.Deps{Store: named, Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = restoring.Shutdown(context.Background()) })
	err, invocation := storetest.WitnessInvocation(t, database, application, heldReplyList(issue.Key), func(ctx context.Context) error {
		restored, _, err := restoring.RestoreDecidedWordings(ctx)
		if err == nil && restored != 1 {
			t.Errorf("the restoration restored %d asks, want the one ask", restored)
		}
		return err
	})
	if err != nil {
		t.Fatalf("the restoration: %v", err)
	}
	invocation.RequireMovedWait(t)
}

// replyListServer is a server whose every connection, its document service's too, shows
// application, so a witness follows each backend a request of it runs on.
func replyListServer(t *testing.T, application string) (http.Handler, *store.Store) {
	t.Helper()
	var named *store.Store
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		named = storetest.InvocationStore(t, database, application)
		service := docs.New(docs.Deps{Store: named, Origins: testOrigins, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		return service
	}, func(input *DepsInput) { input.Store = named })
	return handler, database
}

// An edit of an ask's question rewrites the question part a reply names (rewordAsk).
func TestAnAskEditWaitsForAHeldReplyListOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the package's tests beside it could stretch.
	const application = "reply-list-ask-edit"
	handler, database := replyListServer(t, application)
	issue := createInteractionIssue(t, handler, "MARKEDIT", "A held reply list", "A spec")
	ask := createPartAsk(t, handler, issue.Key, "Which day do we ship?",
		map[string]string{"label": "Monday"}, map[string]string{"label": "Tuesday"})
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On the question.", "ask_id": ask.ID, "reply_to_block": "b1",
	}, "alice")
	storetest.RecordInvocationWrites(t, database, "asks")
	edited, invocation := storetest.WitnessInvocation(t, database, application, heldReplyList(issue.Key), func(context.Context) *httptest.ResponseRecorder {
		return sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
			"actor": sessionActor(), "question": "Which day of the week do we ship?",
		})
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("edit the ask: status=%d body=%s", edited.Code, edited.Body.String())
	}
	invocation.RequireMovedWait(t)
}

// A delete of a comment clears its body, which removes the block a reply names (deleteCommentAs).
func TestACommentDeleteWaitsForAHeldReplyListOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the package's tests beside it could stretch.
	const application = "reply-list-delete"
	handler, database := replyListServer(t, application)
	issue := createInteractionIssue(t, handler, "MARKDEL", "A held reply list", "A spec")
	parent := createReferenceAPIComment(t, handler, issue.Key, "Alpha.\n\nBeta.")
	createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On beta.", "reply_to": parent.ID, "reply_to_block": "b2",
	}, "alice")
	storetest.RecordInvocationWrites(t, database, "comments")
	deleted, invocation := storetest.WitnessInvocation(t, database, application, heldReplyList(issue.Key), func(context.Context) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+parent.ID, nil, "alice")
	})
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete the comment: status=%d body=%s", deleted.Code, deleted.Body.String())
	}
	invocation.RequireMovedWait(t)
}
