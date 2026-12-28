package api

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestADocumentMadeWhereAnOrphanedNodeStandsStatesItGoneThenLive(t *testing.T) {
	t.Parallel()
	for _, orphan := range []struct {
		name, state string
		settling    bool
	}{
		{"a live node", graphstore.StateLive, false},
		{"a node a later release marked", laterNodeState, false},
		{"a live node, removed while a settlement holds the issue and the fence", graphstore.StateLive, true},
	} {
		t.Run(orphan.name, func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			ctx := context.Background()
			issue := createInteractionIssue(t, handler, "ORP", "A document an earlier build removed", "The spec.\n")
			first := emptyDocument(t, handler, issue.Key, "Scratch.md")
			created := artifactEvent(t, database, "artifact.created", first.ID)
			want := []string{graphstore.StateLive}
			if orphan.state != graphstore.StateLive {
				markNodeState(t, database, graphstore.KindArtifact, first.RefKey, orphan.state)
				want = append(want, orphan.state)
			}
			if orphan.settling {
				removeBesideASettlement(t, database, issue.Key, first.ID)
			} else {
				removeAsAnEarlierBuild(t, database, first.ID)
			}

			second := emptyDocument(t, handler, issue.Key, "Scratch.md")
			if second.RefKey != first.RefKey {
				t.Fatalf("the second document took the address %q, want the removed one's %q, so this test proves nothing", second.RefKey, first.RefKey)
			}
			remade := artifactEvent(t, database, "artifact.created", second.ID)
			requireDocumentNode(t, database, second.RefKey, graphstore.StateLive, remade)
			history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, second.RefKey, graphstore.AttributeState)
			if err != nil {
				t.Fatalf("read the state history of %s: %v", second.RefKey, err)
			}
			var stated []string
			for _, tuple := range history {
				stated = append(stated, tuple.ToID)
			}
			if want = append(want, graphstore.StateGone, graphstore.StateLive); !equalStrings(stated, want) {
				t.Fatalf("the node of %s states %v over its life, want %v", second.RefKey, stated, want)
			}
			gone, live := history[len(history)-2], history[len(history)-1]
			if history[0].SourceEvent != created || gone.SourceEvent != remade || live.SourceEvent != remade {
				t.Errorf("the state statements of %s name events %d first and %d, %d last, want %d, then %d twice", second.RefKey,
					history[0].SourceEvent, gone.SourceEvent, live.SourceEvent, created, remade)
			}
			if !live.At.Equal(second.CreatedAt) {
				t.Errorf("the newest state statement of %s is dated %s, want the new row's created_at %s", second.RefKey, live.At, second.CreatedAt)
			}
			requireProjectsComplete(t, database)
		})
	}
}

const laterNodeState = "proposed"

func markNodeState(t *testing.T, database *store.Store, kind, id, state string) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, kind, id)
	if err != nil || !held {
		t.Fatalf("read the node %s %s to mark it %s: held %t, %v", kind, id, state, held, err)
	}
	node.State, node.MadeAt, node.SourceEvent = state, time.Now().UTC(), graphstore.NoEvent
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{node}, nil)
	}); err != nil {
		t.Fatalf("mark the node %s %s %s: %v", kind, id, state, err)
	}
}

func TestADocumentALaterReleaseMarkedWhileItStandsIsComplete(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "MRK", "A document a later release marked", "The spec.\n")
	document := emptyDocument(t, handler, issue.Key, "Scratch.md")
	markNodeState(t, database, graphstore.KindArtifact, document.RefKey, laterNodeState)
	requireProjectsComplete(t, database)

	report, err := graphcensus.Backfill(ctx, database, io.Discard)
	if err != nil {
		t.Fatalf("run the backfill: %v", err)
	}
	for _, kind := range report.Kinds {
		if kind.Kind == graphstore.KindArtifact && kind.Nodes != 0 {
			t.Errorf("the backfill reports %+v for documents, want no node: the marked document's node is its row's own", kind)
		}
	}
	requireProjectsComplete(t, database)
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindArtifact, document.RefKey)
	if err != nil || !held || node.State != laterNodeState {
		t.Errorf("after the backfill the node of %s is %+v (held %t, %v), want it %s", document.RefKey, node, held, err, laterNodeState)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, document.RefKey, graphstore.AttributeState)
	if err != nil {
		t.Fatalf("read the state history of %s: %v", document.RefKey, err)
	}
	var stated []string
	for _, tuple := range history {
		stated = append(stated, tuple.ToID)
	}
	if want := []string{graphstore.StateLive, laterNodeState}; !equalStrings(stated, want) {
		t.Errorf("the node of %s states %v over its life, want %v", document.RefKey, stated, want)
	}
}

func TestACreateThatWaitedOnARemovalDatesItsDocumentAfterIt(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{documentClock: clocktest.New(time.Now())})
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "CLK", "A document made while its namesake is removed", "The spec.\n")
	first := emptyDocument(t, handler, issue.Key, "Scratch.md")

	removal, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	defer removal.Rollback(ctx)
	if err := store.LockOwners(ctx, removal, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock as the removal does: %v", err)
	}
	createHandler, createPID := oneConnectionHandler(t, deps)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, createHandler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]any{"name": "Scratch.md"}, "alice")
	}()
	if response, early := storetest.WaitForQueuedBehind(t, removal, createPID, answered); early {
		t.Fatalf("the create answered %d before it queued behind the removal's owner lock, so this test proves nothing: %s",
			response.Code, response.Body.String())
	}
	goneAt, err := graphstore.StatementTime(ctx, removal, graphstore.KindArtifact, first.RefKey)
	if err != nil {
		t.Fatalf("read the removal's time: %v", err)
	}
	gone := graphstore.ArtifactNode(first.RefKey, "CLK", "", model.Actor{Kind: "user", ID: "alice"}, goneAt)
	gone.State = graphstore.StateGone
	if err := graphstore.Write(ctx, removal, []graphstore.Node{gone}, nil); err != nil {
		t.Fatalf("state the node gone: %v", err)
	}
	clearAndDeleteArtifact(t, ctx, removal, first.ID)
	if err := removal.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}

	response := testwait.Receive(t, "the create to answer after the removal's commit", answered)
	if response.Code != http.StatusCreated {
		t.Fatalf("the create answered %d: %s", response.Code, response.Body.String())
	}
	second := decodeBody[uploadedArtifact](t, response).Artifact
	if second.RefKey != first.RefKey {
		t.Fatalf("the create took the address %q, want the removed one's %q, so this test proves nothing", second.RefKey, first.RefKey)
	}
	if !second.CreatedAt.After(goneAt) {
		t.Errorf("the new document's created_at %s is not after the removal's gone statement %s", second.CreatedAt, goneAt)
	}
	history, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, second.RefKey, graphstore.AttributeState)
	if err != nil || len(history) == 0 {
		t.Fatalf("read the state history of %s: %d tuple(s), %v", second.RefKey, len(history), err)
	}
	if newest := history[len(history)-1]; newest.ToID != graphstore.StateLive || !newest.At.Equal(second.CreatedAt) {
		t.Errorf("the newest state statement of %s, by the order the store appended it in, is %s at %s, want live at the new row's created_at %s",
			second.RefKey, newest.ToID, newest.At, second.CreatedAt)
	}
	var asOfNow string
	if err := database.Pool.QueryRow(ctx, `
		select to_id from graph_tuples
		where from_kind = 'artifact' and from_id = $1 and kind = 'state' and to_kind = 'value' and at <= clock_timestamp()
		order by at desc, seq desc limit 1
	`, second.RefKey).Scan(&asOfNow); err != nil {
		t.Fatalf("read the state of %s as of now: %v", second.RefKey, err)
	}
	if asOfNow != graphstore.StateLive {
		t.Errorf("the state of %s as of now, by the order of its statements' time, is %s, want live", second.RefKey, asOfNow)
	}
	requireProjectsComplete(t, database)
}

func removeAsAnEarlierBuild(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if err := earlierBuildRemoval(context.Background(), database, artifactID); err != nil {
		t.Fatalf("remove document %s as an earlier build does: %v", artifactID, err)
	}
}

func earlierBuildRemoval(ctx context.Context, database *store.Store, artifactID string) error {
	return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		artifact, err := loadArtifactRowByID(ctx, tx, artifactID)
		if err != nil {
			return fmt.Errorf("read document %s: %w", artifactID, err)
		}
		owners := events.OwnerRows{}
		var issue string
		if artifact.IssueKey != nil {
			issue = *artifact.IssueKey
		}
		owners.Add(issue, artifact.ID)
		if err := events.LockOwnerRows(ctx, tx, owners); err != nil {
			return err
		}
		return deleteArtifactRows(ctx, tx, artifact)
	})
}

func removeBesideASettlement(t *testing.T, database *store.Store, issue, artifactID string) {
	t.Helper()
	ctx := context.Background()
	settlement, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the settlement: %v", err)
	}
	defer settlement.Rollback(ctx)
	if err := store.LockOwners(ctx, settlement, store.IssueOwner(issue)); err != nil {
		t.Fatalf("take the issue's owner lock as a settlement does: %v", err)
	}
	if tag, err := settlement.Exec(ctx, `select 1 from document_block_versions where artifact_id = $1::uuid for no key update`, artifactID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take the document's revision fence as a settlement does: %d row(s), %v", tag.RowsAffected(), err)
	}
	remover := storetest.SingleConnection(t, database)
	var pid uint32
	if err := remover.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the removal's backend: %v", err)
	}
	removed := make(chan error, 1)
	go func() { removed <- earlierBuildRemoval(ctx, remover, artifactID) }()
	waitingAt := testwait.Until(t, fmt.Sprintf("the removal's backend %d to wait on a lock behind the settlement's owner lock and fence (the statement it waits at)", pid), func() (string, bool) {
		select {
		case err := <-removed:
			t.Fatalf("the removal finished (error: %v) before it waited on any lock behind the settlement's owner lock and fence, so this row proves nothing", err)
		default:
		}
		var waitingAt string
		if err := database.Pool.QueryRow(ctx, `
			select coalesce((select query from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`), '')
		`, pid).Scan(&waitingAt); err != nil {
			t.Fatalf("read where the removal waits: %v", err)
		}
		return waitingAt, waitingAt != ""
	})
	t.Logf("the removal waits at %q", strings.Join(strings.Fields(waitingAt), " "))
	if _, err := settlement.Exec(ctx, `select 1 from artifacts where id = $1::uuid for key share`, artifactID); err != nil {
		t.Fatalf("take the document's row as a settlement's version insert does, with the removal waiting: %v", err)
	}
	if err := settlement.Commit(ctx); err != nil {
		t.Fatalf("commit the settlement: %v", err)
	}
	if err := testwait.Receive(t, "the removal to finish after the settlement's commit", removed); err != nil {
		t.Fatalf("remove document %s beside the settlement as an earlier build does: %v", artifactID, err)
	}
}

func clearAndDeleteArtifact(t *testing.T, ctx context.Context, tx pgx.Tx, artifactID string) {
	t.Helper()
	artifact, err := loadArtifactRowByID(ctx, tx, artifactID)
	if err != nil {
		t.Fatalf("read document %s: %v", artifactID, err)
	}
	if err := deleteArtifactRows(ctx, tx, artifact); err != nil {
		t.Fatal(err)
	}
}

var earlierBuildRemovalStatements = []string{
	`delete from artifact_versions where artifact_id = $1`,
	`delete from doc_updates where artifact_id = $1`,
	`delete from doc_snapshots where artifact_id = $1`,
	`delete from doc_checkpoints where artifact_id = $1`,
	`delete from document_search where artifact_id = $1`,
	`delete from doc_compaction_owed where artifact_id = $1`,
	`delete from search_term_queue where artifact_id = $1`,
	`delete from user_threads where artifact_id = $1`,
	`delete from refs where from_kind = 'artifact' and from_id = $1::text`,
	`with grammar as (delete from refs_grammar_owed where id = $1::uuid)
	 delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`,
	`delete from reference_excerpt_backoff where artifact_id = $1`,
	`delete from artifacts where id = $1`,
}

func deleteArtifactRows(ctx context.Context, tx pgx.Tx, artifact model.Artifact) error {
	for _, statement := range earlierBuildRemovalStatements {
		if _, err := tx.Exec(ctx, statement, artifact.ID); err != nil {
			return fmt.Errorf("remove document %s as an earlier build does: %s: %w", artifact.ID, statement, err)
		}
	}
	return nil
}

func requireProjectsComplete(t *testing.T, database *store.Store) {
	t.Helper()
	incomplete, err := graphcensus.ProjectComplete(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the incomplete rows: %v", err)
	}
	if len(incomplete) != 0 {
		t.Errorf("the project census names %q, want nothing", incomplete)
	}
}

func waitForLockWait(t *testing.T, database *store.Store, like string, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("a session to wait on a lock at %q (the sessions waiting there)", like), func() (int, bool) {
		select {
		case response := <-answered:
			t.Fatalf("the call answered %d before any session waited on a lock at %q, so this test proves nothing: %s", response.Code, like, response.Body.String())
		default:
		}
		waiting, err := storetest.CountLockWaits(context.Background(), database, like)
		if err != nil {
			t.Fatalf("read the lock waits: %v", err)
		}
		return waiting, waiting > 0
	})
}
