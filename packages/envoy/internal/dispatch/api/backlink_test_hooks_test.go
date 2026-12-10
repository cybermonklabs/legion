package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each queue is isolated: a text in another queue must not hide a walk that stops at one page.
func TestTheOwedTextHookFindsTextPastNonTextPages(t *testing.T) {
	t.Parallel()
	queues := []refs.OwedQueue{refs.BlockGrammarOwed, refs.RefsGrammarOwed, refs.RefsFormsOwed}
	for _, queue := range []refs.OwedQueue{refs.RefsGrammarOwed, refs.RefsFormsOwed} {
		t.Run(queue.Table(), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			// No document settlement runs while the queue's order is held to the fixture below.
			handler, database, _ := newTestServer(t, testServerOptions{testHooks: true, settle: time.Hour})
			issue := createInteractionIssue(t, handler, "OWED", "The text past the documents", "Before.")
			comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "See dispatch://" + issue.Key + "."}, "alice")
			removed, err := database.Pool.Exec(ctx, `delete from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2`, comment.ID, issue.Key)
			if err != nil || removed.RowsAffected() != 1 {
				t.Fatalf("remove the comment's reference before its re-index: removed %d (%v), want one", removed.RowsAffected(), err)
			}
			for _, other := range queues {
				if _, err := database.Pool.Exec(ctx, `delete from `+other.Table()); err != nil {
					t.Fatalf("empty %s before isolating %s: %v", other.Table(), queue.Table(), err)
				}
			}
			owed := oweBlockGrammar(t, database, "comment", comment.ID)
			if _, err := database.Pool.Exec(ctx, `insert into `+queue.Table()+` (kind, id, enqueued_at) select kind, id, enqueued_at from block_grammar_owed`); err != nil {
				t.Fatalf("owe the comment to %s alone: %v", queue.Table(), err)
			}
			if _, err := database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
				t.Fatalf("leave the earlier queue empty: %v", err)
			}
			const skipped = 2*reindexOwedTextListed + 1
			// All rows tie on time. Artifacts sort before the comment by kind, and each page
			// within the artifacts must also resume past its last UUID, not just its time.
			if _, err := database.Pool.Exec(ctx, `
				insert into `+queue.Table()+` (kind, id, enqueued_at)
				select 'artifact', md5('reindex-owed-' || n::text)::uuid, $1
				from generate_series(1, $2::int) n
			`, owed.EnqueuedAt, skipped); err != nil {
				t.Fatalf("owe more than two pages of earlier documents: %v", err)
			}
			if count, err := queue.Count(ctx, database.Pool); err != nil || count != skipped+1 {
				t.Fatalf("the isolated queue holds %d rows (%v), want %d documents and the comment", count, err, skipped)
			}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/_test/reindex-owed", nil, "alice")
			if response.Code != http.StatusNoContent {
				t.Fatalf("re-index the text past the documents: status=%d body=%s", response.Code, response.Body.String())
			}
			var indexed bool
			if err := database.Pool.QueryRow(ctx, `select exists (select 1 from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2)`, comment.ID, issue.Key).Scan(&indexed); err != nil || !indexed {
				t.Fatalf("the hook restored the comment's reference = %t (%v), want true", indexed, err)
			}
			if count, err := queue.Count(ctx, database.Pool); err != nil || count != skipped {
				t.Fatalf("after the re-index the queue holds %d rows (%v), want the %d documents alone", count, err, skipped)
			}
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/_test/reindex-owed", nil, "alice")
			if response.Code != http.StatusNotFound {
				t.Fatalf("exhaust the queue of documents with no text left: status=%d body=%s", response.Code, response.Body.String())
			}
		})
	}
}

// A writer commits new state and attributes while the visibility hook waits behind its node lock.
// The node is the rig's constraint, a kind the store takes at either visibility (nodeVisibility).
func TestTheNodeVisibilityHookKeepsAConcurrentWritersStateAndAttributes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newStoreWriterRig(t)
	node, held, err := graphstore.ReadNode[graphstore.ConstraintAttributes](ctx, rig.database.Pool, graphstore.KindConstraint, rig.constraint)
	if err != nil || !held {
		t.Fatalf("read the constraint's node before the concurrent write: held %t, %v", held, err)
	}
	run := rig.nodeVisibility().ready(t, ctx)
	visibility := graphstore.VisibilityAuthor
	if node.Visibility == graphstore.VisibilityAuthor {
		visibility = graphstore.VisibilityProject
	}
	const state = "proposed"
	attributes := graphstore.ConstraintAttributes{Standard: "The concurrent writer's standard"}
	if node.State == state || node.Attributes == attributes {
		t.Fatal("the concurrent write must change both the node's state and its attributes")
	}
	node.State, node.Attributes, node.SourceEvent = state, attributes, graphstore.NoEvent
	holder, release := rig.beginHolder(t, ctx)
	if err := graphstore.Write(ctx, holder, []graphstore.Node{node}, nil); err != nil {
		t.Fatalf("write the holder's new state and attributes: %v", err)
	}
	backend := rig.callBackend(t, ctx)
	answered := make(chan error, 1)
	finished := make(chan struct{})
	testcleanup.Add(t, func() {
		release()
		testwait.Receive(t, "the visibility request to finish during cleanup", finished)
	})
	go func() {
		defer close(finished)
		answered <- run.write()
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, backend, answered); early {
		t.Fatalf("the visibility hook answered before waiting for the holder's node: %v", answer)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the holder's state and attributes: %v", err)
	}
	release()
	if err := testwait.Receive(t, "the visibility request to commit after the holder", answered); err != nil {
		t.Fatalf("the visibility hook: %v", err)
	}
	testwait.Receive(t, "the visibility request to finish", finished)
	after, held, err := graphstore.ReadNode[graphstore.ConstraintAttributes](ctx, rig.database.Pool, node.Kind, node.ID)
	if err != nil || !held {
		t.Fatalf("read the node after both writers committed: held %t, %v", held, err)
	}
	if after.State != state || after.Attributes != attributes || after.Visibility != visibility {
		t.Errorf("after both writers the node has state %q, attributes %v and visibility %q; want %q, %v and %q", after.State, after.Attributes, after.Visibility, state, attributes, visibility)
	}
	for _, attribute := range []struct{ kind, want string }{
		{graphstore.AttributeState, state},
		{graphstore.AttributeVisibility, visibility},
	} {
		value, held, err := graphstore.CurrentValue(ctx, rig.database.Pool, node.Kind, node.ID, attribute.kind)
		if err != nil || !held || value != attribute.want {
			t.Errorf("the node's newest %s tuple is %q (held %t, %v), want %q", attribute.kind, value, held, err, attribute.want)
		}
	}
}
