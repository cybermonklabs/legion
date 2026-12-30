//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type OwnDismissFixture struct {
	Handler  http.Handler
	Database *store.Store
	Issue    string
	document string
	token    string
	daemon   *BrokerCaller
}

func NewOwnDismissFixture(t *testing.T) *OwnDismissFixture {
	t.Helper()
	live := true
	var sent []map[string]any
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	rig := NewBrokerTokenRigOn(t, TestServerOptions{
		EnvoyURL: listener.URL, ParentStatusRuleProjects: []string{"OWND"},
	})
	handler, database := rig.Handler, rig.Database
	daemon := NewBrokerCaller(t)
	rig.Broker.Says("own-dismiss-daemon", LiveDaemonTokenOf(daemon.Jkt, "OWND"))
	issue := apitest.CreateInteractionIssue(t, handler, "OWND", "Own answers and replies", "A spec")
	apitest.AssignIssue(t, handler, issue.Key, "bob")
	document := CreateProjectDocument(t, handler, "OWND", "Runbook", "# Runbook\n\nStep one.\n")
	return &OwnDismissFixture{
		Handler: handler, Database: database, Issue: issue.Key, document: document.ID,
		token:  apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token,
		daemon: daemon,
	}
}

func OwnDismissInventory(f *OwnDismissFixture) []apitest.OwnDismissRow {
	const (
		v1Answer = "POST /api/v1/asks/{id}/answer"
		v2Answer = "PUT /api/v2/asks/{id}/state (answered)"
		v1Review = "POST /api/v1/artifacts/{id}/reviews or /api/v1/artifacts/{id}/versions/{number}/reviews"
		v2Review = "POST /api/v2/artifacts/{id}/reviews"
	)
	rows := []apitest.OwnDismissRow{
		{Name: "answer", Site: apitest.AnswerSite, Route: v1Answer, Dismisses: true, Drive: f.Answer("v1")},
		{Name: "answer v2", Site: apitest.CloseSite, Route: v2Answer, Dismisses: true, Drive: f.Answer("v2")},
		{Name: "approval review", Site: apitest.ReviewSite, Route: v1Review, Dismisses: true, Drive: f.Review("OWNR", "v1", "approved")},
		{Name: "approval review v2", Site: apitest.ReviewSite, Route: v2Review, Dismisses: true, Drive: f.Review("OWNV", "v2", "approved")},
		{Name: "request for changes review", Site: apitest.ReviewSite, Route: v1Review, Dismisses: true, Drive: f.Review("OWNG", "v1", "changes_requested")},
		{Name: "request for changes review v2", Site: apitest.ReviewSite, Route: v2Review, Dismisses: true, Drive: f.Review("OWNJ", "v2", "changes_requested")},
		{Name: "ask answer row", Site: apitest.SettleSite, Route: v1Answer + "; " + v2Answer + "; " + v1Review + "; " + v2Review, Dismisses: true, Drive: f.Answer("v1")},
		{Name: "another person's answer", Site: apitest.AnswerSite, Route: v1Answer + ", as carol", ClosesNone: true,
			Drive: func(t *testing.T) apitest.OwnWrite {
				ask := f.CreateAsk(t, "bob", "v1")
				f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
				apitest.AnswerAskForChange(t, f.Handler, ask.ID, "carol", "Ship", nil)
				return apitest.OwnWrite{Person: "alice", RootID: ask.ID}
			}},
		{Name: "answer through a personal token", Site: apitest.AnswerSite, Route: v1Answer,
			Drive: func(t *testing.T) apitest.OwnWrite {
				ask := f.CreateAsk(t, "bob", "v1")
				f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
				response := apitest.AnswerAsToken(t, f.Handler, ask.ID, f.token, apitest.ActingSession, map[string]any{"selected": []string{"Ship"}})
				apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
				return apitest.OwnWrite{Person: "alice", RootID: ask.ID}
			}},
		{Name: "carried approval", Site: "docs/approval_carry.go#answerApprovalAsk asks.Answered", Route: "POST /api/v1/artifacts/{id}/edits",
			Drive: func(t *testing.T) apitest.OwnWrite {
				issue := apitest.CreateInteractionIssue(t, f.Handler, "OWNC", "A carried approval", "A spec")
				apitest.AssignIssue(t, f.Handler, issue.Key, "bob")
				apitest.ReviewDocument(t, f.Handler, issue.PrimaryArtifactID, "alice", "approved", "")
				apitest.ReviseDocument(t, f.Handler, issue.PrimaryArtifactID, "A spec", "A revised spec", 2)
				request := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID)
				f.SeedAskWithReaderThread(t, issue.Key, request.ID)
				apitest.ReviseDocument(t, f.Handler, issue.PrimaryArtifactID, "A revised spec", "A spec", 3)
				carried := ReadBlockAsk(t, f.Handler, request.ID)
				if carried.State != "answered" || carried.Answer == nil || carried.Answer.User != "alice" {
					t.Fatalf("carried approval = state %q answer %#v, want alice's earlier approval", carried.State, carried.Answer)
				}
				return apitest.OwnWrite{Person: "alice", RootID: request.ID}
			}},
		{Name: "restored ask", Site: "docs/ask_blocks.go#restoreRetractedAsk asks.Restored", Route: "document settlement after a document edit",
			Reason: "the restoration copies an earlier answer from the event log; it does not accept a new answer from the editor"},
		{Name: "decline", Site: "docs/ask_row.go#PlanAskResolution asks.Resolved", Route: "POST /api/v1/asks/{id}/decline", Dismisses: true, Drive: f.Decline("v1")},
		{Name: "decline v2", Site: "docs/ask_row.go#PlanAskResolution asks.Resolved", Route: "PUT /api/v2/asks/{id}/state (declined)", Dismisses: true, Drive: f.Decline("v2")},
		{Name: "the asking session's resolve", Site: "docs/ask_row.go#PlanAskResolution asks.Resolved", Route: "POST /api/v1/asks/{id}/resolve, as the asking session",
			Drive: func(t *testing.T) apitest.OwnWrite {
				ask := OpenAskAs(t, f.Handler, f.Issue, apitest.SessionActor()["id"].(string), "Should we ship?")
				f.SeedAskWithReaderThread(t, f.Issue, ask)
				response := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve", map[string]any{
					"kind": "resolved", "reason": "Settled in the review.", "actor": apitest.SessionActor(),
				})
				apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
				return apitest.OwnWrite{Person: "alice", RootID: ask}
			}},
		{Name: "withdrawal v2", Site: "docs/ask_row.go#PlanAskResolution asks.Resolved", Route: "PUT /api/v2/asks/{id}/state (retracted)",
			Drive: func(t *testing.T) apitest.OwnWrite {
				ask := f.CreateAsk(t, "alice", "v1")
				apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "I have an update.", "ask_id": ask.ID}, "bob")
				f.RequireInboxThread(t, ask.ID)
				response := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{"state": "retracted", "reason": "No longer needed."}, "alice")
				apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
				return apitest.OwnWrite{Person: "alice", RootID: ask.ID}
			}},
		{Name: "reopened ask", Site: "docs/ask_row.go#WriteRestoredAsks asks.Reopened", Route: "issue reopen",
			Reason: "reopen clears an ask's answer; it records no answer by the caller"},
		{Name: "ask create", Site: "api/asks.go#openAsk insert asks", Route: "POST /api/v1/issues/{key}/asks or /api/v1/artifacts/{id}/asks",
			Drive: func(t *testing.T) apitest.OwnWrite {
				return apitest.OwnWrite{Person: "alice", RootID: f.CreateAsk(t, "alice", "v1").ID}
			}},
		{Name: "ask create v2", Site: "api/asks.go#openAsk insert asks", Route: "POST /api/v2/issues/{key}/asks or /api/v2/artifacts/{id}/asks",
			Drive: func(t *testing.T) apitest.OwnWrite {
				return apitest.OwnWrite{Person: "alice", RootID: f.CreateAsk(t, "alice", "v2").ID}
			}},
		{Name: "approval request", Site: "api/reviews.go#openApprovalAsk insert asks", Route: "POST /api/v1/artifacts/{id}/approval-requests or /api/v2/artifacts/{id}/approval-requests",
			Drive: func(t *testing.T) apitest.OwnWrite {
				issue := apitest.CreateInteractionIssue(t, f.Handler, "OWNQ", "A requested spec", "A spec")
				return apitest.OwnWrite{Person: "alice", RootID: apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID).ID}
			}},
		{Name: "ask block", Site: "docs/ask_blocks.go#createAskBlock insert asks", Route: "POST /api/v1/artifacts/{id}/edits",
			Drive: func(t *testing.T) apitest.OwnWrite {
				issue := apitest.CreateInteractionIssue(t, f.Handler, "OWNB", "A decision block", "Context\n")
				asks := apitest.InsertDecisionBlocks(t, f.Handler, issue.Key, issue.PrimaryArtifactID, apitest.WaveAsk, 2,
					map[string]string{"wave": "How many regions take the first wave?"})
				return apitest.OwnWrite{Person: "alice", RootID: asks["wave"]}
			}},
		{Name: "comment reply", Site: apitest.CommentSite, Route: "POST /api/v1/issues/{key}/comments (reply_to)", Keeps: true, Drive: f.commentReply("v1", "issues/"+f.Issue, apitest.SeededByBob)},
		{Name: "comment reply v2", Site: apitest.CommentSite, Route: "POST /api/v2/issues/{key}/comments (reply_to)", Keeps: true, Drive: f.commentReply("v2", "issues/"+f.Issue, apitest.SeededByBob)},
		{Name: "comment reply after a session's reply", Site: apitest.CommentSite, Route: "POST /api/v1/issues/{key}/comments (reply_to)", Keeps: true, Drive: f.commentReply("v1", "issues/"+f.Issue, apitest.SeededBySession)},
		{Name: "document comment reply", Site: apitest.CommentSite, Route: "POST /api/v1/artifacts/{id}/comments (reply_to)", Keeps: true, Drive: f.commentReply("v1", "artifacts/"+f.document, apitest.SeededByBob)},
		{Name: "document comment reply v2", Site: apitest.CommentSite, Route: "POST /api/v2/artifacts/{id}/comments (reply_to)", Keeps: true, Drive: f.commentReply("v2", "artifacts/"+f.document, apitest.SeededByBob)},
		{Name: "document comment reply after a session's reply", Site: apitest.CommentSite, Route: "POST /api/v1/artifacts/{id}/comments (reply_to)", Keeps: true, Drive: f.commentReply("v1", "artifacts/"+f.document, apitest.SeededBySession)},
		{Name: "ask comment reply", Site: apitest.QueueCommentSite, Route: "POST /api/v1/issues/{key}/comments (ask_id)", Keeps: true,
			Drive: func(t *testing.T) apitest.OwnWrite {
				ask := f.CreateAsk(t, "bob", "v1")
				f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
				reply := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "I agree.", "ask_id": ask.ID}, "alice")
				return apitest.OwnWrite{Person: "alice", RootID: ask.ID, At: reply.CreatedAt}
			}},
		{Name: "answered ask comment reply", Site: apitest.QueueCommentSite, Route: "POST /api/v1/issues/{key}/comments (ask_id), after the person's own answer", Keeps: true, Drive: f.answeredAskReply},
		{Name: "root comment", Site: apitest.QueueCommentSite, Route: "POST /api/v1/issues/{key}/comments",
			Drive: func(t *testing.T) apitest.OwnWrite {
				root := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Who owns the rollback?"}, "alice")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID}
			}},
		{Name: "daemon's notice comment", Site: apitest.CommentSite, Route: "POST /api/v2/issues/{key}/notice-comments",
			Drive: func(t *testing.T) apitest.OwnWrite {
				request := f.daemon.Presenting(t, http.MethodPost, "/api/v2/issues/"+f.Issue+"/notice-comments", "own-dismiss-daemon", map[string]any{
					"body": "The build passed.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: "legion-daemon:OWND"},
				})
				response := httptest.NewRecorder()
				f.Handler.ServeHTTP(response, request)
				apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
				comment := apitest.DecodeBody[model.Comment](t, response)
				if comment.Author.Kind != "session" || comment.Author.ID != "legion-daemon:OWND" || !comment.Author.Proven ||
					comment.ReplyTo != nil || comment.AskID != nil {
					t.Fatalf("notice = %#v, want a root comment by the proven daemon", comment)
				}
				return apitest.OwnWrite{Person: "alice", RootID: comment.ID}
			}},
		{Name: "another person's reply", Site: apitest.CommentSite, Route: "POST /api/v1/issues/{key}/comments (reply_to), as bob",
			Drive: func(t *testing.T) apitest.OwnWrite {
				root := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Is the banner final?"}, "alice")
				apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "It is.", "reply_to": root.ID}, "bob")
				f.RequireInboxThread(t, root.ID)
				return apitest.OwnWrite{Person: "alice", RootID: root.ID}
			}},
		{Name: "comment through an agent's bearer", Site: apitest.CommentSite, Route: "POST /api/v1/issues/{key}/comments (reply_to), as a session",
			Drive: func(t *testing.T) apitest.OwnWrite {
				root := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Can a session check the build?"}, "alice")
				apitest.SessionComment(t, f.Handler, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "Checked.", "reply_to": root.ID})
				f.RequireInboxThread(t, root.ID)
				return apitest.OwnWrite{Person: "alice", RootID: root.ID}
			}},
		{Name: "session's comment reply", Site: apitest.SessionCommentSite, Route: "POST /api/v1/comments/{id}/reply", Drive: f.sessionCommentReply("v1")},
		{Name: "session's comment reply v2", Site: apitest.SessionCommentSite, Route: "POST /api/v2/comments/{id}/replies", Drive: f.sessionCommentReply("v2")},
		{Name: "issue message reply", Site: apitest.CommentSite, Route: "POST /api/v1/issues/{key}/messages (in_reply_to)", Keeps: true, Drive: f.issueMessageReply("v1", apitest.SeededByBob)},
		{Name: "issue message reply v2", Site: apitest.CommentSite, Route: "POST /api/v2/issues/{key}/messages (in_reply_to)", Keeps: true, Drive: f.issueMessageReply("v2", apitest.SeededByBob)},
		{Name: "issue message reply after a session's reply", Site: apitest.CommentSite, Route: "POST /api/v1/issues/{key}/messages (in_reply_to)", Keeps: true, Drive: f.issueMessageReply("v1", apitest.SeededBySession)},
		{Name: "root issue message", Site: apitest.QueueCommentSite, Route: "POST /api/v1/issues/{key}/messages",
			Drive: func(t *testing.T) apitest.OwnWrite {
				root := apitest.OwnDismissMessage(t, f.Handler, "/api/v1/issues/"+f.Issue+"/messages", map[string]any{"body": "Who takes the pager tonight?"}, "alice")
				return apitest.OwnWrite{Person: "alice", RootID: root.ID}
			}},
		{Name: "reply to a session's direct message", Site: apitest.CommentSite, Route: "POST /api/v1/agents/{session_id}/messages (in_reply_to)", Keeps: true, Drive: f.agentReply("v1", "")},
		{Name: "reply to a session's direct message v2", Site: apitest.CommentSite, Route: "POST /api/v2/agents/{session_id}/messages (in_reply_to)", Keeps: true, Drive: f.agentReply("v2", "")},
		{Name: "root direct message", Site: apitest.CommentSite, Route: "POST /api/v1/agents/{session_id}/messages",
			Drive: func(t *testing.T) apitest.OwnWrite {
				response := apitest.PostAgentMessage(t, f.Handler, "s1", map[string]any{"body": "Start the canary.", "delivery": "btw"}, "alice")
				apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
				return apitest.OwnWrite{Person: "alice", RootID: apitest.DecodeBody[model.Message](t, response).ID, Agent: true}
			}},
		{Name: "reply through a personal token", Site: apitest.CommentSite, Route: "POST /api/v1/agents/{session_id}/messages (in_reply_to), as an agent acting for alice", Drive: f.agentReply("v1", f.token)},
		{Name: "session's message reply", Site: apitest.SessionCommentSite, Route: "POST /api/v1/messages/{id}/reply",
			Drive: func(t *testing.T) apitest.OwnWrite {
				root, _ := apitest.AgentThread(t, f.Handler, "btw", "Did the migration run?", "It ran.")
				f.RequireInboxThread(t, root.ID)
				return apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true}
			}},
		{Name: "session's message reply v2", Site: apitest.SessionCommentSite, Route: "POST /api/v2/messages/{id}/replies",
			Drive: func(t *testing.T) apitest.OwnWrite {
				response := apitest.PostAgentMessage(t, f.Handler, "s1", map[string]any{"body": "Did the migration run?", "delivery": "btw"}, "alice")
				apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
				root := apitest.DecodeBody[model.Message](t, response)
				response = apitest.BearerRequest(t, f.Handler, http.MethodPost, "/api/v2/messages/"+root.ID+"/replies", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "It ran.",
				})
				apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
				f.RequireInboxThread(t, root.ID)
				return apitest.OwnWrite{Person: "alice", RootID: root.ID, Agent: true}
			}},
		{Name: "broadcast copy", Site: apitest.OwnDirectPostSite, Route: "POST /api/v1/broadcasts and POST /api/v2/broadcasts",
			Drive: func(t *testing.T) apitest.OwnWrite {
				response := apitest.PostBroadcast(t, f.Handler, map[string]any{"body": "Status?", "delivery": "btw", "session_ids": []string{"s1"}}, "alice")
				apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
				broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, response)
				if len(broadcast.Recipients) != 1 {
					t.Fatalf("broadcast wrote %d recipients, want s1", len(broadcast.Recipients))
				}
				return apitest.OwnWrite{Person: "alice", RootID: broadcast.Recipients[0].Message.ID, Agent: true}
			}},
		{Name: "issue write's system comment", Site: apitest.SystemCommentSite, Route: "POST /api/v1/issues/{key}/status-change",
			Drive: func(t *testing.T) apitest.OwnWrite {
				apitest.CreateTestProject(t, f.Handler, apitest.RuleProject)
				rig := RuleRig{Handler: f.Handler, Database: f.Database}
				root := rig.File(t, "Root closed with its child", "in_progress", "")
				child := rig.File(t, "Child closed with it", "todo", root)
				write := apitest.StatusChangeOf(root, map[string]any{"status": "done", "include_children": true})
				apitest.RequireOwnWriteStatus(t, rig.Send(t, write), http.StatusOK)
				var id string
				if err := f.Database.Pool.QueryRow(t.Context(), `select id::text from comments where issue_key = $1 and author->>'kind' = 'system'`, child).Scan(&id); err != nil {
					t.Fatalf("read the system comment on %s: %v", child, err)
				}
				return apitest.OwnWrite{Person: "alice", RootID: id}
			}},
		{Name: "plan dependency notice", Site: "api/plan_dependencies.go#queuePlanTaskNotice queueCommentRow",
			Route:  "PUT /api/v1/issues/{key}/plans/{id} and PUT /api/v2/issues/{key}/plans/{id}",
			Reason: "Dispatch starts a comment thread as a system actor when a selected plan removes a task an issue awaits"},
		{Name: "task workflow notice", Site: "api/task_dependent_notices.go#appendTaskNoticeMessages queueCommentRow",
			Route:  "PUT /api/v1/issues/{key}/plans/{id}, PUT /api/v2/issues/{key}/plans/{id}, PUT /api/v2/issues/{key}/runs/{run}/reports, or check-state settlement",
			Reason: "Dispatch starts a comment thread on the issue, addressed to the affected session, as a system actor"},
		{Name: "cancelled worker's notice", Site: "api/task_dependent_notices.go#appendTaskNoticeMessages queueCommentRow",
			Route:  "PUT /api/v1/issues/{key}/plans/{id} and PUT /api/v2/issues/{key}/plans/{id}",
			Reason: "Dispatch starts a direct conversation with the session whose task the plan cancelled as a system actor"},
		{Name: "system note", Site: apitest.SystemCommentSite, Route: "no HTTP route",
			Reason: "the internal system-message publisher starts a thread as a system actor"},
		{Name: "rewrite's side question", Site: apitest.OwnDirectPostSite,
			Route:  "POST /api/v1/asks/{id}/rewrites and POST /api/v2/asks/{id}/rewrites, in the background run the route starts",
			Reason: "the rewrite's run starts a thread to the asking session as Dispatch's own reviewer actor; it is no write of the person who pressed Rewrite"},
		{Name: "ask catch-up", Site: "docs/decision_step_catch_up.go#applyCaughtUpEvent asks.Recorded", Route: "no HTTP route",
			Reason: "the boot step replays another build's settled ask rather than accepting an answer"},
		{Name: "ask backfill", Site: "graphcensus/backfill_asks.go#writeAskBatch asks.AnswerFacts", Route: "no HTTP route",
			Reason: "the backfill states the facts an older ask row already holds; it writes no answer to that row"},
		{Name: "previous release's Send", Site: "store/storetest/send_request_key_column.go#SendRequestKeyColumnInsert insert messages", Route: "no HTTP route (storetest)",
			Reason: "a test writes a message as the release before message_send_request_keys stored it, to migrate that row; it is no person's write"},
	}
	for _, seed := range []struct{ name, site string }{
		{"seed's ask", "cmd/dispatch-seed/write_items.go#writeAsks insert asks"},
		{"seed's answer", "cmd/dispatch-seed/write_deliveries.go#transitionAsk asks.Answered"},
		{"seed's decline", "cmd/dispatch-seed/write_deliveries.go#transitionAsk asks.Resolved"},
		{"seed's answer facts", "cmd/dispatch-seed/write_items.go#askStoreWrite asks.AnswerFacts"},
		{"seed's comment", "cmd/dispatch-seed/write_items.go#writeComments insert comments"},
		{"seed's thread post", "cmd/dispatch-seed/write_items.go#writeMessages insert comments"},
		{"seed's inbox reader conversation", "cmd/dispatch-seed/inbox_reader.go#writeReaderConversations insert comments"},
	} {
		rows = append(rows, apitest.OwnDismissRow{Name: seed.name, Site: seed.site, Route: "no HTTP route (dispatch-seed)",
			Reason: "the seed inserts generated history, not a person's own write"})
	}
	for _, shape := range []struct{ name, site string }{
		{"moved posts' fixture ask", "store/storetest/message_shapes.go#unrequestedShapes insert asks"},
		{"moved posts' fixture cited message", "store/storetest/message_shapes.go#requestedShapes insert messages"},
		{"moved posts' fixture message", "store/storetest/message_shapes.go#message insert messages"},
	} {
		rows = append(rows, apitest.OwnDismissRow{Name: shape.name, Site: shape.site, Route: "no HTTP route (storetest)",
			Reason: "a test writes the posts a release before this one stored as messages, to carry them; it is no person's write"})
	}
	for _, copied := range []struct{ name, site string }{
		{"moved posts' copy of a thread's message", "store/moved_posts_copy.go#movedPostsCopySteps insert comments"},
		{"moved posts' copy of a message no root reaches", "store/moved_posts_copy_rootless.go#movedRootlessComments insert comments"},
	} {
		rows = append(rows, apitest.OwnDismissRow{Name: copied.name, Site: copied.site, Route: "no HTTP route (the release pass moved-posts-copy)",
			Reason: "the copy carries each post a release before this one stored as a message to its comment; it is no person's write"})
	}
	for _, seed := range []struct{ name, site string }{
		{"list seed's asks", "store/storetest/listseed/listseed.go#asksStatement insert asks"},
		{"list seed's thread asks", "store/storetest/listseed/listseed.go#threadAsksStatement insert asks"},
		{"list seed's issue comments", "store/storetest/listseed/listseed.go#issueCommentsStatement insert comments"},
		{"list seed's document comments", "store/storetest/listseed/listseed.go#documentCommentsStatement insert comments"},
		{"list seed's direct posts", "store/storetest/listseed/listseed.go#rootsStatement insert comments"},
		{"list seed's sessions' answers", "store/storetest/listseed/listseed.go#answersStatement insert comments"},
		{"list seed's answers to answers", "store/storetest/listseed/listseed.go#answersAgainStatement insert comments"},
		{"list seed's own replies", "store/storetest/listseed/listseed.go#ownRepliesStatement insert comments"},
	} {
		rows = append(rows, apitest.OwnDismissRow{Name: seed.name, Site: seed.site, Route: "no HTTP route (storetest)",
			Reason: "the list seed inserts generated history into a list-page test's or the load stack's database before the reads they measure, not a person's own write"})
	}
	rows = append(rows, apitest.OwnDismissRow{Name: "issue list seed's board asks", Site: "store/storetest/issuelistseed/issuelistseed.go#writeBoard insert asks",
		Route:  "no HTTP route (storetest)",
		Reason: "the issue list seed inserts generated open asks into an issue-list test's or the load stack's database before the reads they measure, not a person's own write"})
	return rows
}

func (f *OwnDismissFixture) CreateAsk(t *testing.T, person, version string) model.Ask {
	t.Helper()
	response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/"+version+"/issues/"+f.Issue+"/asks", map[string]any{
		"question": "Should we ship?", "options": []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
	}, person)
	apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
	return apitest.DecodeBody[model.Ask](t, response)
}

func (f *OwnDismissFixture) SeedAskWithReaderThread(t *testing.T, issue, id string) {
	t.Helper()
	apitest.CreateThreadComment(t, f.Handler, issue, map[string]any{"body": "What is left to check?", "ask_id": id}, "alice")
	apitest.SessionComment(t, f.Handler, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "The smoke test.", "ask_id": id})
	f.RequireInboxThread(t, id)
}

func (f *OwnDismissFixture) Answer(version string) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		ask := f.CreateAsk(t, "bob", "v1")
		f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
		if version == "v1" {
			apitest.AnswerAskForChange(t, f.Handler, ask.ID, "alice", "Ship", nil)
		} else {
			response := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
				"state": "answered", "selected": []string{"Ship"}, "expected_edited_at": ask.EditedAt,
			}, "alice")
			apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		}
		return f.AnsweredWrite(t, ask.ID)
	}
}

func (f *OwnDismissFixture) Review(project, version, state string) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		reason := ""
		if state == "changes_requested" {
			reason = "Name the rollback step."
		}
		issue := apitest.CreateInteractionIssue(t, f.Handler, project, "A reviewed spec", "A spec")
		apitest.AssignIssue(t, f.Handler, issue.Key, "bob")
		request := apitest.RequestApproval(t, f.Handler, issue.PrimaryArtifactID)
		f.SeedAskWithReaderThread(t, issue.Key, request.ID)
		if version == "v1" {
			apitest.ReviewDocument(t, f.Handler, issue.PrimaryArtifactID, "alice", state, reason)
		} else {
			body := map[string]any{"state": state, "version": 1}
			if reason != "" {
				body["reason"] = reason
			}
			response := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/reviews", body, "alice")
			apitest.RequireOwnWriteStatus(t, response, http.StatusCreated)
		}
		return f.AnsweredWrite(t, request.ID)
	}
}

func (f *OwnDismissFixture) Decline(version string) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		ask := f.CreateAsk(t, "bob", "v1")
		f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
		var response *httptest.ResponseRecorder
		if version == "v1" {
			response = apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/decline", map[string]any{"note": "Not mine to answer."}, "alice")
		} else {
			response = apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
				"state": "declined", "reason": "Not mine to answer.",
			}, "alice")
		}
		apitest.RequireOwnWriteStatus(t, response, http.StatusOK)
		declined := ReadBlockAsk(t, f.Handler, ask.ID)
		if declined.State != "resolved" || declined.Resolution == nil || declined.Resolution.Kind != model.AskResolutionDeclined {
			t.Fatalf("ask %s = state %q resolution %#v, want alice's decline", ask.ID, declined.State, declined.Resolution)
		}
		return apitest.OwnWrite{Person: "alice", RootID: ask.ID, At: declined.Resolution.At.Truncate(time.Microsecond)}
	}
}

func (f *OwnDismissFixture) AnsweredWrite(t *testing.T, id string) apitest.OwnWrite {
	t.Helper()
	ask := ReadBlockAsk(t, f.Handler, id)
	if ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" {
		t.Fatalf("ask %s = state %q answer %#v, want alice's answer", id, ask.State, ask.Answer)
	}
	return apitest.OwnWrite{Person: "alice", RootID: id, At: ask.Answer.At}
}

func (f *OwnDismissFixture) commentReply(version, owner string, by apitest.ReplySeed) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		seed := "/api/v1/" + owner + "/comments"
		root := apitest.OwnDismissComment(t, f.Handler, seed, map[string]any{"body": "Ready to merge?"}, "bob")
		apitest.OwnDismissComment(t, f.Handler, seed, map[string]any{"body": "Running checks.", "reply_to": root.ID}, "alice")
		unread := map[string]any{"body": "Checks passed.", "reply_to": root.ID}
		if by == apitest.SeededBySession {
			apitest.SessionComment(t, f.Handler, seed, unread)
		} else {
			apitest.OwnDismissComment(t, f.Handler, seed, unread, "bob")
		}
		f.RequireInboxThread(t, root.ID)
		path := "/api/" + version + "/" + owner + "/comments"
		reply := apitest.OwnDismissComment(t, f.Handler, path, map[string]any{"body": "Merging now.", "reply_to": root.ID}, "alice")
		return apitest.OwnWrite{Person: "alice", RootID: root.ID, At: reply.CreatedAt}
	}
}

func (f *OwnDismissFixture) issueMessageReply(version string, by apitest.ReplySeed) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		resource := "/issues/" + f.Issue + "/messages"
		seed := "/api/v1" + resource
		root := apitest.OwnDismissMessage(t, f.Handler, seed, map[string]any{"body": "Is the deploy window open?"}, "bob")
		apitest.OwnDismissMessage(t, f.Handler, seed, map[string]any{"body": "Checking.", "in_reply_to": root.ID}, "alice")
		unread := map[string]any{"body": "Until six.", "in_reply_to": root.ID}
		if by == apitest.SeededBySession {
			unread["actor"] = apitest.SessionActor()
			apitest.SessionMessage(t, f.Handler, f.Issue, unread)
		} else {
			apitest.OwnDismissMessage(t, f.Handler, seed, unread, "bob")
		}
		f.RequireInboxThread(t, root.ID)
		reply := apitest.OwnDismissMessage(t, f.Handler, "/api/"+version+resource, map[string]any{"body": "Thanks.", "in_reply_to": root.ID}, "alice")
		return apitest.OwnWrite{Person: "alice", RootID: root.ID, At: reply.CreatedAt}
	}
}

func (f *OwnDismissFixture) answeredAskReply(t *testing.T) apitest.OwnWrite {
	t.Helper()
	ask := f.CreateAsk(t, "bob", "v1")
	f.SeedAskWithReaderThread(t, f.Issue, ask.ID)
	apitest.AnswerAskForChange(t, f.Handler, ask.ID, "alice", "Ship", nil)
	RequireOwnDismissal(t, f, f.AnsweredWrite(t, ask.ID))
	apitest.SessionComment(t, f.Handler, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{"body": "The canary is out.", "ask_id": ask.ID})
	RequireOwnDismissalCleared(t, f, apitest.OwnWrite{Person: "alice", RootID: ask.ID})
	reply := apitest.CreateThreadComment(t, f.Handler, f.Issue, map[string]any{"body": "Tell me when every region has it.", "ask_id": ask.ID}, "alice")
	return apitest.OwnWrite{Person: "alice", RootID: ask.ID, At: reply.CreatedAt}
}

func (f *OwnDismissFixture) sessionCommentReply(version string) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		root := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, f.Handler, f.Issue, map[string]any{
			"body": "Can this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
		}))
		SettledCommentDeliveries(t, f.Database, root.ID)
		path := "/api/v1/comments/" + root.ID + "/reply"
		if version == "v2" {
			path = "/api/v2/comments/" + root.ID + "/replies"
		}
		reply := apitest.BearerRequest(t, f.Handler, http.MethodPost, path, map[string]any{
			"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it can ship.",
		})
		apitest.RequireOwnWriteStatus(t, reply, http.StatusCreated)
		f.RequireInboxThread(t, root.ID)
		return apitest.OwnWrite{Person: "alice", RootID: root.ID}
	}
}

func (f *OwnDismissFixture) agentReply(version, token string) func(*testing.T) apitest.OwnWrite {
	return func(t *testing.T) apitest.OwnWrite {
		root, answer := apitest.AgentThread(t, f.Handler, "btw", "Can you look at the build?", "Looking now.")
		f.RequireInboxThread(t, root.ID)
		reply := apitest.OwnDismissAgentReplyAt(t, f.Handler, "/api/"+version+"/agents/s1/messages", answer.ID, "Thanks, tell me when it is green.", token)
		return apitest.OwnWrite{Person: "alice", RootID: root.ID, At: reply.CreatedAt, Agent: true}
	}
}

func (f *OwnDismissFixture) RequireInboxThread(t *testing.T, id string) {
	t.Helper()
	if !slices.Contains(apitest.ThreadsInState(t, f.Handler, "alice", "inbox"), id) {
		t.Fatalf("setup: alice's Inbox does not list thread %s before the write", id)
	}
}

func RequireOwnDismissal(t *testing.T, f *OwnDismissFixture, written apitest.OwnWrite) {
	t.Helper()
	if mark := apitest.ProjectedDismissal(t, f.Database, written); mark == nil || !mark.Equal(written.At) {
		t.Errorf("%s's dismissal of %s = %v, want the write's moment %s", written.Person, written.RootID, mark, written.At)
	}
	if slices.Contains(apitest.ThreadsInState(t, f.Handler, written.Person, "inbox"), written.RootID) {
		t.Errorf("%s's Inbox still lists %s after their own write", written.Person, written.RootID)
	}
	dismissed := apitest.GetMyReplies(t, f.Handler, written.Person, "?kind=reply,agent&state=dismissed")
	for _, row := range dismissed.Rows {
		if row.ThreadID == written.RootID {
			if row.DismissedAt == nil || !row.DismissedAt.Equal(written.At) {
				t.Errorf("%s's Dismissed view dates %s at %v, want %s", written.Person, written.RootID, row.DismissedAt, written.At)
			}
			if row.Unread {
				t.Errorf("%s's Dismissed view lists %s unread after their own write, want it read", written.Person, written.RootID)
			}
			return
		}
	}
	t.Errorf("%s's Dismissed view does not list %s after their own write", written.Person, written.RootID)
}

func RequireNoOwnDismissal(t *testing.T, f *OwnDismissFixture, written apitest.OwnWrite) {
	t.Helper()
	if mark := apitest.ProjectedDismissal(t, f.Database, written); mark != nil {
		t.Errorf("%s's dismissal of %s = %s, want none", written.Person, written.RootID, *mark)
	}
	if slices.Contains(apitest.ThreadsInState(t, f.Handler, written.Person, "dismissed"), written.RootID) {
		t.Errorf("%s's Dismissed view unexpectedly lists %s", written.Person, written.RootID)
	}
}

func RequireOwnReplyKeeps(t *testing.T, f *OwnDismissFixture, written apitest.OwnWrite) {
	t.Helper()
	RequireNoOwnDismissal(t, f, written)
	inbox := apitest.GetMyReplies(t, f.Handler, written.Person, "?kind=reply,agent&state=inbox")
	if row := apitest.ReplyRow(t, inbox, written.RootID); row.Unread || row.UnreadCount != 0 {
		t.Errorf("%s's Inbox lists %s with unread=%t unread_count=%d after their own reply, want it read",
			written.Person, written.RootID, row.Unread, row.UnreadCount)
	}
}

func RequireOwnDismissalCleared(t *testing.T, f *OwnDismissFixture, written apitest.OwnWrite) {
	t.Helper()
	RequireNoOwnDismissal(t, f, written)
	inbox := apitest.GetMyReplies(t, f.Handler, written.Person, "?kind=reply,agent&state=inbox")
	if row := apitest.ReplyRow(t, inbox, written.RootID); !row.Unread || row.UnreadCount != 1 {
		t.Errorf("%s's returned thread %s = unread %v, unread_count %d, want one unread reply",
			written.Person, written.RootID, row.Unread, row.UnreadCount)
	}
	if !slices.Contains(apitest.UnreadThreads(t, f.Handler, written.Person), written.RootID) {
		t.Errorf("%s's unread Inbox does not list %s after somebody else wrote", written.Person, written.RootID)
	}
}
