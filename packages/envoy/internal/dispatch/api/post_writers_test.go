package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// postWriter is one writer of a post or of what a post holds: a route, by its method and pattern
// as the route table serves it, or a background writer, whose method is empty and whose pattern
// names it. drive makes it write once on rig, through a real request or one run of the job.
type postWriter struct {
	method, pattern string
	drive           func(t *testing.T, rig *releaseOneRig)
}

func (writer postWriter) name() string {
	return strings.TrimSpace(writer.method + " " + writer.pattern)
}

// postWriters is every route that writes a comment, a message, a broadcast, an attempt, a take, a
// withdrawal, an answer or a dismissal, at each version it serves, and every background writer
// of a post. TestReleaseOneWritesNoMessage drives each once.
var postWriters = []postWriter{
	{http.MethodPost, "/api/v1/issues/{key}/comments", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "a comment mentioning s-alpha", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", mentioning("A comment of the capture", "session:s-alpha")))
	}},
	{http.MethodPost, "/api/v2/issues/{key}/comments", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "a comment mentioning the role", rig.alice(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/comments", mentioning("A comment of the capture", "role:"+releaseOneRole)))
	}},
	{http.MethodPost, "/api/v2/issues/{key}/notice-comments", func(t *testing.T, rig *releaseOneRig) {
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, rig.daemon.presenting(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/notice-comments", releaseOneDaemonToken, map[string]any{
			"body": inventoryBody("A notice of the capture") + "\n\n<!-- legion-outbox:7 -->", "actor": sessionActorOf(legionDaemonSessionPrefix + releaseOneProject),
		}))
		rig.answered(t, "the daemon's notice", response)
	}},
	{http.MethodPost, "/api/v1/artifacts/{id}/comments", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "a document comment", rig.alice(t, http.MethodPost, "/api/v1/artifacts/"+rig.document+"/comments", mentioning("A document comment of the capture", "session:s-beta")))
	}},
	{http.MethodPost, "/api/v2/artifacts/{id}/comments", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "a document comment", rig.alice(t, http.MethodPost, "/api/v2/artifacts/"+rig.document+"/comments", mentioning("A document comment of the capture", "role:"+releaseOneRole)))
	}},
	{http.MethodPatch, "/api/v1/comments/{id}", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the comment's edit", rig.alice(t, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": inventoryBody("An edited comment")}))
	}},
	{http.MethodPatch, "/api/v2/comments/{id}", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the comment's edit", rig.alice(t, http.MethodPatch, "/api/v2/comments/"+comment, map[string]any{"body": inventoryBody("An edited comment")}))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/body", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		_, etag := commentBodyRead(t, rig.handler, comment)
		rig.answered(t, "the comment's body", putCommentBody(t, rig.handler, comment, []string{etag}, map[string]any{"body": inventoryBody("A body put")}))
	}},
	{http.MethodDelete, "/api/v1/comments/{id}", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "session:s-alpha")
		rig.sent(t, comment)
		rig.answered(t, "the comment's delete", rig.alice(t, http.MethodDelete, "/api/v1/comments/"+comment, nil))
	}},
	{http.MethodDelete, "/api/v2/comments/{id}", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the comment's delete", rig.alice(t, http.MethodDelete, "/api/v2/comments/"+comment, nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/accept", func(t *testing.T, rig *releaseOneRig) {
		suggestion := rig.suggestion(t)
		rig.answered(t, "the suggestion's accept", rig.alice(t, http.MethodPost, "/api/v1/comments/"+suggestion+"/accept", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/reject", func(t *testing.T, rig *releaseOneRig) {
		suggestion := rig.suggestion(t)
		rig.answered(t, "the suggestion's reject", rig.alice(t, http.MethodPost, "/api/v1/comments/"+suggestion+"/reject", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/resolve", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the thread's resolve", rig.alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/reopen", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the thread's resolve", rig.alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil))
		rig.answered(t, "the thread's reopen", rig.alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/reopen", nil))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/state", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the thread's state", rig.alice(t, http.MethodPut, "/api/v2/comments/"+comment+"/state", map[string]any{"state": "resolved"}))
	}},
	{http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the thread's follow", rig.alice(t, http.MethodPut, "/api/v1/comments/"+comment+"/followers/s-beta", nil))
	}},
	{http.MethodDelete, "/api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "")
		rig.answered(t, "the thread's follow", rig.alice(t, http.MethodPut, "/api/v1/comments/"+comment+"/followers/s-beta", nil))
		rig.answered(t, "the thread's unfollow", rig.alice(t, http.MethodDelete, "/api/v1/comments/"+comment+"/followers/s-beta", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/reply", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "session:s-alpha")
		rig.sent(t, comment)
		rig.answered(t, "s-alpha's reply to the mention", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/reply", sessionAnswer("s-alpha", "The mention, answered")))
	}},
	{http.MethodPost, "/api/v2/comments/{id}/replies", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "session:s-alpha")
		rig.sent(t, comment)
		rig.answered(t, "s-alpha's reply to the mention", bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/comments/"+comment+"/replies", sessionAnswer("s-alpha", "The mention, answered")))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/deliveries", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "session:s-alpha")
		rig.sent(t, comment)
		rig.answered(t, "the mention's Retry", rig.alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries", map[string]any{"delivery": "steer", "target": "session:s-alpha"}))
	}},
	{http.MethodPost, "/api/v2/comments/{id}/deliveries", func(t *testing.T, rig *releaseOneRig) {
		comment := rig.comment(t, "session:s-alpha")
		rig.sent(t, comment)
		rig.answered(t, "the mention's Retry", rig.alice(t, http.MethodPost, "/api/v2/comments/"+comment+"/deliveries", map[string]any{"delivery": "steer", "target": "session:s-alpha"}))
	}},
	{http.MethodPost, "/api/v1/issues/{key}/messages", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "an issue message to the role", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
			"body": inventoryBody("An issue message of the capture"), "target": "role:" + releaseOneRole, "delivery": "steer",
		}))
	}},
	{http.MethodPost, "/api/v2/issues/{key}/messages", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "a reply to the moved issue message", rig.alice(t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/messages", map[string]any{
			"body": inventoryBody("A reply in a moved thread"), "in_reply_to": rig.movedPost(t, storetest.ShapeIssueMessage),
		}))
	}},
	{http.MethodPost, "/api/v1/agents/{session_id}/messages", func(t *testing.T, rig *releaseOneRig) {
		rig.sent(t, rig.direct(t, "s-alpha", "steer"))
	}},
	{http.MethodPost, "/api/v2/agents/{session_id}/messages", func(t *testing.T, rig *releaseOneRig) {
		root := rig.direct(t, "s-alpha", "steer")
		reply := rig.answeredID(t, "a reply in the direct conversation", rig.alice(t, http.MethodPost, "/api/v2/agents/s-alpha/messages", map[string]any{
			"body": inventoryBody("A reply in a direct conversation"), "delivery": "steer", "in_reply_to": root,
		}))
		rig.sent(t, reply)
	}},
	{http.MethodPost, "/api/v1/agents/{session_id}/comments", func(t *testing.T, rig *releaseOneRig) {
		post := rig.directPost(t, "v1", "s-alpha", nil)
		rig.sent(t, post)
		rig.keep(frameDirectPost, post)
	}},
	{http.MethodPost, "/api/v2/agents/{session_id}/comments", func(t *testing.T, rig *releaseOneRig) {
		root := rig.directPost(t, "v1", "s-alpha", nil)
		reply := rig.directPost(t, "v2", "s-alpha", &root)
		rig.sent(t, reply)
		rig.keep(frameDirectReply, reply)
	}},
	{http.MethodPost, "/api/v1/comments/{id}/direct-replies", func(t *testing.T, rig *releaseOneRig) {
		post := rig.directPost(t, "v1", "s-alpha", nil)
		rig.sent(t, post)
		rig.answered(t, "s-alpha's direct reply", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies", sessionAnswer("s-alpha", "The direct post, answered")))
	}},
	{http.MethodPost, "/api/v2/comments/{id}/direct-replies", func(t *testing.T, rig *releaseOneRig) {
		post := rig.directPost(t, "v1", "s-alpha", nil)
		rig.sent(t, post)
		rig.answered(t, "s-alpha's error report", bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies",
			map[string]any{"actor": sessionActorOf("s-alpha"), "attempt": 1, "error": "the session could not take it"}))
	}},
	{http.MethodPatch, "/api/v1/messages/{id}", func(t *testing.T, rig *releaseOneRig) {
		rig.answered(t, "the moved issue message's edit", rig.alice(t, http.MethodPatch, "/api/v1/messages/"+rig.movedPost(t, storetest.ShapeIssueMessage),
			map[string]any{"body": inventoryBody("A moved issue message, edited")}))
	}},
	{http.MethodPatch, "/api/v2/messages/{id}", func(t *testing.T, rig *releaseOneRig) {
		message := rig.untargetedMessage(t)
		rig.answered(t, "the message's edit", rig.alice(t, http.MethodPatch, "/api/v2/messages/"+message, map[string]any{"body": inventoryBody("An edited message")}))
	}},
	{http.MethodDelete, "/api/v1/messages/{id}", func(t *testing.T, rig *releaseOneRig) {
		message := rig.untargetedMessage(t)
		rig.answered(t, "the message's delete", rig.alice(t, http.MethodDelete, "/api/v1/messages/"+message, nil))
	}},
	{http.MethodDelete, "/api/v2/messages/{id}", func(t *testing.T, rig *releaseOneRig) {
		message := rig.untargetedMessage(t)
		rig.answered(t, "the message's delete", rig.alice(t, http.MethodDelete, "/api/v2/messages/"+message, nil))
	}},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, message)
		rig.answered(t, "the message's Retry", rig.alice(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]any{"delivery": "steer"}))
	}},
	{http.MethodPost, "/api/v2/messages/{id}/deliveries", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, message)
		rig.answered(t, "the message's Retry", rig.alice(t, http.MethodPost, "/api/v2/messages/"+message+"/deliveries", map[string]any{"delivery": "steer"}))
	}},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, message)
		rig.answered(t, "s-alpha's take", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message+"/deliveries/1/accept",
			map[string]any{"actor": sessionActorOf("s-alpha")}))
	}},
	{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, message)
		rig.answered(t, "s-alpha's take", bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/messages/"+message+"/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": sessionActorOf("s-alpha")}))
	}},
	{http.MethodPut, "/api/v1/comments/{id}/deliveries/{attempt}/state", func(t *testing.T, rig *releaseOneRig) {
		post := rig.directPost(t, "v1", "s-alpha", nil)
		rig.sent(t, post)
		rig.answered(t, "s-alpha's take", bearerRequest(t, rig.handler, http.MethodPut, "/api/v1/comments/"+post+"/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": sessionActorOf("s-alpha")}))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/deliveries/{attempt}/state", func(t *testing.T, rig *releaseOneRig) {
		post := rig.directPost(t, "v1", "s-alpha", nil)
		rig.sent(t, post)
		rig.answered(t, "s-alpha's take", bearerRequest(t, rig.handler, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": sessionActorOf("s-alpha")}))
	}},
	{http.MethodPost, "/api/v1/messages/{id}/reply", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, message)
		rig.answered(t, "s-alpha's error report", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message+"/reply",
			map[string]any{"actor": sessionActorOf("s-alpha"), "attempt": 1, "error": "the session could not take it"}))
	}},
	{http.MethodPost, "/api/v2/messages/{id}/replies", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "steer")
		rig.sent(t, message)
		rig.answered(t, "s-alpha's reply", bearerRequest(t, rig.handler, http.MethodPost, "/api/v2/messages/"+message+"/replies", sessionAnswer("s-alpha", "The message, answered")))
	}},
	{http.MethodPost, "/api/v1/broadcasts", func(t *testing.T, rig *releaseOneRig) {
		copies := rig.broadcastTo(t, "v1")
		rig.sent(t, copies...)
		rig.keep(frameBroadcastCopy, copies[0])
	}},
	{http.MethodPost, "/api/v2/broadcasts", func(t *testing.T, rig *releaseOneRig) {
		rig.sent(t, rig.broadcastTo(t, "v2")...)
	}},
	{http.MethodPost, "/api/v1/agents/{session_id}/interrupts", func(t *testing.T, rig *releaseOneRig) {
		rig.stop(t, "v1")
	}},
	{http.MethodPost, "/api/v2/agents/{session_id}/interrupts", func(t *testing.T, rig *releaseOneRig) {
		rig.stop(t, "v2")
	}},
	{http.MethodPost, "/api/v1/me/inbox/dismiss", func(t *testing.T, rig *releaseOneRig) {
		root, seen := rig.answeredThread(t)
		rig.answered(t, "the dismissal of the agent thread", postInboxDismiss(t, rig.handler, "alice", map[string]any{
			"threads": []string{inboxDismissAgentPrefix + root}, "seen_replies": map[string]any{inboxDismissAgentPrefix + root: seen},
		}))
	}},
	{http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", func(t *testing.T, rig *releaseOneRig) {
		rig.answeredThread(t)
		rig.answered(t, "the dismissal of every agent thread", rig.alice(t, http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", map[string]any{
			"type": []string{"agent"}, "dismiss_through": time.Now().UTC().Format(time.RFC3339Nano),
		}))
	}},
	{http.MethodPatch, "/api/v2/me/marks", func(t *testing.T, rig *releaseOneRig) {
		root, seen := rig.answeredThread(t)
		item := map[string]any{"kind": "message", "id": root, "dismissed": true}
		maps.Copy(item, seen)
		rig.answered(t, "the dismissal of the agent thread", rig.alice(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{item}}))
	}},
	{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", func(t *testing.T, rig *releaseOneRig) {
		root, seen := rig.answeredThread(t)
		mark := map[string]any{"dismissed": true}
		maps.Copy(mark, seen)
		rig.answered(t, "the dismissal of the agent thread", rig.alice(t, http.MethodPatch, "/api/v2/me/marks/message/"+root, mark))
	}},
	{"", "the role-undelivered note", func(t *testing.T, rig *releaseOneRig) {
		if _, err := rig.served.background().PostSystemMessage(context.Background(), model.Actor{Kind: "system", ID: "dispatch-outbox"}, model.SystemMessage{
			ID: uuid.NewString(), IssueKey: rig.issue, Body: "A copy to role " + releaseOneRole + " was not delivered.",
		}); err != nil {
			t.Fatalf("post the role-undelivered note: %v", err)
		}
	}},
	{"", "the Ask Rewrite side question", func(t *testing.T, rig *releaseOneRig) {
		ask := rig.writerAsk(t, rewriteQuestion)
		rig.answered(t, "alice's Rewrite", rig.alice(t, http.MethodPost, "/api/v1/asks/"+ask+"/rewrites", nil))
		question := rig.waitFrameTo(t, askWriter, "/ask/"+ask)
		rig.answered(t, "the writer's answer", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+question.post()+"/direct-replies", sessionAnswer(askWriter, agentAnswer)))
		waitAskRewrite(t, rig.database, ask, model.RewriteRewritten)
		rig.keep(frameRewriteQuestion, question.post())
	}},
	{"", "the Define side question", func(t *testing.T, rig *releaseOneRig) {
		ask := rig.writerAsk(t, rewriteQuestion+" The store holds it.")
		defined := decodeBody[definitionRead](t, rig.answered(t, "alice's Define", rig.alice(t, http.MethodPost, "/api/v1/definitions",
			map[string]any{"ask_id": ask, "words": []string{"store"}})))
		rig.waitFrameOf(t, defined.ID)
		rig.keep(frameDefineQuestion, defined.ID)
	}},
	{"", "the session reply of a delivery callback", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, "s-alpha", "btw")
		rig.sent(t, message)
		rig.answered(t, "s-alpha's reply", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message+"/reply", sessionAnswer("s-alpha", "The message, answered")))
	}},
	{"", "the relay", func(t *testing.T, rig *releaseOneRig) {
		// The outbox beside the server relays each moved post's pending attempt. The drive waits
		// until each was sent or settled: a send the relay cannot settle is tried again, and an
		// attempt it settles with no send makes no frame, and the frames are what the test judges.
		moved := rig.movedWithIntents(t)
		testwait.Until(t, "the relay to send or settle the pending attempt of each moved post", func() ([]string, bool) {
			var waiting []string
			for _, post := range moved {
				if !rig.relayed(t, post) {
					waiting = append(waiting, post)
				}
			}
			return waiting, len(waiting) == 0
		})
		rig.keep(frameCarriedDirectPost, rig.movedPost(t, storetest.ShapePendingDirect))
	}},
	{"", "the sweep", func(t *testing.T, rig *releaseOneRig) {
		if err := rig.served.settleOwedDeliveries(context.Background()); err != nil {
			t.Fatalf("the delivery sweep's pass: %v", err)
		}
	}},
	{"", "the queue for an unknown session", func(t *testing.T, rig *releaseOneRig) {
		message := rig.direct(t, releaseOneGone, "steer")
		rig.sent(t, message)
		if !slices.ContainsFunc(rig.capturedFramesOf(t, "the queue's "), func(frame capturedFrame) bool { return frame.post() == message }) {
			t.Fatalf("the message %s to %s was not queued on its subject", message, releaseOneGone)
		}
	}},
	{"", "the embed scan", func(t *testing.T, rig *releaseOneRig) {
		if _, _, _, _, err := embedqueue.ProcessBatch(context.Background(), embedqueue.Deps{Store: rig.database, Embedder: &fakeEmbedder{}}); err != nil {
			t.Fatalf("the embed scan's batch: %v", err)
		}
	}},
	{"", "the coverage pass", func(t *testing.T, rig *releaseOneRig) {
		if err := embedqueue.Cover(context.Background(), embedqueue.Deps{Store: rig.database, Embedder: &fakeEmbedder{}}); err != nil {
			t.Fatalf("the coverage pass: %v", err)
		}
	}},
	{"", "the task notice from check settlement", func(t *testing.T, rig *releaseOneRig) {
		rig.taskNotice(t, &rig.issue, graphstore.LatestEvent, taskNoticeMessage{
			session: "s-alpha", body: inventoryBody("An input task lost standing"),
		})
	}},
	{"", "the task notice from a manual finding", func(t *testing.T, rig *releaseOneRig) {
		source := rig.newestEvent(t)
		var sequence int64
		if err := rig.database.Pool.QueryRow(t.Context(), `select seq from events where id = $1`, source).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		rig.taskNotice(t, &rig.issue, graphstore.LatestEvent, taskNoticeMessage{
			session: "s-alpha", body: inventoryBody("A CI fix has a manual finding"), sourceID: source, sourceSeq: sequence,
			dedupeID: "task-ci-finding:capture:receipt:fix:1",
		})
	}},
	{"", "the cancelled task worker's direct notice", func(t *testing.T, rig *releaseOneRig) {
		rig.taskNotice(t, nil, rig.newestEvent(t), taskNoticeMessage{
			session: "s-alpha", body: inventoryBody("The worker's task was cancelled"),
		})
	}},
	{"", "the cancelled task pull's architect notice", func(t *testing.T, rig *releaseOneRig) {
		rig.taskNotice(t, &rig.issue, rig.newestEvent(t), taskNoticeMessage{
			session: "s-alpha", body: inventoryBody("The cancelled task's pull is still open"),
		})
	}},
	{"", "the historical task test's architect notice", func(t *testing.T, rig *releaseOneRig) {
		rig.taskNotice(t, &rig.issue, graphstore.LatestEvent, taskNoticeMessage{
			session: "s-alpha", body: inventoryBody("The historical test's evidence was inconclusive"),
		})
	}},
}

// postRouteSegments are the path segments of a route that reads or writes a post or its
// attempts.
var postRouteSegments = []string{"comments", "notice-comments", "messages", "broadcasts", "replies", "reply", "direct-replies", "deliveries", "interrupts"}

// postRoutes is every route of the table, as "<method> <pattern>", whose path has a segment of
// postRouteSegments or whose {id} the table names a comment's or a message's: the GET routes
// where reads is set, every other route where it is not.
func postRoutes(reads bool) []string {
	var selected []string
	for _, route := range (&server{}).routes() {
		if (route.Method == http.MethodGet) != reads {
			continue
		}
		if namesAPost(route) {
			selected = append(selected, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(selected)
	return slices.Compact(selected)
}

func namesAPost(route apiRoute) bool {
	if route.IDs != nil && (route.IDs.Kind == "comment" || route.IDs.Kind == "message") {
		return true
	}
	return slices.ContainsFunc(strings.Split(route.Pattern, "/"), func(segment string) bool {
		return slices.Contains(postRouteSegments, segment)
	})
}

// servedRoutes is every route the table serves, as "<method> <pattern>".
func servedRoutes() map[string]bool {
	served := map[string]bool{}
	for _, route := range (&server{}).routes() {
		served[route.Method+" "+route.Pattern] = true
	}
	return served
}

// TestEveryPostWriterIsInTheReleaseOneCapture fails on each route that writes a post or its
// attempts (postRoutes) that postWriters leaves out, so TestReleaseOneWritesNoMessage drives
// every one, and on an entry that names a route the table does not serve or names one twice.
func TestEveryPostWriterIsInTheReleaseOneCapture(t *testing.T) {
	t.Parallel()
	requireEveryPostRouteDriven(t)
}

func requireEveryPostRouteDriven(t *testing.T) {
	t.Helper()
	served := servedRoutes()
	listed := map[string]int{}
	for _, writer := range postWriters {
		if writer.method == "" {
			continue
		}
		listed[writer.name()]++
		if !served[writer.name()] {
			t.Errorf("postWriters drives %s, which the route table does not serve", writer.name())
		}
	}
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		if listed[name] > 1 {
			t.Errorf("postWriters drives %s %d times", name, listed[name])
		}
	}
	for _, route := range postRoutes(false) {
		if listed[route] == 0 {
			t.Errorf("%s writes a post or its attempts, and postWriters leaves it out", route)
		}
	}
}

func (rig *releaseOneRig) taskNotice(t *testing.T, issue *string, cause int64, notice taskNoticeMessage) {
	t.Helper()
	emitted, err := writeTaskNoticeBatch(t.Context(), rig.database, rig.served.deps.Events, issue, cause, []taskNoticeMessage{notice})
	if err != nil || len(emitted) != 1 {
		t.Fatalf("write the task notice in the capture: events=%+v err=%v", emitted, err)
	}
	rig.served.publish(t.Context(), emitted...)
}

// mentioning is a comment's body that mentions target.
func mentioning(what, target string) map[string]any {
	return map[string]any{"body": inventoryBody(what), "mentions": []map[string]any{{"target": target}}}
}

// sessionActorOf is session as a body's actor.
func sessionActorOf(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
}

// sessionAnswer is session's answer to attempt 1 of a post.
func sessionAnswer(session, body string) map[string]any {
	return map[string]any{"actor": sessionActorOf(session), "attempt": 1, "body": inventoryBody(body)}
}

// alice is a request alice makes.
func (rig *releaseOneRig) alice(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, rig.handler, method, path, body, "alice")
}

// answered fails t unless response is a 2xx, and answers it.
func (rig *releaseOneRig) answered(t *testing.T, what string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s: status=%d body=%s, want a 2xx", what, response.Code, response.Body.String())
	}
	return response
}

// answeredID is the id a 2xx answer names.
func (rig *releaseOneRig) answeredID(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := decodeBody[struct {
		ID string `json:"id"`
	}](t, rig.answered(t, what, response)).ID
	if id == "" {
		t.Fatalf("%s: the answer names no id: %s", what, response.Body.String())
	}
	return id
}

// comment posts a comment on the rig's issue, mentioning target where it is set, and answers its
// id.
func (rig *releaseOneRig) comment(t *testing.T, target string) string {
	t.Helper()
	body := map[string]any{"body": inventoryBody("A comment of the capture")}
	if target != "" {
		body = mentioning("A comment of the capture", target)
	}
	return rig.answeredID(t, "a comment", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", body))
}

// suggestion files an issue of its own whose spec it suggests a change to, and answers the
// suggestion's id: one issue each, since an accept changes the text the next one would quote.
func (rig *releaseOneRig) suggestion(t *testing.T) string {
	t.Helper()
	issue := rig.answered(t, "the suggestion's issue", rig.alice(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "REL", "title": "A suggestion's issue", "spec": "The text a suggestion replaces.\n",
	}))
	key := decodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
	return rig.answeredID(t, "a suggestion", rig.alice(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "Say it another way.", "anchor": map[string]any{"artifact": "spec", "quote": "The text a suggestion replaces."},
		"suggestion": map[string]string{"replace_with": "The text a suggestion wrote."},
	}))
}

// direct sends a message of mode to session on the agents route, and answers its id.
func (rig *releaseOneRig) direct(t *testing.T, session, mode string) string {
	t.Helper()
	return rig.answeredID(t, "a direct message to "+session, rig.alice(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
		"body": inventoryBody("A direct message of the capture"), "delivery": mode,
	}))
}

// directPost writes alice's direct post to session at version, in mode steer, a reply in its
// conversation where replyTo is set, and answers its id.
func (rig *releaseOneRig) directPost(t *testing.T, version, session string, replyTo *string) string {
	t.Helper()
	body := map[string]any{"body": inventoryBody("A direct post of the capture"), "delivery": "steer"}
	if replyTo != nil {
		body["reply_to"] = *replyTo
	}
	return rig.answeredID(t, "a direct post to "+session, rig.alice(t, http.MethodPost, "/api/"+version+"/agents/"+session+"/comments", body))
}

// untargetedMessage posts an untargeted message on the rig's issue, and answers its id.
func (rig *releaseOneRig) untargetedMessage(t *testing.T) string {
	t.Helper()
	return rig.answeredID(t, "an issue message", rig.alice(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/messages", map[string]any{
		"body": inventoryBody("An issue message of the capture"),
	}))
}

// broadcastTo sends a broadcast to s-alpha and s-beta at version, under a key of its own as the
// dashboard sends one, and answers its copies' ids.
func (rig *releaseOneRig) broadcastTo(t *testing.T, version string) []string {
	t.Helper()
	answer := decodeBody[broadcastAnswer](t, rig.answered(t, "a broadcast", keyedRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/broadcasts",
		map[string]any{"body": inventoryBody("A broadcast of the capture"), "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"}},
		"alice", uuid.NewString())))
	var copies []string
	for _, recipient := range answer.Recipients {
		copies = append(copies, recipient.Message.ID)
	}
	if len(copies) != 2 {
		t.Fatalf("the broadcast answered %d copies, want one each for s-alpha and s-beta", len(copies))
	}
	return copies
}

// sent waits until the relay has settled every delivery intent of the posts.
func (rig *releaseOneRig) sent(t *testing.T, posts ...string) {
	t.Helper()
	awaitIntentsSettled(t, rig.database, posts...)
}

// stop sends the stop session a message, which its session takes, and stops that session's turn
// at version: the session answers that it withdrew the message.
func (rig *releaseOneRig) stop(t *testing.T, version string) {
	t.Helper()
	message := rig.direct(t, releaseOneStopped, "steer")
	rig.sent(t, message)
	setStopped(t, rig.stream, releaseOneStopped, message)
	rig.answered(t, "the Stop", rig.alice(t, http.MethodPost, "/api/"+version+"/agents/"+releaseOneStopped+"/interrupts", agentInterruptInput{TurnID: "turn-" + version}))
}

// answeredThread is a moved direct conversation of alice's with s-alpha the rig seeded
// (seedDirectThreadsToAnswer), a new one each call, now answered by s-alpha, whose Agent row the
// Inbox draws; and what a dismissal of that row names of it: its newest reply and its unread
// replies. A conversation release 1 began is drawn once the Inbox reads comments (f-readers).
func (rig *releaseOneRig) answeredThread(t *testing.T) (string, map[string]any) {
	t.Helper()
	rig.mu.Lock()
	if rig.dismissed == len(rig.dismissable) {
		rig.mu.Unlock()
		t.Fatalf("the rig seeded %d threads to dismiss, and each is taken", len(rig.dismissable))
	}
	root := rig.dismissable[rig.dismissed]
	rig.dismissed++
	rig.mu.Unlock()
	rig.answered(t, "s-alpha's reply", bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", sessionAnswer("s-alpha", "The thread, answered")))
	page := getMyReplies(t, rig.handler, "alice", "?kind=agent")
	for _, row := range page.Rows {
		if row.ThreadID == root {
			unread := row.UnreadReplyIDs
			if unread == nil {
				unread = []string{}
			}
			return root, map[string]any{"newest_reply": row.Reply.ID, "unread_replies": unread}
		}
	}
	t.Fatalf("alice's Inbox draws no agent row of %s", root)
	return "", nil
}

// writerAsk opens an ask the writer session asks, and answers its id.
func (rig *releaseOneRig) writerAsk(t *testing.T, question string) string {
	t.Helper()
	return rig.answeredID(t, "the writer's ask", sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/asks", map[string]any{
		"question": question, "actor": sessionActorOf(askWriter),
		"options": []map[string]string{{"label": "Ship it", "description": "Release it today."}, {"label": "Do not file", "description": "Wait."}},
	}))
}

// waitFrameTo waits until session has been sent a frame whose post's body holds words, and
// answers it.
func (rig *releaseOneRig) waitFrameTo(t *testing.T, session, words string) capturedFrame {
	t.Helper()
	return rig.waitFrame(t, "a frame to "+session+" naming "+words, func(frame capturedFrame) bool {
		return frame.to == "session "+session && strings.Contains(frame.Event.Payload.Body, words)
	})
}

// capturedFramesOf is every captured frame whose destination starts with to.
func (rig *releaseOneRig) capturedFramesOf(t *testing.T, to string) []capturedFrame {
	t.Helper()
	return slices.DeleteFunc(rig.capturedFrames(t), func(frame capturedFrame) bool { return !strings.HasPrefix(frame.to, to) })
}

// movedPost is the post of the moved shape.
func (rig *releaseOneRig) movedPost(t *testing.T, shape storetest.MessageShape) string {
	t.Helper()
	posts := rig.moved[shape]
	if len(posts) == 0 {
		t.Fatalf("the seed wrote no post of the shape %s", shape)
	}
	return posts[0]
}

// movedWithIntents is every moved post the seed wrote a delivery intent of.
func (rig *releaseOneRig) movedWithIntents(t *testing.T) []string {
	t.Helper()
	rows, err := rig.database.Pool.Query(context.Background(),
		`select distinct post_id::text from delivery_intents where post_id = any($1::uuid[])`, rig.moved.IDs())
	if err != nil {
		t.Fatalf("read the moved posts' delivery intents: %v", err)
	}
	posts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the moved posts' delivery intents: %v", err)
	}
	if len(posts) == 0 {
		t.Fatal("the seed wrote no delivery intent of a moved post's pending attempt")
	}
	return posts
}

// relayed reports whether the relay has sent post, or settled every attempt of it it holds an
// intent of.
func (rig *releaseOneRig) relayed(t *testing.T, post string) bool {
	t.Helper()
	if slices.ContainsFunc(rig.capturedFrames(t), func(frame capturedFrame) bool { return frame.post() == post }) {
		return true
	}
	var pending bool
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from delivery_intents where post_id = $1::uuid and state = 'pending')`, post).Scan(&pending); err != nil {
		t.Fatalf("read whether %s holds a pending delivery intent: %v", post, err)
	}
	return !pending
}
