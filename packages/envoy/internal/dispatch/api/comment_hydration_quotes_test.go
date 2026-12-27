package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func readColdQuotedCommentPage(t *testing.T, served *server, database *store.Store, owned owner, target string, query pageQuery, caller model.Actor, quoteKinds [3]int) page[shapedComment] {
	t.Helper()
	ctx := context.Background()
	column, value, err := commentOwnerColumn(owned)
	if err != nil {
		t.Fatal(err)
	}
	var selected int
	var kinds [3]int
	if err := database.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where replies_to_block like 'comment/%'),
		       count(*) filter (where replies_to_block like 'ask/%'),
		       count(*) filter (where replies_to_block like 'message/%')
		from (select replies_to_block from comments where `+column+` = $1
		      order by created_at, id limit $2 offset $3) selected`, value, query.Limit, query.Offset).
		Scan(&selected, &kinds[0], &kinds[1], &kinds[2]); err != nil {
		t.Fatalf("read the selected raw quote kinds: %v", err)
	}
	if selected != query.Limit || kinds != quoteKinds {
		t.Fatalf("selected %d comments with comment/ask/message quote counts %v, want %d and %v", selected, kinds, query.Limit, quoteKinds)
	}

	var document *model.Artifact
	if owned.ArtifactID != nil {
		artifact, err := loadArtifactRowByID(ctx, database.Pool, *owned.ArtifactID)
		if err != nil {
			t.Fatalf("read the owner's metadata before recording hydration: %v", err)
		}
		document = &artifact
	}
	var raw []byte
	var reads requestReads
	if caller.ID == "" {
		sent := &storetest.SentStatements{}
		pageServer := &server{deps: Deps{Store: storetest.SentStore(t, database, sent)}}
		listed, err := pageServer.commentPageV2(ctx, everyReader, caller, owned, "", query, document)
		if err != nil {
			t.Fatalf("read the cold page as everyReader: %v", err)
		}
		shaped := make([]shapedComment, len(listed.Items))
		for index, comment := range listed.Items {
			shaped[index] = newShapedComment(comment, false)
		}
		raw, err = json.Marshal(newPage(shaped, listed.Total, query))
		if err != nil {
			t.Fatal(err)
		}
		reads = measureRequest(t, database, sent.Statements())
	} else {
		rig := newRecordedRig(t, database, testServerOptions{}, nil)
		response, measured := rig.read(t, target, caller.ID)
		wantStatus(t, "read the cold quoted page", response, http.StatusOK)
		raw, reads = response.Body.Bytes(), measured
	}
	var got page[shapedComment]
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	live, err := served.loadOwnerComments(ctx, database.Pool, everyReader, caller, owned, "")
	if err != nil {
		t.Fatalf("read the independent live comments as %+v: %v", caller, err)
	}
	if got.Total != len(live) || got.Limit != query.Limit || got.Offset != query.Offset || len(got.Items) != selected {
		t.Fatalf("page envelope = (total=%d, limit=%d, offset=%d, items=%d), live total %d, query %+v, selected %d", got.Total, got.Limit, got.Offset, len(got.Items), len(live), query, selected)
	}
	var gotWire struct {
		Items []any `json:"items"`
	}
	if err := json.Unmarshal(raw, &gotWire); err != nil {
		t.Fatal(err)
	}
	want := make([]shapedComment, selected)
	for index, comment := range live[query.Offset : query.Offset+selected] {
		want[index] = newShapedComment(comment, false)
	}
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var wantWire []any
	if err := json.Unmarshal(encoded, &wantWire); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotWire.Items, wantWire) {
		t.Errorf("cold page as %+v differs from the independent live read, including body, quote, scope, marks and ref:\npage: %s\nlive: %s", caller, raw, encoded)
	}
	reads.log(t, target)
	t.Logf("selected quote kinds: comment=%d ask=%d message=%d", kinds[0], kinds[1], kinds[2])
	requireCommentHydrationBudget(t, reads, target, query.Limit, kinds[0]+kinds[1]+kinds[2], kinds[1]+kinds[2], kinds[2], true)
	return got
}

func TestColdCommentPagesKeepDirectAskQuoteScopeAndAdmissionSeparate(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "ASKQUOTE", "A directly quoted ask", "The public fallback.\n")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "ask-notes.md", "The selected notes.\n").Artifact
	ask := createReferenceAPIAsk(t, handler, issue.Key, "Choose alpha now or alpha later?")
	execNamed(t, database.Pool, "anchor the ask as a legacy SQL writer", `update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, ask.ID, notes.ID)
	reply := createThreadComment(t, handler, issue.Key, withQuote(map[string]any{
		"body": "Use the second alpha.", "ask_id": ask.ID,
	}, "reply_to_block", "b1", "alpha", 1), "bob")
	var valid bool
	if err := database.Pool.QueryRow(context.Background(), `
		select c.reply_to is null and c.anchor is null and c.ask_id = k.id
		       and c.replies_to_block = b.node_id and c.replies_to_quote = 'alpha' and c.replies_to_occurrence = 1
		       and b.node_id = 'ask/' || k.id::text || '#b1' and b.block_id = 'b1' and b.position is not null
		       and b.excerpt = k.question and k.anchor->>'artifact_id' = $3
		from comments c join asks k on k.id = $2 join ask_blocks b on b.ask_id = k.id and b.block_id = 'b1'
		where c.id = $1`, reply.ID, ask.ID, notes.ID).Scan(&valid); err != nil || !valid {
		t.Fatalf("served ask quote fixture does not name the stored ask part and selected document: valid=%t err=%v", valid, err)
	}
	target := "/api/v2/issues/" + issue.Key + "/comments?limit=1&offset=0"
	for _, step := range []struct {
		name   string
		change func()
		hidden bool
	}{
		{name: "public selected document"},
		{"caller-specific selected document", func() {
			setScopedDocumentVisibility(t, database, notes.RefKey, graphstore.VisibilityAuthor)
		}, false},
		{"the quoted ask is reserved for alice", func() {
			setScopedNodeVisibility(t, database, "ask", ask.ID, privateNodeAuthor(), graphstore.VisibilityAuthor)
		}, true},
		{"a missing quoted-ask graph node is visible", func() {
			execNamed(t, database.Pool, "leave the ask with legacy projection columns", `update asks set node_kind = null, node_address = null where id = $1`, ask.ID)
			execNamed(t, database.Pool, "remove only the ask's graph visibility row", `delete from graph_nodes where kind = 'ask' and id = $1`, ask.ID)
		}, false},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.change != nil {
				step.change()
			}
			for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
				got := readColdQuotedCommentPage(t, served, database, issueOwner(issue.Key), target, pageQuery{Limit: 1}, caller, [3]int{0, 1, 0}).Items[0]
				wantDocument := notes.ID
				if step.name != "public selected document" && caller.ID != "alice" {
					wantDocument = ""
				}
				if got.ID != reply.ID || !got.QuestionDocument.Named || got.QuestionDocument.Document != wantDocument {
					t.Errorf("caller %+v: body scope %+v for %s, want %s", caller, got.QuestionDocument, got.ID, wantDocument)
				}
				if step.hidden {
					if got.ReplyBlock != nil {
						t.Errorf("caller %+v received an author-only ask through everyReader quote admission: %+v", caller, got.ReplyBlock)
					}
					continue
				}
				block := got.ReplyBlock
				if block == nil || block.Node != "ask/"+ask.ID+"#b1" || block.Ref != "dispatch://"+issue.Key+"/ask/"+ask.ID+"#b-b1" ||
					block.Text != ask.Question || block.Quote == nil || *block.Quote != "alpha" || block.Occurrence == nil || *block.Occurrence != 1 ||
					!block.QuestionDocument.Named || block.QuestionDocument.Document != wantDocument || block.EditedAt != nil || block.DeletedAt != nil || block.DeletedBy != nil {
					t.Errorf("caller %+v: direct ask quote %+v, want the served part, quote, ref, no post marks and scope %s", caller, block, wantDocument)
				}
			}
		})
	}
}

func TestColdCommentPagesPreserveTheLiveAnswerForLegacyMessageBlockPointers(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "MSGQUOTE", "A legacy cross-kind block pointer", "The message scope.\n")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "First alpha and second alpha."}, "alice")
	createIssueMessage(t, handler, issue.Key, withQuote(map[string]any{
		"body": "Index the source through a served message reply.", "in_reply_to": message.ID,
	}, "in_reply_to_block", "b1", "alpha", 1), "bob")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "The legacy comment remains a comment."}, "bob")
	execNamed(t, database.Pool, "write the accepted cross-kind pointer with legacy SQL", `
		update comments set replies_to_block = 'message/' || $2::uuid::text || '#b1',
		       replies_to_quote = 'alpha', replies_to_occurrence = 1 where id = $1`, comment.ID, message.ID)
	var valid bool
	if err := database.Pool.QueryRow(context.Background(), `
		select c.id <> m.id and c.reply_to is null and c.ask_id is null and c.anchor is null
		       and c.replies_to_block = b.node_id and c.replies_to_quote = 'alpha' and c.replies_to_occurrence = 1
		       and b.node_id = 'message/' || m.id::text || '#b1' and b.position is not null and b.excerpt = m.body
		       and not exists (select 1 from messages reply where reply.id = c.id)
		from comments c join messages m on m.id = $2 join message_blocks b on b.message_id = m.id and b.block_id = 'b1'
		where c.id = $1`, comment.ID, message.ID).Scan(&valid); err != nil || !valid {
		t.Fatalf("legacy message pointer must name a real indexed source with no message reply sharing the comment UUID: valid=%t err=%v", valid, err)
	}
	target := "/api/v2/issues/" + issue.Key + "/comments?limit=1&offset=0"
	for _, step := range []struct {
		name   string
		change func()
	}{
		{name: "standing source"},
		{"edited source", func() { editIssueMessage(t, handler, message.ID, "The edited alpha still contains alpha.", "alice") }},
		{"reserved source", func() {
			setScopedNodeVisibility(t, database, "message", message.ID, privateNodeAuthor(), graphstore.VisibilityAuthor)
		}},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.change != nil {
				step.change()
			}
			for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
				live, err := served.loadOwnerComments(context.Background(), database.Pool, everyReader, caller, issueOwner(issue.Key), "")
				if err != nil || len(live) != 1 || live[0].ReplyBlock != nil {
					t.Fatalf("the independent live read of a comment with no matching message reply must have no block: %+v, err=%v", live, err)
				}
				got := readColdQuotedCommentPage(t, served, database, issueOwner(issue.Key), target, pageQuery{Limit: 1}, caller, [3]int{0, 0, 1}).Items[0]
				if got.ID != comment.ID || got.Body != comment.Body || got.ReplyBlock != nil || !got.QuestionDocument.Named || got.QuestionDocument.Document != issue.PrimaryArtifactID {
					t.Errorf("legacy message pointer page changed the live comment: %+v", got)
				}
			}
		})
	}
}

func TestColdCommentPagesOmitAMessageQuoteWhosePointerNamesNoBlock(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "BAREPTR", "A message pointer without a block separator", "The quote's document.\n")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "First alpha and second alpha."}, "alice")
	if _, err := refs.IndexOwedItemBlocks(context.Background(), database.Pool,
		refs.OwedItemBlock{Kind: refs.ItemMessage, ID: message.ID}, testOrigins); err != nil {
		t.Fatalf("index the real source message: %v", err)
	}
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A comment with a legacy message pointer."}, "bob")
	execNamed(t, database.Pool, "insert a separate message reply sharing the comment UUID", `
		insert into messages (id, issue_key, author, body, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence)
		values ($1, $2, '{"kind":"user","id":"bob"}', 'A separate message reply.',
		        $3, 'message/' || $3::uuid::text || '#b1', 'alpha', 1)`, comment.ID, issue.Key, message.ID)
	target := "/api/v2/issues/" + issue.Key + "/comments?limit=1&offset=0"
	for _, step := range []struct {
		name   string
		suffix string
		quoted bool
	}{
		{"a valid message block pointer", "#b1", true},
		{"a message pointer without the block separator", "", false},
		{"a valid message block pointer restored", "#b1", true},
	} {
		t.Run(step.name, func(t *testing.T) {
			pointer := "message/" + message.ID + step.suffix
			execNamed(t, database.Pool, "write the comment's legacy message pointer", `
				update comments set replies_to_block = $2, replies_to_quote = 'alpha',
				       replies_to_occurrence = 1 where id = $1`, comment.ID, pointer)
			var valid bool
			if err := database.Pool.QueryRow(context.Background(), `
				select c.id = r.id and c.id <> m.id and c.reply_to is null and c.ask_id is null
				       and c.replies_to_block = $3 and r.in_reply_to = m.id
				       and r.replies_to_block = b.node_id and b.node_id = 'message/' || m.id::text || '#b1'
				       and b.position is not null and b.excerpt = m.body
				from comments c join messages r on r.id = c.id
				join messages m on m.id = r.in_reply_to
				join message_blocks b on b.message_id = m.id and b.block_id = 'b1'
				where c.id = $1 and m.id = $2`, comment.ID, message.ID, pointer).Scan(&valid); err != nil || !valid {
				t.Fatalf("the legacy pointer must select a comment and a real indexed message reply/source: valid=%t err=%v", valid, err)
			}
			for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
				live, err := served.loadOwnerComments(context.Background(), database.Pool, everyReader, caller, issueOwner(issue.Key), "")
				if err != nil || len(live) != 1 {
					t.Fatalf("read the independent live comment: comments=%+v err=%v", live, err)
				}
				if got := live[0].ReplyBlock != nil; got != step.quoted {
					t.Fatalf("the live reader answers a quote=%t for %q, want %t", got, pointer, step.quoted)
				}
				got := readColdQuotedCommentPage(t, served, database, issueOwner(issue.Key), target,
					pageQuery{Limit: 1}, caller, [3]int{0, 0, 1}).Items[0]
				if got.ID != comment.ID || got.Body != comment.Body || !got.QuestionDocument.Named || got.QuestionDocument.Document != issue.PrimaryArtifactID {
					t.Errorf("the page changed the comment's identity, body or scope: %+v", got)
				}
				if !step.quoted {
					if got.ReplyBlock != nil {
						t.Errorf("pointer %q has no block separator, but the page answers a quote the live reader omits: %+v", pointer, got.ReplyBlock)
					}
					continue
				}
				block := got.ReplyBlock
				if block == nil || block.Node != pointer || block.Text != message.Body ||
					block.Quote == nil || *block.Quote != "alpha" || block.Occurrence == nil || *block.Occurrence != 1 ||
					!block.QuestionDocument.Named || block.QuestionDocument.Document != issue.PrimaryArtifactID {
					t.Errorf("the valid pointer lost its real message quote: %+v", block)
				}
			}
		})
	}
}

func TestColdCommentPagesKeepACommentQuoteWhosePointerNamesNoBlock(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "BARECMT", "A comment pointer without a block separator", "The quote's document.\n")
	quoted := createThreadComment(t, handler, issue.Key, map[string]any{"body": "First alpha and second alpha."}, "alice")
	reply := createThreadComment(t, handler, issue.Key, withQuote(map[string]any{
		"body": "Use the second alpha.", "reply_to": quoted.ID,
	}, "reply_to_block", "b1", "alpha", 1), "bob")
	target := "/api/v2/issues/" + issue.Key + "/comments?limit=1&offset=1"
	for _, step := range []struct{ name, suffix string }{
		{"a valid comment block pointer", "#b1"},
		{"a comment pointer and node without the block separator", ""},
	} {
		t.Run(step.name, func(t *testing.T) {
			pointer := "comment/" + quoted.ID + step.suffix
			execNamed(t, database.Pool, "name the quoted comment's stored block", `
				update comment_blocks set node_id = $2 where comment_id = $1 and block_id = 'b1'`, quoted.ID, pointer)
			execNamed(t, database.Pool, "point the reply at that block", `update comments set replies_to_block = $2 where id = $1`, reply.ID, pointer)
			var valid bool
			if err := database.Pool.QueryRow(context.Background(), `
				select c.replies_to_block = $3 and b.node_id = $3 and b.position is not null and b.excerpt = source.body
				       and c.replies_to_quote = 'alpha' and c.replies_to_occurrence = 1
				from comments c join comments source on source.id = c.reply_to
				join comment_blocks b on b.comment_id = source.id and b.block_id = 'b1'
				where c.id = $1 and source.id = $2`, reply.ID, quoted.ID, pointer).Scan(&valid); err != nil || !valid {
				t.Fatalf("the reply must name its source's stored block as %q: valid=%t err=%v", pointer, valid, err)
			}
			for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
				got := readColdQuotedCommentPage(t, served, database, issueOwner(issue.Key), target,
					pageQuery{Limit: 1, Offset: 1}, caller, [3]int{1, 0, 0}).Items[0]
				if got.ID != reply.ID || got.Body != reply.Body || !got.QuestionDocument.Named || got.QuestionDocument.Document != issue.PrimaryArtifactID {
					t.Errorf("caller %+v: the page changed the reply's identity, body or scope: %+v", caller, got)
				}
				block := got.ReplyBlock
				if block == nil || block.Node != pointer || block.Ref != "dispatch://"+issue.Key+"/comment/"+quoted.ID+"#b-b1" ||
					block.BlockID != "b1" || block.Text != quoted.Body || block.Removed ||
					block.Quote == nil || *block.Quote != "alpha" || block.Occurrence == nil || *block.Occurrence != 1 ||
					!block.QuestionDocument.Named || block.QuestionDocument.Document != issue.PrimaryArtifactID {
					t.Errorf("caller %+v: pointer %q lost the comment quote the live reader answers: %+v", caller, pointer, block)
				}
			}
		})
	}
}

func TestColdDocumentCommentQuotePagesReuseOwnerMetadataAndKeepLivePostMarks(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "DOCQUOTE", "Document-owned comment quotes", "An unrelated issue spec.\n")
	document := createProjectDocument(t, handler, "DOCQUOTE", "quoted-notes.md", "The quoted document.\n")
	const limit = 4
	var sources, replies [limit]model.Comment
	for index := range sources {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
			"body": fmt.Sprintf("Source %d keeps alpha and alpha.", index),
		}, "alice")
		wantStatus(t, "create a document-owned quoted source", response, http.StatusCreated)
		sources[index] = decodeBody[model.Comment](t, response)
	}
	for index := range replies {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", withQuote(map[string]any{
			"body": fmt.Sprintf("Reply %d names the second alpha.", index), "reply_to": sources[index].ID,
		}, "reply_to_block", "b1", "alpha", 1), "bob")
		wantStatus(t, "create a document-owned quoted reply", response, http.StatusCreated)
		replies[index] = decodeBody[model.Comment](t, response)
	}
	var valid int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from (
			select * from comments where artifact_id = $1 order by created_at, id limit $2 offset $2
		) c join comments source on source.id = c.reply_to
		join comment_blocks b on b.node_id = c.replies_to_block
		where c.issue_key is null and c.artifact_id = source.artifact_id and c.anchor is null and c.ask_id is null
		  and b.comment_id = source.id and b.block_id = 'b1' and b.position is not null and b.excerpt = source.body
		  and c.replies_to_quote = 'alpha' and c.replies_to_occurrence = 1
		  and not exists (select 1 from (
		      select id from comments where artifact_id = $1 order by created_at, id limit $2 offset $2
		  ) selected where selected.id = source.id)`, document.ID, limit).Scan(&valid); err != nil || valid != limit {
		t.Fatalf("document page must contain %d served, unanchored replies to distinct off-page indexed sources: count=%d err=%v", limit, valid, err)
	}
	if document.IssueKey != nil || document.Project != "DOCQUOTE" || document.Slug == "" {
		t.Fatalf("the owner must be an addressed project document, not issue %s: %+v", issue.Key, document)
	}
	approval := requestApproval(t, handler, document.ID)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", map[string]any{
		"body": "An approval discussion outside the selected quote page.", "ask_id": approval.ID,
	}, "alice")
	wantStatus(t, "add an off-page reply to the owner's pending approval", response, http.StatusCreated)
	discussion := decodeBody[model.Comment](t, response)
	if discussion.AskID == nil || *discussion.AskID != approval.ID {
		t.Fatalf("the off-page discussion lost its approval request: %+v", discussion)
	}
	editThreadComment(t, handler, sources[0].ID, "Source zero changed alpha and alpha.", "alice")
	deleteThreadComment(t, handler, sources[1].ID, "alice")
	target := fmt.Sprintf("/api/v2/artifacts/%s/comments?limit=%d&offset=%d", document.ID, limit, limit)
	for _, step := range []struct {
		name   string
		change func()
		hidden bool
	}{
		{name: "edited and deleted sources"},
		{"a source is hidden even from the author's quote admission", func() {
			setScopedNodeVisibility(t, database, "comment", sources[2].ID, privateNodeAuthor(), graphstore.VisibilityAuthor)
		}, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.change != nil {
				step.change()
			}
			for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
				got := readColdQuotedCommentPage(t, served, database, documentOwner(document.ID), target, pageQuery{Limit: limit, Offset: limit}, caller, [3]int{limit, 0, 0})
				for index, comment := range got.Items {
					if comment.ID != replies[index].ID || comment.Body != replies[index].Body || !comment.QuestionDocument.Named || comment.QuestionDocument.Document != document.ID {
						t.Errorf("document-owned reply %d changed its identity, body or owner scope: %+v", index, comment)
					}
					block := comment.ReplyBlock
					if step.hidden && index == 2 {
						if block != nil {
							t.Errorf("caller %+v received a hidden source through everyReader quote admission: %+v", caller, block)
						}
						continue
					}
					wantRef := "dispatch://DOCQUOTE/artifact/" + document.Slug + "/comment/" + sources[index].ID + "#b-b1"
					if block == nil || block.Node != "comment/"+sources[index].ID+"#b1" || block.Ref != wantRef || !block.QuestionDocument.Named || block.QuestionDocument.Document != document.ID {
						t.Errorf("document-owned quote %d lost its source, addressed owner or scope: %+v, want ref %s", index, block, wantRef)
						continue
					}
					if index == 1 {
						requireQuotedPostMark(t, step.name, &block.ReplyBlock, true)
						if block.Quote != nil || block.Occurrence != nil {
							t.Errorf("deleted source retains quoted words or occurrence: %+v", block)
						}
						continue
					}
					requireQuotedPostMark(t, step.name, &block.ReplyBlock, false)
					if block.Quote == nil || *block.Quote != "alpha" || block.Occurrence == nil || *block.Occurrence != 1 || block.Text == "" || index == 0 && block.EditedAt == nil {
						t.Errorf("document-owned quote %d lost its excerpt, stored match or edit mark: %+v", index, block)
					}
				}
			}
		})
	}
}

func TestLegacySQLMessageQuoteCollisionsKeepDistinctDisplayScopeAndInvalidationIdentities(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	commentIssue := createInteractionIssue(t, handler, "COLLQC", "The comment's owner", "The comment body document.\n")
	scopeIssue := createInteractionIssue(t, handler, "COLLQA", "The original message scope", "The original scope document.\n")
	displayIssue := createInteractionIssue(t, handler, "COLLQB", "The displayed message post", "The displayed post's document.\n")
	replyIssue := createInteractionIssue(t, handler, "COLLQR", "The coincident reply's owner", "The later scope document.\n")
	scopeSource := createIssueMessage(t, handler, scopeIssue.Key, map[string]any{"body": "Scope alpha and alpha."}, "alice")
	displaySource := createIssueMessage(t, handler, displayIssue.Key, map[string]any{"body": "Displayed beta and beta.\n\nSecond gamma and gamma."}, "alice")
	for _, id := range []string{scopeSource.ID, displaySource.ID} {
		if _, err := refs.IndexOwedItemBlocks(context.Background(), database.Pool, refs.OwedItemBlock{Kind: refs.ItemMessage, ID: id}, testOrigins); err != nil {
			t.Fatalf("index the real served message %s: %v", id, err)
		}
	}
	comment := createThreadComment(t, handler, commentIssue.Key, map[string]any{"body": "The original comment keeps its own words and pointer."}, "bob")
	execNamed(t, database.Pool, "write the original comment's legacy message pointer", `
		update comments set replies_to_block = 'message/' || $2::uuid::text || '#b1',
		       replies_to_quote = 'alpha', replies_to_occurrence = 0 where id = $1`, comment.ID, scopeSource.ID)
	var originalComment []byte
	if err := database.Pool.QueryRow(context.Background(), `select to_jsonb(c) from comments c where c.id = $1`, comment.ID).Scan(&originalComment); err != nil {
		t.Fatal(err)
	}
	var distinct bool
	if err := database.Pool.QueryRow(context.Background(), `
		select $1::uuid <> $2::uuid and $1::uuid <> $3::uuid and $2::uuid <> $3::uuid
		   and (select count(*) = 2 from message_blocks where message_id = $3 and block_id in ('b1', 'b2') and position is not null)
		   and exists (select 1 from message_blocks where message_id = $2 and node_id = 'message/' || $2::uuid::text || '#b1')
		   and not exists (select 1 from messages where id = $1)`, comment.ID, scopeSource.ID, displaySource.ID).Scan(&distinct); err != nil || !distinct {
		t.Fatalf("accepted-SQL fixture needs three distinct message identities A, R=C.id and B, indexed A/B and absent R: valid=%t err=%v", distinct, err)
	}

	present, hiddenDisplay, hiddenScope := false, false, false
	blockID, quote, occurrence := "b1", "beta", 1
	replyOwner, scopeDocument := replyIssue.Key, scopeIssue.PrimaryArtifactID
	var edited, deleted model.Message
	insertReply := func() {
		execNamed(t, database.Pool, "insert the explicit SQL compatibility collision R.id=C.id", `
			insert into messages (id, issue_key, author, body, in_reply_to, replies_to_block, replies_to_quote, replies_to_occurrence)
			values ($1, $2, '{"kind":"user","id":"bob"}', 'The coincident reply is a separate message row.',
			        $3, 'message/' || $3::uuid::text || '#b1', 'beta', 1)`, comment.ID, replyIssue.Key, displaySource.ID)
		present, blockID, quote, occurrence, replyOwner = true, "b1", "beta", 1, replyIssue.Key
	}
	v1 := "/api/v1/issues/" + commentIssue.Key + "/comments"
	v2 := "/api/v2/issues/" + commentIssue.Key + "/comments?limit=1&offset=0"
	checkWire := func(t *testing.T, target string, caller model.Actor, raw []byte) {
		t.Helper()
		live, err := served.loadOwnerComments(context.Background(), database.Pool, everyReader, caller, issueOwner(commentIssue.Key), "")
		if err != nil || len(live) != 1 {
			t.Fatalf("read the unchanged live oracle: comments=%+v err=%v", live, err)
		}
		encoded, err := json.Marshal([]shapedComment{newShapedComment(live[0], false)})
		if err != nil {
			t.Fatal(err)
		}
		var got, want any
		if target == v2 {
			var envelope struct {
				Items json.RawMessage `json:"items"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			raw = envelope.Items
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(encoded, &want); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("warm %s as %s differs from the independent live oracle:\npage: %s\nlive: %s", target, caller.ID, raw, encoded)
		}
	}
	checkCurrent := func(t *testing.T) {
		t.Helper()
		var currentComment []byte
		if err := database.Pool.QueryRow(context.Background(), `select to_jsonb(c) from comments c where c.id = $1`, comment.ID).Scan(&currentComment); err != nil {
			t.Fatal(err)
		}
		if string(currentComment) != string(originalComment) {
			t.Fatalf("a dependency write changed the original comment, including its pointer to A:\nbefore: %s\nafter: %s", originalComment, currentComment)
		}
		wantCollisions := 0
		if present {
			wantCollisions = 1
		}
		var collisionCount int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from messages where id = $1`, comment.ID).Scan(&collisionCount); err != nil || collisionCount != wantCollisions {
			t.Fatalf("coincident message row count=%d, present=%t err=%v", collisionCount, present, err)
		}
		if present {
			var sourceA, displayedB, storedBlock, storedQuote, storedOwner string
			var storedOccurrence int
			if err := database.Pool.QueryRow(context.Background(), `
				select public.comment_quoted_item(c.replies_to_block)::text, b.message_id::text,
				       b.block_id, r.replies_to_quote, r.replies_to_occurrence, r.issue_key
				from comments c join messages r on r.id = c.id
				join message_blocks b on b.node_id = r.replies_to_block
				where c.id = $1`, comment.ID).Scan(&sourceA, &displayedB, &storedBlock, &storedQuote, &storedOccurrence, &storedOwner); err != nil ||
				sourceA != scopeSource.ID || displayedB != displaySource.ID || sourceA == displayedB ||
				storedBlock != blockID || storedQuote != quote || storedOccurrence != occurrence || storedOwner != replyOwner {
				t.Fatalf("SQL compatibility identities/fields changed: A=%s B=%s block=%s quote=%q/%d R.owner=%s err=%v", sourceA, displayedB, storedBlock, storedQuote, storedOccurrence, storedOwner, err)
			}
		}
		for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
			got := readColdQuotedCommentPage(t, served, database, issueOwner(commentIssue.Key), v2, pageQuery{Limit: 1}, caller, [3]int{0, 0, 1}).Items[0]
			if got.ID != comment.ID || got.Body != comment.Body || got.QuestionDocument != (model.TextScope{Named: true, Document: commentIssue.PrimaryArtifactID}) {
				t.Errorf("the original comment's identity/body scope changed: %+v", got)
			}
			block := got.ReplyBlock
			if !present || hiddenDisplay {
				if block != nil {
					t.Errorf("present R=%t, hidden displayed post B=%t: expected no block, got %+v", present, hiddenDisplay, block)
				}
				continue
			}
			var excerpt string
			var removed bool
			if err := database.Pool.QueryRow(context.Background(), `select excerpt, position is null from message_blocks where message_id = $1 and block_id = $2`, displaySource.ID, blockID).Scan(&excerpt, &removed); err != nil {
				t.Fatal(err)
			}
			wantScope := scopeDocument
			if hiddenScope && caller.ID != "alice" {
				wantScope = ""
			}
			wantRef := "dispatch://" + replyOwner + "/message/" + displaySource.ID + "#b-" + blockID
			if block == nil {
				t.Errorf("the explicit SQL collision has no displayed B block")
				continue
			}
			if block.Node != "message/"+displaySource.ID+"#"+blockID || block.Ref != wantRef || block.BlockID != blockID || block.Text != excerpt || block.Removed != removed ||
				block.QuestionDocument != (model.TextScope{Named: true, Document: wantScope}) {
				t.Errorf("display must come from R+B while scope stays from C's pointer to A: block=%+v want ref=%s excerpt=%q removed=%t scope=%s", block, wantRef, excerpt, removed, wantScope)
			}
			if !reflect.DeepEqual(block.EditedAt, edited.EditedAt) || !reflect.DeepEqual(block.DeletedAt, deleted.DeletedAt) || !reflect.DeepEqual(block.DeletedBy, deleted.DeletedBy) {
				t.Errorf("displayed block marks must be B's, not A's or R's: block=%+v edited=%+v deleted=%+v", block, edited, deleted)
			}
			if deleted.DeletedAt != nil {
				if block.Quote != nil || block.Occurrence != nil || !block.Removed || block.Text != "" {
					t.Errorf("deleted B still exposes quote/occurrence/text: %+v", block)
				}
			} else if block.Quote == nil || *block.Quote != quote || block.Occurrence == nil || *block.Occurrence != occurrence {
				t.Errorf("quote and occurrence must come from R, not C's stored alpha/0: block=%+v want %q/%d", block, quote, occurrence)
			}
		}
	}
	t.Run("absent coincident reply", checkCurrent)
	for _, step := range []struct {
		name   string
		change func()
	}{
		{"insert coincident reply by accepted SQL", insertReply},
		{"edit displayed post B", func() {
			edited = editIssueMessage(t, handler, displaySource.ID, "Displayed beta and beta, edited.\n\nSecond gamma and gamma.", "alice")
			if edited.EditedAt == nil {
				t.Fatal("the served edit returned no edit mark")
			}
		}},
		{"change only R quote and occurrence", func() {
			execNamed(t, database.Pool, "change the coincident reply's quote without changing C", `
				update messages set replies_to_quote = 'Displayed', replies_to_occurrence = 0 where id = $1`, comment.ID)
			quote, occurrence = "Displayed", 0
		}},
		{"change only R displayed block pointer", func() {
			execNamed(t, database.Pool, "point the coincident reply at B's second block without changing C", `
				update messages set replies_to_block = 'message/' || $2::uuid::text || '#b2',
				       replies_to_quote = 'gamma', replies_to_occurrence = 1 where id = $1`, comment.ID, displaySource.ID)
			blockID, quote, occurrence = "b2", "gamma", 1
		}},
		{"change only R owner", func() {
			execNamed(t, database.Pool, "move the coincident reply's owner without changing C", `update messages set issue_key = $2 where id = $1`, comment.ID, displayIssue.Key)
			replyOwner = displayIssue.Key
		}},
		{"change original scope source A owner", func() {
			execNamed(t, database.Pool, "move A's scope without changing the displayed B or R", `update messages set issue_key = $2 where id = $1`, scopeSource.ID, replyIssue.Key)
			scopeDocument = replyIssue.PrimaryArtifactID
		}},
		{"hide original scope source A only", func() {
			setScopedNodeVisibility(t, database, "message", scopeSource.ID, privateNodeAuthor(), graphstore.VisibilityAuthor)
			hiddenScope = true
		}},
		{"restore original scope source A", func() {
			setScopedNodeVisibility(t, database, "message", scopeSource.ID, privateNodeAuthor(), graphstore.VisibilityProject)
			hiddenScope = false
		}},
		{"hide displayed post B only", func() {
			setScopedNodeVisibility(t, database, "message", displaySource.ID, privateNodeAuthor(), graphstore.VisibilityAuthor)
			hiddenDisplay = true
		}},
		{"restore displayed post B", func() {
			setScopedNodeVisibility(t, database, "message", displaySource.ID, privateNodeAuthor(), graphstore.VisibilityProject)
			hiddenDisplay = false
		}},
		{"delete displayed post B", func() {
			deleted = deleteIssueMessage(t, handler, displaySource.ID, "alice")
			if deleted.DeletedAt == nil || deleted.DeletedBy == nil {
				t.Fatal("the served delete returned no delete mark")
			}
		}},
		{"delete coincident reply R by accepted SQL", func() {
			execNamed(t, database.Pool, "delete only the coincident reply", `delete from messages where id = $1`, comment.ID)
			present = false
		}},
		{"reinsert coincident reply R by accepted SQL", insertReply},
	} {
		t.Run(step.name, func(t *testing.T) {
			type warmRead struct {
				target string
				caller model.Actor
				tag    string
			}
			var warmed []warmRead
			for _, target := range []string{v1, v2} {
				for _, caller := range []model.Actor{privateNodeAuthor(), privateNodeReader()} {
					response := listRead(t, handler, target, listReadOptions{login: caller.ID})
					warmed = append(warmed, warmRead{target, caller, listETagOf(t, response, "warm "+target)})
				}
			}
			lastSeq := issueLastSeq(t, database, commentIssue.Key)
			watermark, mark := markReading(t, database.Pool, commentIssue.Key, comment.ID)
			step.change()
			if got := issueLastSeq(t, database, commentIssue.Key); got != lastSeq {
				t.Fatalf("dependency-only write moved the comment owner's last_seq from %d to %d, so feed invalidation could hide the missing dependency", lastSeq, got)
			}
			afterWatermark, afterMark := markReading(t, database.Pool, commentIssue.Key, comment.ID)
			if afterWatermark <= watermark || afterMark <= watermark || afterMark <= mark {
				t.Errorf("dependency write did not re-mark C: watermark/mark (%d,%d) -> (%d,%d)", watermark, mark, afterWatermark, afterMark)
			}
			for _, before := range warmed {
				response := listRead(t, handler, before.target, listReadOptions{login: before.caller.ID, etag: before.tag})
				if response.Code != http.StatusOK {
					t.Errorf("dependency mutation returned %d to warm %s as %s (old validator %s), want 200 with the new live answer", response.Code, before.target, before.caller.ID, before.tag)
					continue
				}
				if tag := listETagOf(t, response, "after dependency mutation"); tag == before.tag {
					t.Errorf("dependency mutation kept %s as %s at validator %s", before.target, before.caller.ID, tag)
				}
				checkWire(t, before.target, before.caller, response.Body.Bytes())
			}
			checkCurrent(t)
		})
	}
	t.Run("one UUID reuses all three message roles", func(t *testing.T) {
		execNamed(t, database.Pool, "make R its own displayed and original scope source", `
			update messages set body = 'Reused omega and omega.',
			       replies_to_block = 'message/' || id::text || '#b1',
			       replies_to_quote = 'omega', replies_to_occurrence = 1 where id = $1`, comment.ID)
		if _, err := refs.IndexOwedItemBlocks(context.Background(), database.Pool,
			refs.OwedItemBlock{Kind: refs.ItemMessage, ID: comment.ID}, testOrigins); err != nil {
			t.Fatal(err)
		}
		execNamed(t, database.Pool, "point C at the same message UUID used by R and B", `
			update comments set replies_to_block = 'message/' || id::text || '#b1' where id = $1`, comment.ID)
		rig := newRecordedRig(t, database, testServerOptions{}, nil)
		response, reads := rig.read(t, v2, "bob")
		wantStatus(t, "read all three roles from one message", response, http.StatusOK)
		checkWire(t, v2, privateNodeReader(), response.Body.Bytes())
		got := decodeBody[page[shapedComment]](t, response).Items[0]
		if got.ReplyBlock == nil || got.ReplyBlock.Text != "Reused omega and omega." ||
			got.ReplyBlock.QuestionDocument.Document != replyIssue.PrimaryArtifactID {
			t.Fatalf("coincident roles lost their displayed text or original scope: %+v", got.ReplyBlock)
		}
		requireCommentHydrationBudget(t, reads, v2, 1, 1, 1, 1, true)
		for _, plan := range reads.plans() {
			messages := plan.reads["messages"]
			if messages == nil || messages.heap != 1 || messages.entries != 1 || messages.scans != 1 {
				t.Errorf("equal message roles on %s must share one physical read: %s", plan.name, plan.reads)
			}
		}
	})
}
