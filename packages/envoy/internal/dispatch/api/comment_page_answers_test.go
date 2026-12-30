package api

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func requireCommentPageLive(t *testing.T, served *server, owned owner, who model.Actor, offset int, what string) displaymodel.ShapedComment {
	t.Helper()
	ctx := context.Background()
	live, err := served.loadOwnerComments(ctx, served.deps.Store.Pool, everyReader, who, owned, "")
	if err != nil {
		t.Fatalf("after %s, read the whole list as %s: %v", what, who.ID, err)
	}
	listed, err := served.commentPageV2(ctx, everyReader, who, owned, "", pageQuery{Limit: 1, Offset: offset})
	if err != nil {
		t.Fatalf("after %s, read page %d as %s: %v", what, offset, who.ID, err)
	}
	if listed.Total != len(live) || len(listed.Items) != 1 || !reflect.DeepEqual(listed.Items[0], live[offset]) {
		got, _ := json.Marshal(listed.Items)
		want, _ := json.Marshal(live[offset])
		t.Fatalf("after %s, page %d as %s differs from the whole list (scope included): total %d/%d\npage: %s\nlist: %s", what, offset, who.ID, listed.Total, len(live), got, want)
	}
	return texttrees.NewShapedComment(listed.Items[0], false)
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
				got := requireCommentPageLive(t, served, issueOwner(issue.Key), caller, 0, step.name)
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
