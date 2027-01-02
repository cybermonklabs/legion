//go:build testhooks

package testserver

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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type postWriter struct {
	Method, pattern string
	Drive           func(t *testing.T, rig *ReleaseOneRig)
}

func (writer postWriter) Name() string {
	return strings.TrimSpace(writer.Method + " " + writer.pattern)
}

var PostWriters = []postWriter{
	{http.MethodPost, "/api/v1/issues/{key}/comments", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "a comment mentioning s-alpha", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", apitest.Mentioning("A comment of the capture", "session:s-alpha")))
	}},
	{http.MethodPost, "/api/v2/issues/{key}/comments", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "a comment mentioning the role", rig.Alice(t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/comments", apitest.Mentioning("A comment of the capture", "role:"+apitest.ReleaseOneRole)))
	}},
	{http.MethodPost, "/api/v2/issues/{key}/notice-comments", func(t *testing.T, rig *ReleaseOneRig) {
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, rig.daemon.Presenting(t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/notice-comments", apitest.ReleaseOneDaemonToken, map[string]any{
			"body": apitest.InventoryBody("A notice of the capture") + "\n\n<!-- legion-outbox:7 -->", "actor": apitest.SessionActorOf(core.LegionDaemonSessionPrefixForTest + apitest.ReleaseOneProject),
		}))
		rig.Answered(t, "the daemon's notice", response)
	}},
	{http.MethodPost, "/api/v1/artifacts/{id}/comments", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "a document comment", rig.Alice(t, http.MethodPost, "/api/v1/artifacts/"+rig.Document+"/comments", apitest.Mentioning("A document comment of the capture", "session:s-beta")))
	}},
	{http.MethodPost, "/api/v2/artifacts/{id}/comments", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "a document comment", rig.Alice(t, http.MethodPost, "/api/v2/artifacts/"+rig.Document+"/comments", apitest.Mentioning("A document comment of the capture", "role:"+apitest.ReleaseOneRole)))
	}},
	{http.MethodPost, "/api/v2/comments", func(t *testing.T, rig *ReleaseOneRig) {
		for owner, id := range map[string]string{"issue": rig.Issue, "artifact": rig.Document} {
			body := apitest.Mentioning("A comment of the capture", "session:s-alpha")
			body[owner] = id
			rig.Answered(t, "a comment by its "+owner, rig.Alice(t, http.MethodPost, "/api/v2/comments", body))
		}
		rig.Sent(t, rig.AnsweredID(t, "a direct post to s-alpha", rig.Alice(t, http.MethodPost, "/api/v2/comments",
			map[string]any{"agent": "s-alpha", "body": apitest.InventoryBody("A direct post of the capture"), "delivery": "steer"})))
	}},
	{http.MethodPatch, "/api/v1/comments/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the comment's edit", rig.Alice(t, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": apitest.InventoryBody("An edited comment")}))
	}},
	{http.MethodPatch, "/api/v2/comments/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the comment's edit", rig.Alice(t, http.MethodPatch, "/api/v2/comments/"+comment, map[string]any{"body": apitest.InventoryBody("An edited comment")}))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/body", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		_, etag := CommentBodyRead(t, rig.Handler, comment)
		rig.Answered(t, "the comment's body", apitest.PutCommentBody(t, rig.Handler, comment, []string{etag}, map[string]any{"body": apitest.InventoryBody("A body put")}))
	}},
	{http.MethodDelete, "/api/v1/comments/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "session:s-alpha")
		rig.Sent(t, comment)
		rig.Answered(t, "the comment's delete", rig.Alice(t, http.MethodDelete, "/api/v1/comments/"+comment, nil))
	}},
	{http.MethodDelete, "/api/v2/comments/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the comment's delete", rig.Alice(t, http.MethodDelete, "/api/v2/comments/"+comment, nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/accept", func(t *testing.T, rig *ReleaseOneRig) {
		suggestion := rig.Suggestion(t)
		rig.Answered(t, "the suggestion's accept", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+suggestion+"/accept", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/reject", func(t *testing.T, rig *ReleaseOneRig) {
		suggestion := rig.Suggestion(t)
		rig.Answered(t, "the suggestion's reject", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+suggestion+"/reject", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/resolve", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's resolve", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/reopen", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's resolve", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/resolve", nil))
		rig.Answered(t, "the thread's reopen", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/reopen", nil))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/state", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's state", rig.Alice(t, http.MethodPut, "/api/v2/comments/"+comment+"/state", map[string]any{"state": "resolved"}))
	}},
	{http.MethodPut, "/api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's follow", rig.Alice(t, http.MethodPut, "/api/v1/comments/"+comment+"/followers/s-beta", nil))
	}},
	{http.MethodDelete, "/api/v1/comments/{id}/followers/{session_id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's follow", rig.Alice(t, http.MethodPut, "/api/v1/comments/"+comment+"/followers/s-beta", nil))
		rig.Answered(t, "the thread's unfollow", rig.Alice(t, http.MethodDelete, "/api/v1/comments/"+comment+"/followers/s-beta", nil))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/followers/{session_id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's follow", rig.Alice(t, http.MethodPut, "/api/v2/comments/"+comment+"/followers/s-beta", nil))
	}},
	{http.MethodDelete, "/api/v2/comments/{id}/followers/{session_id}", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "")
		rig.Answered(t, "the thread's follow", rig.Alice(t, http.MethodPut, "/api/v2/comments/"+comment+"/followers/s-beta", nil))
		rig.Answered(t, "the thread's unfollow", rig.Alice(t, http.MethodDelete, "/api/v2/comments/"+comment+"/followers/s-beta", nil))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/reply", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "session:s-alpha")
		rig.Sent(t, comment)
		rig.Answered(t, "s-alpha's reply to the mention", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+comment+"/reply", apitest.SessionAnswer("s-alpha", "The mention, answered")))
	}},
	{http.MethodPost, "/api/v2/comments/{id}/replies", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "session:s-alpha")
		rig.Sent(t, comment)
		rig.Answered(t, "s-alpha's reply to the mention", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+comment+"/replies", apitest.SessionAnswer("s-alpha", "The mention, answered")))
	}},
	{http.MethodPost, "/api/v1/comments/{id}/deliveries", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "session:s-alpha")
		rig.Sent(t, comment)
		rig.Answered(t, "the mention's Retry", rig.Alice(t, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries", map[string]any{"delivery": "steer", "target": "session:s-alpha"}))
	}},
	{http.MethodPost, "/api/v2/comments/{id}/deliveries", func(t *testing.T, rig *ReleaseOneRig) {
		comment := rig.Comment(t, "session:s-alpha")
		rig.Sent(t, comment)
		rig.Answered(t, "the mention's Retry", rig.Alice(t, http.MethodPost, "/api/v2/comments/"+comment+"/deliveries", map[string]any{"delivery": "steer", "target": "session:s-alpha"}))
	}},
	{http.MethodPost, "/api/v1/issues/{key}/messages", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "an issue message to the role", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
			"body": apitest.InventoryBody("An issue message of the capture"), "target": "role:" + apitest.ReleaseOneRole, "delivery": "steer",
		}))
	}},
	{http.MethodPost, "/api/v2/issues/{key}/messages", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "a reply to the moved issue message", rig.Alice(t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/messages", map[string]any{
			"body": apitest.InventoryBody("A reply in a moved thread"), "in_reply_to": rig.MovedPost(t, storetest.ShapeIssueMessage),
		}))
	}},
	{http.MethodPost, "/api/v1/agents/{session_id}/messages", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Sent(t, rig.Direct(t, "s-alpha", "steer"))
	}},
	{http.MethodPost, "/api/v2/agents/{session_id}/messages", func(t *testing.T, rig *ReleaseOneRig) {
		root := rig.Direct(t, "s-alpha", "steer")
		reply := rig.AnsweredID(t, "a reply in the direct conversation", rig.Alice(t, http.MethodPost, "/api/v2/agents/s-alpha/messages", map[string]any{
			"body": apitest.InventoryBody("A reply in a direct conversation"), "delivery": "steer", "in_reply_to": root,
		}))
		rig.Sent(t, reply)
	}},
	{http.MethodPost, "/api/v2/agents/{session_id}/comments", func(t *testing.T, rig *ReleaseOneRig) {
		root := rig.DirectPost(t, "s-alpha", nil)
		rig.Sent(t, root)
		rig.keep(apitest.FrameDirectPost, root)
		reply := rig.DirectPost(t, "s-alpha", &root)
		rig.Sent(t, reply)
		rig.keep(apitest.FrameDirectReply, reply)
	}},
	{http.MethodPost, "/api/v1/comments/{id}/direct-replies", func(t *testing.T, rig *ReleaseOneRig) {
		post := rig.DirectPost(t, "s-alpha", nil)
		rig.Sent(t, post)
		rig.Answered(t, "s-alpha's direct reply", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies", apitest.SessionAnswer("s-alpha", "The direct post, answered")))
	}},
	{http.MethodPost, "/api/v2/comments/{id}/direct-replies", func(t *testing.T, rig *ReleaseOneRig) {
		post := rig.DirectPost(t, "s-alpha", nil)
		rig.Sent(t, post)
		rig.Answered(t, "s-alpha's error report", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/comments/"+post+"/direct-replies",
			map[string]any{"actor": apitest.SessionActorOf("s-alpha"), "attempt": 1, "error": "the session could not take it"}))
	}},
	{http.MethodPatch, "/api/v1/messages/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		rig.Answered(t, "the moved issue message's edit", rig.Alice(t, http.MethodPatch, "/api/v1/messages/"+rig.MovedPost(t, storetest.ShapeIssueMessage),
			map[string]any{"body": apitest.InventoryBody("A moved issue message, edited")}))
	}},
	{http.MethodPatch, "/api/v2/messages/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.untargetedMessage(t)
		rig.Answered(t, "the message's edit", rig.Alice(t, http.MethodPatch, "/api/v2/messages/"+message, map[string]any{"body": apitest.InventoryBody("An edited message")}))
	}},
	{http.MethodDelete, "/api/v1/messages/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.untargetedMessage(t)
		rig.Answered(t, "the message's delete", rig.Alice(t, http.MethodDelete, "/api/v1/messages/"+message, nil))
	}},
	{http.MethodDelete, "/api/v2/messages/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.untargetedMessage(t)
		rig.Answered(t, "the message's delete", rig.Alice(t, http.MethodDelete, "/api/v2/messages/"+message, nil))
	}},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, message)
		rig.Answered(t, "the message's Retry", rig.Alice(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries", map[string]any{"delivery": "steer"}))
	}},
	{http.MethodPost, "/api/v2/messages/{id}/deliveries", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, message)
		rig.Answered(t, "the message's Retry", rig.Alice(t, http.MethodPost, "/api/v2/messages/"+message+"/deliveries", map[string]any{"delivery": "steer"}))
	}},
	{http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, message)
		rig.Answered(t, "s-alpha's take", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+message+"/deliveries/1/accept",
			map[string]any{"actor": apitest.SessionActorOf("s-alpha")}))
	}},
	{http.MethodPut, "/api/v2/messages/{id}/deliveries/{attempt}/state", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, message)
		rig.Answered(t, "s-alpha's take", apitest.BearerRequest(t, rig.Handler, http.MethodPut, "/api/v2/messages/"+message+"/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": apitest.SessionActorOf("s-alpha")}))
	}},
	{http.MethodPut, "/api/v2/comments/{id}/deliveries/{attempt}/state", func(t *testing.T, rig *ReleaseOneRig) {
		post := rig.DirectPost(t, "s-alpha", nil)
		rig.Sent(t, post)
		rig.Answered(t, "s-alpha's take", apitest.BearerRequest(t, rig.Handler, http.MethodPut, "/api/v2/comments/"+post+"/deliveries/1/state",
			map[string]any{"state": "accepted", "actor": apitest.SessionActorOf("s-alpha")}))
	}},
	{http.MethodPost, "/api/v1/messages/{id}/reply", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, message)
		rig.Answered(t, "s-alpha's error report", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+message+"/reply",
			map[string]any{"actor": apitest.SessionActorOf("s-alpha"), "attempt": 1, "error": "the session could not take it"}))
	}},
	{http.MethodPost, "/api/v2/messages/{id}/replies", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "steer")
		rig.Sent(t, message)
		rig.Answered(t, "s-alpha's reply", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v2/messages/"+message+"/replies", apitest.SessionAnswer("s-alpha", "The message, answered")))
	}},
	{http.MethodPost, "/api/v2/broadcasts", func(t *testing.T, rig *ReleaseOneRig) {
		copies := rig.BroadcastTo(t)
		rig.Sent(t, copies...)
		rig.keep(apitest.FrameBroadcastCopy, copies[0])
	}},
	{http.MethodPost, "/api/v1/agents/{session_id}/interrupts", func(t *testing.T, rig *ReleaseOneRig) {
		rig.stop(t, "v1")
	}},
	{http.MethodPost, "/api/v2/agents/{session_id}/interrupts", func(t *testing.T, rig *ReleaseOneRig) {
		rig.stop(t, "v2")
	}},
	{http.MethodPost, "/api/v1/me/inbox/dismiss", func(t *testing.T, rig *ReleaseOneRig) {
		root, seen := rig.answeredThread(t)
		rig.Answered(t, "the dismissal of the agent thread", apitest.PostInboxDismiss(t, rig.Handler, "alice", map[string]any{
			"threads": []string{inbox.InboxDismissAgentPrefixForTest + root}, "seen_replies": map[string]any{inbox.InboxDismissAgentPrefixForTest + root: seen},
		}))
	}},
	{http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", func(t *testing.T, rig *ReleaseOneRig) {
		rig.answeredThread(t)
		rig.Answered(t, "the dismissal of every agent thread", rig.Alice(t, http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", map[string]any{
			"type": []string{"agent"}, "dismiss_through": time.Now().UTC().Format(time.RFC3339Nano),
		}))
	}},
	{http.MethodPatch, "/api/v2/me/marks", func(t *testing.T, rig *ReleaseOneRig) {
		root, seen := rig.answeredThread(t)
		item := map[string]any{"kind": "message", "id": root, "dismissed": true}
		maps.Copy(item, seen)
		rig.Answered(t, "the dismissal of the agent thread", rig.Alice(t, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []any{item}}))
	}},
	{http.MethodPatch, "/api/v2/me/marks/{kind}/{id}", func(t *testing.T, rig *ReleaseOneRig) {
		root, seen := rig.answeredThread(t)
		mark := map[string]any{"dismissed": true}
		maps.Copy(mark, seen)
		rig.Answered(t, "the dismissal of the agent thread", rig.Alice(t, http.MethodPatch, "/api/v2/me/marks/message/"+root, mark))
	}},
	{"", "the role-undelivered note", func(t *testing.T, rig *ReleaseOneRig) {
		if _, err := api.ServerBackgroundForTest(rig.Served).PostSystemMessage(context.Background(), model.Actor{Kind: "system", ID: "dispatch-outbox"}, model.SystemMessage{
			ID: uuid.NewString(), IssueKey: rig.Issue, Body: "A copy to role " + apitest.ReleaseOneRole + " was not delivered.",
		}); err != nil {
			t.Fatalf("post the role-undelivered note: %v", err)
		}
	}},
	{"", "the Ask Rewrite side question", func(t *testing.T, rig *ReleaseOneRig) {
		ask := rig.writerAsk(t, apitest.RewriteQuestion)
		rig.Answered(t, "alice's Rewrite", rig.Alice(t, http.MethodPost, "/api/v2/asks/"+ask+"/rewrites", nil))
		question := rig.waitFrameTo(t, apitest.AskWriter, "/ask/"+ask)
		rig.Answered(t, "the writer's answer", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+question.Post()+"/direct-replies", apitest.SessionAnswer(apitest.AskWriter, apitest.AgentAnswer)))
		apitest.WaitAskRewrite(t, rig.Database, ask, model.RewriteRewritten)
		rig.keep(apitest.FrameRewriteQuestion, question.Post())
	}},
	{"", "the Define side question", func(t *testing.T, rig *ReleaseOneRig) {
		ask := rig.writerAsk(t, apitest.RewriteQuestion+" The store holds it.")
		defined := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, rig.Answered(t, "alice's Define", rig.Alice(t, http.MethodPost, "/api/v2/definitions",
			map[string]any{"ask_id": ask, "words": []string{"store"}})))
		rig.waitFrameOf(t, defined.ID)
		rig.keep(apitest.FrameDefineQuestion, defined.ID)
	}},
	{"", "the session reply of a delivery callback", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, "s-alpha", "btw")
		rig.Sent(t, message)
		rig.Answered(t, "s-alpha's reply", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+message+"/reply", apitest.SessionAnswer("s-alpha", "The message, answered")))
	}},
	{"", "the relay", func(t *testing.T, rig *ReleaseOneRig) {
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
		rig.keep(apitest.FrameCarriedDirectPost, rig.MovedPost(t, storetest.ShapePendingDirect))
	}},
	{"", "the sweep", func(t *testing.T, rig *ReleaseOneRig) {
		if err := api.ServerSettleOwedDeliveriesForTest(rig.Served, context.Background()); err != nil {
			t.Fatalf("the delivery sweep's pass: %v", err)
		}
	}},
	{"", "the queue for an unknown session", func(t *testing.T, rig *ReleaseOneRig) {
		message := rig.Direct(t, apitest.ReleaseOneGone, "steer")
		rig.Sent(t, message)
		if !slices.ContainsFunc(rig.capturedFramesOf(t, "the queue's "), func(frame apitest.CapturedFrame) bool { return frame.Post() == message }) {
			t.Fatalf("the message %s to %s was not queued on its subject", message, apitest.ReleaseOneGone)
		}
	}},
	{"", "the embed scan", func(t *testing.T, rig *ReleaseOneRig) {
		apitest.ProcessAllPending(t, rig.Database, &apitest.FakeEmbedder{})
	}},
	{"", "the coverage pass", func(t *testing.T, rig *ReleaseOneRig) {
		coverSearch(t, rig, &apitest.FakeEmbedder{})
	}},
	{"", "the task notice from check settlement", func(t *testing.T, rig *ReleaseOneRig) {
		rig.taskNotice(t, &rig.Issue, graphstore.LatestEvent, *legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{
			Session: "s-alpha", Body: apitest.InventoryBody("An input task lost standing"),
		}))
	}},
	{"", "the task notice from a manual finding", func(t *testing.T, rig *ReleaseOneRig) {
		source := rig.NewestEvent(t)
		var sequence int64
		if err := rig.Database.Pool.QueryRow(t.Context(), `select seq from events where id = $1`, source).Scan(&sequence); err != nil {
			t.Fatal(err)
		}
		rig.taskNotice(t, &rig.Issue, graphstore.LatestEvent, *legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{
			Session: "s-alpha", Body: apitest.InventoryBody("A CI fix has a manual finding"), SourceID: source, SourceSeq: sequence,
			DedupeID: "task-ci-finding:capture:receipt:fix:1",
		}))
	}},
	{"", "the cancelled task worker's direct notice", func(t *testing.T, rig *ReleaseOneRig) {
		rig.taskNotice(t, nil, rig.NewestEvent(t), *legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{
			Session: "s-alpha", Body: apitest.InventoryBody("The worker's task was cancelled"),
		}))
	}},
	{"", "the cancelled task pull's architect notice", func(t *testing.T, rig *ReleaseOneRig) {
		rig.taskNotice(t, &rig.Issue, rig.NewestEvent(t), *legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{
			Session: "s-alpha", Body: apitest.InventoryBody("The cancelled task's pull is still open"),
		}))
	}},
	{"", "the historical task test's architect notice", func(t *testing.T, rig *ReleaseOneRig) {
		rig.taskNotice(t, &rig.Issue, graphstore.LatestEvent, *legionkit.NewTaskNoticeMessageForTest(core.TaskNoticeMessageFieldsForTest{
			Session: "s-alpha", Body: apitest.InventoryBody("The historical test's evidence was inconclusive"),
		}))
	}},
}

func (rig *ReleaseOneRig) taskNotice(t *testing.T, issue *string, cause int64, notice legionkit.TaskNoticeMessageForTest) {
	t.Helper()
	emitted, err := WriteTaskNoticeBatch(t.Context(), rig.Database, api.ServerDepsForTest(rig.Served).Events, issue, cause, []legionkit.TaskNoticeMessageForTest{notice})
	if err != nil || len(emitted) != 1 {
		t.Fatalf("write the task notice in the capture: events=%+v err=%v", emitted, err)
	}
	api.ServerPublishForTest(rig.Served, t.Context(), emitted...)
}

func (rig *ReleaseOneRig) Alice(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, method, path, body, "alice")
}

func (rig *ReleaseOneRig) Answered(t *testing.T, what string, response *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	if response.Code < 200 || response.Code > 299 {
		t.Fatalf("%s: status=%d body=%s, want a 2xx", what, response.Code, response.Body.String())
	}
	return response
}

func (rig *ReleaseOneRig) AnsweredID(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	id := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, rig.Answered(t, what, response)).ID
	if id == "" {
		t.Fatalf("%s: the answer names no id: %s", what, response.Body.String())
	}
	return id
}

func (rig *ReleaseOneRig) Comment(t *testing.T, target string) string {
	t.Helper()
	body := map[string]any{"body": apitest.InventoryBody("A comment of the capture")}
	if target != "" {
		body = apitest.Mentioning("A comment of the capture", target)
	}
	return rig.AnsweredID(t, "a comment", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", body))
}

func (rig *ReleaseOneRig) Suggestion(t *testing.T) string {
	t.Helper()
	issue := rig.Answered(t, "the suggestion's issue", rig.Alice(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "REL", "title": "A suggestion's issue", "spec": "The text a suggestion replaces.\n",
	}))
	key := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issue).Key
	return rig.AnsweredID(t, "a suggestion", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": "Say it another way.", "anchor": map[string]any{"artifact": "spec", "quote": "The text a suggestion replaces."},
		"suggestion": map[string]string{"replace_with": "The text a suggestion wrote."},
	}))
}

func (rig *ReleaseOneRig) Direct(t *testing.T, session, mode string) string {
	t.Helper()
	return rig.AnsweredID(t, "a direct message to "+session, rig.Alice(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
		"body": apitest.InventoryBody("A direct message of the capture"), "delivery": mode,
	}))
}

func (rig *ReleaseOneRig) DirectPost(t *testing.T, session string, replyTo *string) string {
	t.Helper()
	body := map[string]any{"body": apitest.InventoryBody("A direct post of the capture"), "delivery": "steer"}
	if replyTo != nil {
		body["reply_to"], body["reply_to_block"] = *replyTo, "b1"
	}
	return rig.AnsweredID(t, "a direct post to "+session, rig.Alice(t, http.MethodPost, "/api/v2/agents/"+session+"/comments", body))
}

func (rig *ReleaseOneRig) untargetedMessage(t *testing.T) string {
	t.Helper()
	return rig.AnsweredID(t, "an issue message", rig.Alice(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
		"body": apitest.InventoryBody("An issue message of the capture"),
	}))
}

func (rig *ReleaseOneRig) BroadcastTo(t *testing.T) []string {
	t.Helper()
	answer := apitest.DecodeBody[apitest.BroadcastAnswer](t, rig.Answered(t, "a broadcast", apitest.KeyedRequest(t, rig.Handler, http.MethodPost, "/api/v2/broadcasts",
		map[string]any{"body": apitest.InventoryBody("A broadcast of the capture"), "delivery": "steer", "session_ids": []string{"s-alpha", "s-beta"}},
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

func (rig *ReleaseOneRig) Sent(t *testing.T, posts ...string) {
	t.Helper()
	AwaitIntentsSettled(t, rig.Database, posts...)
}

func (rig *ReleaseOneRig) stop(t *testing.T, version string) {
	t.Helper()
	message := rig.Direct(t, apitest.ReleaseOneStopped, "steer")
	rig.Sent(t, message)
	apitest.SetStopped(t, rig.stream, apitest.ReleaseOneStopped, message)
	rig.Answered(t, "the Stop", rig.Alice(t, http.MethodPost, "/api/"+version+"/agents/"+apitest.ReleaseOneStopped+"/interrupts", conversations.AgentInterruptInputForTest{TurnID: "turn-" + version}))
}

func (rig *ReleaseOneRig) answeredThread(t *testing.T) (string, map[string]any) {
	t.Helper()
	rig.mu.Lock()
	if rig.dismissed == len(rig.dismissable) {
		rig.mu.Unlock()
		t.Fatalf("the rig seeded %d threads to dismiss, and each is taken", len(rig.dismissable))
	}
	root := rig.dismissable[rig.dismissed]
	rig.dismissed++
	rig.mu.Unlock()
	rig.Answered(t, "s-alpha's reply", apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", apitest.SessionAnswer("s-alpha", "The thread, answered")))
	page := apitest.GetMyReplies(t, rig.Handler, "alice", "?kind=agent")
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

func (rig *ReleaseOneRig) writerAsk(t *testing.T, question string) string {
	t.Helper()
	return rig.AnsweredID(t, "the writer's ask", apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/asks", map[string]any{
		"question": question, "actor": apitest.SessionActorOf(apitest.AskWriter),
		"options": []map[string]string{{"label": "Ship it", "description": "Release it today."}, {"label": "Do not file", "description": "Wait."}},
	}))
}

func (rig *ReleaseOneRig) waitFrameTo(t *testing.T, session, words string) apitest.CapturedFrame {
	t.Helper()
	return rig.waitFrame(t, "a frame to "+session+" naming "+words, func(frame apitest.CapturedFrame) bool {
		return frame.To == "session "+session && strings.Contains(frame.Event.Payload.Body, words)
	})
}

func (rig *ReleaseOneRig) capturedFramesOf(t *testing.T, to string) []apitest.CapturedFrame {
	t.Helper()
	return slices.DeleteFunc(rig.CapturedFrames(t), func(frame apitest.CapturedFrame) bool { return !strings.HasPrefix(frame.To, to) })
}

func (rig *ReleaseOneRig) MovedPost(t *testing.T, shape storetest.MessageShape) string {
	t.Helper()
	posts := rig.moved[shape]
	if len(posts) == 0 {
		t.Fatalf("the seed wrote no post of the shape %s", shape)
	}
	return posts[0]
}

func (rig *ReleaseOneRig) movedWithIntents(t *testing.T) []string {
	t.Helper()
	rows, err := rig.Database.Pool.Query(context.Background(),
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

func (rig *ReleaseOneRig) relayed(t *testing.T, post string) bool {
	t.Helper()
	if slices.ContainsFunc(rig.CapturedFrames(t), func(frame apitest.CapturedFrame) bool { return frame.Post() == post }) {
		return true
	}
	var pending bool
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select exists (select 1 from delivery_intents where post_id = $1::uuid and state = 'pending')`, post).Scan(&pending); err != nil {
		t.Fatalf("read whether %s holds a pending delivery intent: %v", post, err)
	}
	return !pending
}
