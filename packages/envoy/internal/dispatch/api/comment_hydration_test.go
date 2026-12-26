package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func requirePagedCommentHydrationLive(t *testing.T, served *server, owned owner, what string) {
	t.Helper()
	var document *model.Artifact
	if owned.ArtifactID != nil {
		artifact, err := served.loadArtifact(context.Background(), served.deps.Store.Pool, *owned.ArtifactID)
		if err != nil {
			t.Fatalf("read the page's owner document: %v", err)
		}
		document = &artifact
	}
	for _, who := range []model.Actor{privateNodeAuthor(), privateNodeReader(), everyReader} {
		ctx := context.Background()
		live, err := served.loadOwnerComments(ctx, served.deps.Store.Pool, everyReader, who, owned, "")
		if err != nil {
			t.Fatalf("after %s, read live comments as %s: %v", what, who.ID, err)
		}
		for offset := range live {
			page, err := served.commentPageV2(ctx, everyReader, who, owned, "", pageQuery{Limit: 1, Offset: offset}, document)
			if err != nil {
				t.Fatalf("after %s, read page %d as %s: %v", what, offset, who.ID, err)
			}
			if page.Total != len(live) || len(page.Items) != 1 || !reflect.DeepEqual(page.Items[0], live[offset]) {
				got, _ := json.Marshal(page.Items)
				want, _ := json.Marshal(live[offset])
				t.Fatalf("after %s, page %d as %s differs from the live read (scope included): total %d/%d\npage: %s\nlive: %s\npage scope: %+v\nlive scope: %+v",
					what, offset, who.ID, page.Total, len(live), got, want, page.Items, live[offset])
			}
		}
	}
}

func TestColdCommentPagesKeepTheLiveScopeAndQuoteAfterEveryDependencyWrite(t *testing.T) {
	t.Parallel()
	_, handler, database, served := browserDocumentServer(t)
	issue := createInteractionIssue(t, handler, "HYDRATE", "The source of a cold comment page", "A public spec.\n")
	notes := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "notes.md", "A second scope.\n").Artifact
	root := createThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Alpha.\n\nBeta.", "anchor": map[string]any{"artifact": notes.ID, "quote": "second scope"},
	}, "alice")
	quoted := createThreadComment(t, handler, issue.Key,
		withQuote(map[string]any{"body": "On beta.", "reply_to": root.ID}, "reply_to_block", "b2", "Beta.", 0), "bob")
	middle, leaf, ask, askReply := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, row := range []struct {
		id, parent string
	}{{middle, root.ID}, {leaf, middle}} {
		execNamed(t, database.Pool, "insert a historical nested reply", `insert into comments (id, issue_key, author, body, reply_to)
			values ($1, $2, '{"kind":"user","id":"alice"}', 'A historical reply.', $3)`, row.id, issue.Key, row.parent)
	}
	execNamed(t, database.Pool, "insert an ask as an older SQL writer", `insert into asks (id, issue_key, author, question)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'Which scope?')`, ask, issue.Key)
	execNamed(t, database.Pool, "insert the ask's comment", `insert into comments (id, issue_key, author, body, ask_id)
		values ($1, $2, '{"kind":"user","id":"alice"}', 'On that question.', $3)`, askReply, issue.Key, ask)
	owned := issueOwner(issue.Key)
	check := func(what string) { requirePagedCommentHydrationLive(t, served, owned, what) }
	check("ordinary, quoted, ask and historical nested replies")

	for _, write := range []struct {
		name string
		run  func()
	}{
		{"an older writer changes the ask's anchor", func() {
			execNamed(t, database.Pool, "move the ask's document", `update asks set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, ask, notes.ID)
		}},
		{"an older writer changes ask ownership", func() {
			execNamed(t, database.Pool, "give the ask a document owner", `update asks set issue_key = null, artifact_id = $2, anchor = null where id = $1`, ask, notes.ID)
		}},
		{"the source post is edited", func() {
			wantStatus(t, "edit the quoted source", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+root.ID,
				map[string]any{"body": "Alpha changed.\n\nBeta."}, "alice"), http.StatusOK)
		}},
		{"the quoted block is removed", func() {
			wantStatus(t, "remove the quoted block", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+root.ID,
				map[string]any{"body": "Only alpha remains."}, "alice"), http.StatusOK)
		}},
		{"an older writer re-anchors the root", func() {
			execNamed(t, database.Pool, "move the root's document", `update comments set anchor = jsonb_set(anchor, '{artifact_id}', to_jsonb($2::text)) where id = $1`, root.ID, issue.PrimaryArtifactID)
		}},
		{"a hidden intermediate comment blocks the whole traversed path", func() {
			execNamed(t, database.Pool, "record the intermediate node", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('comment', $1, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0) on conflict do nothing`, middle)
			setScopedNodeVisibility(t, database, "comment", middle, privateNodeAuthor(), graphstore.VisibilityAuthor)
		}},
		{"a restricted node changes its author", func() {
			execNamed(t, database.Pool, "change the intermediate node's author", `update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where kind = 'comment' and id = $1`, middle)
		}},
		{"the hidden intermediate node is deleted", func() {
			execNamed(t, database.Pool, "delete the intermediate graph node", `delete from graph_nodes where kind = 'comment' and id = $1`, middle)
		}},
		{"the root's own hidden document does not fall through", func() {
			setScopedDocumentVisibility(t, database, notes.RefKey, graphstore.VisibilityAuthor)
			execNamed(t, database.Pool, "name a hidden own document", `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, middle, notes.ID)
		}},
		{"the root is left to the issue spec", func() {
			execNamed(t, database.Pool, "clear the root's anchor", `update comments set anchor = null where id = $1`, root.ID)
		}},
		{"the issue spec changes", func() {
			tx := beginRowTx(t, database)
			execNamed(t, tx, "retire the old spec", `update artifacts set is_primary = false where id = $1`, issue.PrimaryArtifactID)
			execNamed(t, tx, "select the new spec", `update artifacts set is_primary = true where id = $1`, notes.ID)
			commitTx(t, tx, "the issue's new spec")
		}},
		{"an anchor change rolls back to its savepoint", func() {
			tx := beginRowTx(t, database)
			execNamed(t, tx, "save the scope", `savepoint scope_write`)
			execNamed(t, tx, "change the scope in the savepoint", `update comments set anchor = jsonb_build_object('artifact_id', $2::text) where id = $1`, leaf, notes.ID)
			execNamed(t, tx, "roll back the scope", `rollback to scope_write`)
			commitTx(t, tx, "the rolled-back scope change")
		}},
		{"a comment's hard deletion and republication", func() {
			execNamed(t, database.Pool, "delete a leaf's row", `delete from comments where id = $1`, leaf)
			execNamed(t, database.Pool, "republish the same leaf UUID", `insert into comments (id, issue_key, author, body, reply_to)
				values ($1, $2, '{"kind":"user","id":"alice"}', 'The republished leaf.', $3)`, leaf, issue.Key, root.ID)
		}},
		{"a deleted quoted post keeps marks and no quoted words", func() {
			deleteThreadComment(t, handler, root.ID, "alice")
		}},
	} {
		write.run()
		check(write.name)
	}
	if quoted.Anchor != nil {
		t.Fatal("the real writer unexpectedly anchored a quoted reply")
	}
	var quotedSource string
	if err := database.Pool.QueryRow(context.Background(), `select replies_to_block from comments where id = $1`, quoted.ID).Scan(&quotedSource); err != nil || quotedSource != fmt.Sprintf("comment/%s#b2", root.ID) {
		t.Fatalf("the fixture's quote names %q (%v), want the off-page source block", quotedSource, err)
	}
}
