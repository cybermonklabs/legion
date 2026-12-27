package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestCompatiblePostCountsAPIRoutes(t *testing.T) {
	t.Parallel()
	k := newKeptServers(t)
	handler := k.handlers[0]
	createReferenceAPIProject(t, handler, "COUNT")
	target := createReferenceAPIIssue(t, handler, "COUNT")
	sourceResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "COUNT", "title": "Independent source for inbound links",
	}, "alice")
	if sourceResponse.Code != http.StatusCreated {
		t.Fatalf("create source issue: status=%d body=%s", sourceResponse.Code, sourceResponse.Body.String())
	}
	source := decodeBody[model.Issue](t, sourceResponse)
	doc := createProjectDocument(t, handler, "COUNT", "Notes", "# Notes\n")

	opened := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+target.Key+"/asks", map[string]any{
		"question": "Count direct sources?",
	}, "alice")
	if opened.Code != http.StatusCreated {
		t.Fatalf("open ask: status=%d body=%s", opened.Code, opened.Body.String())
	}
	ask := decodeBody[askBacklinkCount](t, opened).ID

	seedExec(t, k.database, "drop comments_one_owner for release-one direct comment fixture",
		`alter table comments drop constraint comments_one_owner`)
	k.settle()
	k.requireStored(ask, "initially")

	requirePending := func(kind string, want int) {
		t.Helper()
		var got int
		if err := k.database.Pool.QueryRow(t.Context(), `select count(*) from backlink_pending where kind = $1`, kind).Scan(&got); err != nil {
			t.Fatalf("count backlink_pending of kind %q: %v", kind, err)
		}
		if got != want {
			t.Fatalf("backlink_pending rows of kind %q = %d, want %d", kind, got, want)
		}
	}

	requireCounts := func(when string, wantIssue, wantAsk int) {
		t.Helper()
		requireIssueBacklinkCount(t, handler, target.Key, wantIssue)
		for i, h := range k.handlers {
			got := askReadCount(t, k.read(h, "/api/v1/asks/"+ask, "alice"))
			if got == nil || *got != wantAsk {
				t.Fatalf("%s, server %d GET /api/v1/asks/%s referenced_by_count = %v, want %d", when, i+1, ask, got, wantAsk)
			}
		}
		v2Read := dispatchRequest(t, handler, http.MethodGet, "/api/v2/asks/"+ask, nil, "alice")
		if v2Read.Code != http.StatusOK {
			t.Fatalf("%s, GET /api/v2/asks/%s: status=%d body=%s", when, ask, v2Read.Code, v2Read.Body.String())
		}
		v2Count := decodeBody[askBacklinkCount](t, v2Read).ReferencedByCount
		if v2Count == nil || *v2Count != wantAsk {
			t.Fatalf("%s, GET /api/v2/asks/%s referenced_by_count = %v, want %d", when, ask, v2Count, wantAsk)
		}
		issueAsks := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key+"/asks", nil, "alice")
		if issueAsks.Code != http.StatusOK {
			t.Fatalf("%s, GET /api/v1/issues/%s/asks: status=%d body=%s", when, target.Key, issueAsks.Code, issueAsks.Body.String())
		}
		requireAskBacklinkCount(t, countsByAskID(decodeBody[[]askBacklinkCount](t, issueAsks)), ask, wantAsk)
		inbox := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, "alice")
		if inbox.Code != http.StatusOK {
			t.Fatalf("%s, GET /api/v1/inbox: status=%d body=%s", when, inbox.Code, inbox.Body.String())
		}
		requireAskBacklinkCount(t, countsByAskID(decodeBody[[]askBacklinkCount](t, inbox)), ask, wantAsk)
	}

	const baseIssue = 1
	requireCounts("initially", baseIssue, 0)

	directCommentRow := uuid.NewString()
	seedExec(t, k.database, "insert direct comment for row refs",
		`insert into comments (id, issue_key, artifact_id, author, body) values ($1::uuid, null, null, '{"kind":"user","id":"alice"}', 'Direct row')`,
		directCommentRow)
	requirePending("comment", 0)
	seedExec(t, k.database, "insert direct comment row refs",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('comment', $1, 'issue', $2, 'mentions'),
			('comment', $1, 'ask', $3, 'mentions')`,
		directCommentRow, target.Key, ask)

	directCommentBlock := uuid.NewString()
	seedExec(t, k.database, "insert direct comment for block refs",
		`insert into comments (id, issue_key, artifact_id, author, body) values ($1::uuid, null, null, '{"kind":"user","id":"alice"}', 'Direct block')`,
		directCommentBlock)
	requirePending("comment", 0)
	seedExec(t, k.database, "insert direct comment block",
		`insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, changed_revision, changed_at)
			values ($1::uuid, 'b1', 'comment/' || $1 || '#b1', 1, 'paragraph', 's', 'e', 1, now())`,
		directCommentBlock)
	seedExec(t, k.database, "insert direct comment block refs",
		`insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind) values
			($1::uuid, 'b1', 'comment/' || $1 || '#b1', 'issue', $2, 'mentions'),
			($1::uuid, 'b1', 'comment/' || $1 || '#b1', 'ask', $3, 'mentions')`,
		directCommentBlock, target.Key, ask)
	seedExec(t, k.database, "insert direct comment held refs",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('comment', $1, 'issue', $2, 'mentions'),
			('comment', $1, 'ask', $3, 'mentions')`,
		directCommentBlock, target.Key, ask)
	requireCounts("after direct comments before settle", baseIssue, 0)
	k.settle()
	if stored := k.stored(ask); stored.count != 0 {
		t.Fatalf("after direct comments, stored ask count = %+v, want 0", stored)
	}
	k.requireStored(ask, "after direct comments")
	requireCounts("after direct comments settled", baseIssue, 0)

	directMessageRow := uuid.NewString()
	seedExec(t, k.database, "insert direct message for row refs",
		`insert into messages (id, issue_key, author, body, target) values ($1::uuid, null, '{"kind":"user","id":"alice"}', 'Direct row', 'session:s-direct')`,
		directMessageRow)
	requirePending("message", 0)
	seedExec(t, k.database, "insert direct message row refs",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('message', $1, 'issue', $2, 'mentions'),
			('message', $1, 'ask', $3, 'mentions')`,
		directMessageRow, target.Key, ask)

	directMessageBlock := uuid.NewString()
	seedExec(t, k.database, "insert direct message for block refs",
		`insert into messages (id, issue_key, author, body, target) values ($1::uuid, null, '{"kind":"user","id":"alice"}', 'Direct block', 'session:s-direct')`,
		directMessageBlock)
	requirePending("message", 0)
	seedExec(t, k.database, "insert direct message block",
		`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, 'b1', 'message/' || $1 || '#b1', 1, 'paragraph', 's', 'e', now(), now())`,
		directMessageBlock)
	seedExec(t, k.database, "insert direct message block refs",
		`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind) values
			($1::uuid, 'b1', 'message/' || $1 || '#b1', 'issue', $2, 'mentions'),
			($1::uuid, 'b1', 'message/' || $1 || '#b1', 'ask', $3, 'mentions')`,
		directMessageBlock, target.Key, ask)
	seedExec(t, k.database, "insert direct message held refs",
		`insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('message', $1, 'issue', $2, 'mentions'),
			('message', $1, 'ask', $3, 'mentions')`,
		directMessageBlock, target.Key, ask)

	requireCounts("after direct messages before settle", baseIssue, 0)
	k.settle()
	if stored := k.stored(ask); stored.count != 0 {
		t.Fatalf("after direct messages, stored ask count = %+v, want 0", stored)
	}
	k.requireStored(ask, "after direct messages")
	requireCounts("after direct messages settled", baseIssue, 0)

	k.asWorker(`update backlink_counts set count = 17 where target_kind = 'ask' and target_id = $1`, ask)
	seedExec(t, k.database, "mark ask dirty", `insert into backlink_marks (target_kind, target_id) values ('ask', $1)`, ask)
	requireCounts("with dirty stored count before settle", baseIssue, 0)
	k.settle()
	if stored := k.stored(ask); stored.count != 0 {
		t.Fatalf("after dirty recomputation, stored ask count = %+v, want 0", stored)
	}
	k.requireStored(ask, "after dirty recomputation")
	requireCounts("after dirty recomputation settled", baseIssue, 0)

	citation := "See dispatch://" + target.Key + " and dispatch://" + target.Key + "/ask/" + ask + "."
	issueComment := createReferenceAPIComment(t, handler, source.Key, citation)
	requireCounts("after issue comment before settle", baseIssue+1, 1)
	k.settle()
	if stored := k.stored(ask); stored.count != 1 {
		t.Fatalf("after issue comment, stored ask count = %+v, want 1", stored)
	}
	k.requireStored(ask, "after issue comment")
	requireCounts("after issue comment settled", baseIssue+1, 1)

	docCommentResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/comments", map[string]any{
		"body": citation,
	}, "alice")
	if docCommentResp.Code != http.StatusCreated {
		t.Fatalf("create document comment: status=%d body=%s", docCommentResp.Code, docCommentResp.Body.String())
	}
	requireCounts("after document comment before settle", baseIssue+2, 2)
	k.settle()
	if stored := k.stored(ask); stored.count != 2 {
		t.Fatalf("after document comment, stored ask count = %+v, want 2", stored)
	}
	k.requireStored(ask, "after document comment")

	msgResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+source.Key+"/messages", map[string]any{
		"body": citation,
	}, "alice")
	if msgResp.Code != http.StatusCreated {
		t.Fatalf("create issue message: status=%d body=%s", msgResp.Code, msgResp.Body.String())
	}
	issueMessage := decodeBody[model.Message](t, msgResp)
	requireCounts("after issue message before settle", baseIssue+3, 3)
	k.settle()
	if stored := k.stored(ask); stored.count != 3 {
		t.Fatalf("after issue message, stored ask count = %+v, want 3", stored)
	}
	k.requireStored(ask, "after issue message")

	seedExec(t, k.database, "turn issue comment ownerless",
		`update comments set issue_key = null where id = $1::uuid`, issueComment.ID)
	requireCounts("after issue comment turned direct before settle", baseIssue+2, 2)
	k.settle()
	if stored := k.stored(ask); stored.count != 2 {
		t.Fatalf("after issue comment turned direct, stored ask count = %+v, want 2", stored)
	}
	k.requireStored(ask, "after issue comment turned direct")

	seedExec(t, k.database, "turn issue message direct",
		`update messages set issue_key = null, target = 'session:s-moved' where id = $1::uuid`, issueMessage.ID)
	requireCounts("after issue message turned direct before settle", baseIssue+1, 1)
	k.settle()
	if stored := k.stored(ask); stored.count != 1 {
		t.Fatalf("after issue message turned direct, stored ask count = %+v, want 1", stored)
	}
	k.requireStored(ask, "after issue message turned direct")
}

func TestDirectMessageAndBroadcastLeaveNoPendingPostMarks(t *testing.T) {
	t.Parallel()
	listener, _ := newBroadcastListener(t, broadcastSessions)
	handler, database := newTargetedMessageHandler(t, listener.URL)

	directResp := dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/planner/messages", map[string]any{
		"body": "Check status.", "delivery": "steer",
	}, "alice")
	if directResp.Code != http.StatusCreated {
		t.Fatalf("send direct message: status=%d body=%s", directResp.Code, directResp.Body.String())
	}

	broadcastResp := postBroadcast(t, handler, map[string]any{
		"body": "Stand down.", "delivery": "steer", "session_ids": []string{"planner", "tester"},
	}, "alice")
	if broadcastResp.Code != http.StatusCreated {
		t.Fatalf("send broadcast: status=%d body=%s", broadcastResp.Code, broadcastResp.Body.String())
	}

	seedExec(t, database, "drop comments_one_owner", `alter table comments drop constraint comments_one_owner`)
	seedExec(t, database, "insert ownerless comment",
		`insert into comments (issue_key, artifact_id, author, body) values (null, null, '{"kind":"user","id":"alice"}', 'Direct post')`)

	for _, kind := range []string{"message", "comment"} {
		var count int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from backlink_pending where kind = $1`, kind).Scan(&count); err != nil {
			t.Fatalf("count backlink_pending of kind %q: %v", kind, err)
		}
		if count != 0 {
			t.Fatalf("backlink_pending holds %d row(s) of kind %q after direct message, broadcast and ownerless comment; want 0", count, kind)
		}
	}

	var blockRows int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from backlink_pending where kind = 'message_block_row'`).Scan(&blockRows); err != nil {
		t.Fatalf("count backlink_pending message_block_row: %v", err)
	}
	if blockRows < 3 {
		t.Fatalf("backlink_pending holds %d message_block_row row(s), want at least 3 so the no-pending assertion is not vacuous", blockRows)
	}
}
