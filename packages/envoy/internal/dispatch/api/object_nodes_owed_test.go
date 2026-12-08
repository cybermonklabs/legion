package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Each writer of an issue or a document row this build serves states the row's node before it
// inserts the row, in the same transaction, so the trigger of object_nodes_owed (migration
// 20261208100000) finds the node and queues nothing, and the block-index tick's object pass reads
// none of these rows: createIssueFrom's issue and spec, and docs.QueueNewArtifact through the
// upload, through docs.CreateDocument and as the seed's shared upload steps call it. A trigger the
// test installs on the queue records every key an insert queues or queues again, whatever pass
// deletes it later, so a writer that inserts its row before its node fails here, naming the key;
// and each written row's node stands, not gone, so the row owes the pass nothing.
//
// Its control is createIssueFrom writing the issue's row before the nodes' write: the issue's key
// is then queued at the insert.
func TestObjectPassWritersOfThisBuildQueueNoOwedNode(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{
		"createIssueFrom issue and primary spec",
		"QueueNewArtifact through upload",
		"QueueNewArtifact through docs.CreateDocument",
		"seed shared issue-document steps",
	} {
		t.Run(writer, func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			fixture := createInteractionIssue(t, handler, "OWE", "The queue writers' fixture", "The fixture spec.\n")
			recordObjectQueue(t, database)
			ctx := t.Context()
			var issue, document string
			switch writer {
			case "createIssueFrom issue and primary spec":
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
					"project": "OWE", "title": "Nodes go in before the rows", "spec": "The new spec.\n",
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create the issue: status=%d body=%s", response.Code, response.Body)
				}
				created := decodeBody[model.Issue](t, response)
				issue, document = created.Key, created.PrimaryArtifactID
			case "QueueNewArtifact through upload":
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.Key+"/artifacts", map[string]string{
					"name": "queued.md", "content": "The uploaded document.\n",
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("upload the document: status=%d body=%s", response.Code, response.Body)
				}
				document = decodeBody[artifactUploadResponse](t, response).Artifact.ID
			default:
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if err := store.LockOwners(ctx, tx, store.IssueOwner(fixture.Key)); err != nil {
					t.Fatal(err)
				}
				documentCtx, ledger := deps.Docs.Join(ctx, tx)
				defer ledger.Discard()
				project := "OWE"
				actor := model.Actor{Kind: "user", ID: "alice"}
				row := docs.NewArtifact{ID: uuid.NewString(), IssueKey: &fixture.Key, Project: &project,
					RefPrefix: fixture.Key, Slug: "queued-md", Name: "queued.md", Kind: "doc", CreatedBy: actor}
				var artifact model.Artifact
				var written docs.WrittenText
				if writer == "QueueNewArtifact through docs.CreateDocument" {
					artifact, written, err = docs.CreateDocument(documentCtx, deps.Docs, row, "The created document.\n")
				} else {
					artifact, written.Node, err = docs.QueueNewArtifact(documentCtx, ledger, row)
					if err == nil {
						node := written.Node
						written, err = docs.WriteDocumentText(documentCtx, deps.Docs, artifact.ID, "The seeded document.\n", actor, nil, true, nil)
						written.Node = node
						artifact.Versions = []model.Version{written.Version}
					}
				}
				if err != nil {
					t.Fatalf("queue the document writer: %v", err)
				}
				event := issueOwner(fixture.Key).event("artifact.created", actor, docs.ArtifactCreatedEventPayload(artifact, written.Changes))
				if _, err := QueueArtifactEvent(ledger, deps.Events, &event, "artifact", artifact.ID, written.Blocks, written.Node); err != nil {
					t.Fatal(err)
				}
				if err := ledger.Commit(documentCtx); err != nil {
					t.Fatalf("commit the document writer: %v", err)
				}
				document = artifact.ID
			}
			if queued := recordedObjectQueue(t, database); len(queued) != 0 {
				t.Errorf("the writer queued %q in object_nodes_owed, want nothing: each writer states the row's node before it inserts the row", queued)
			}
			if issue != "" {
				requireStandingObjectNode(t, database, "issues", "key", issue, graphstore.KindIssue, "key")
			}
			requireStandingObjectNode(t, database, "artifacts", "id", document, graphstore.KindArtifact, "ref_key")
		})
	}
	t.Run("re-created document", objectPassWriterRecreatesDocument)
	t.Run("maximum upload address", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "OWL", "An upload past the node address bound", "The spec.\n")
		name := randomBlockID(t, maxNewArtifactKeyBytes-len(issue.Key+"/"))
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
			map[string]string{"name": name, "content": "A document without a graph node.\n"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload a document with a %d-byte incompressible address: status=%d body=%.400s, want 201", maxNewArtifactKeyBytes, response.Code, response.Body.String())
		}
		document := decodeBody[uploadedArtifact](t, response).Artifact
		if len(document.RefKey) != maxNewArtifactKeyBytes {
			t.Fatalf("the upload's address is %d bytes, want %d", len(document.RefKey), maxNewArtifactKeyBytes)
		}
		if _, found, err := graphstore.ReadNode(t.Context(), database.Pool, graphstore.KindArtifact, document.RefKey); err != nil || found {
			t.Errorf("the %d-byte document holds a node: %t (%v), want no node", len(document.RefKey), found, err)
		}
		var queued bool
		if err := database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from object_nodes_owed where kind = 'artifact' and key = $1)`, document.RefKey).Scan(&queued); err != nil || queued {
			t.Errorf("the %d-byte document is queued: %t (%v), want no queue row", len(document.RefKey), queued, err)
		}
	})
}

// The one insert of this build that queues its row is a document docs.QueueNewArtifact makes again
// at an address document_nodes_owed holds: the release before this one removed the document there,
// stating nothing, so its node stands live behind no row, and the trigger on artifacts queues any
// row at an address the orphan queue holds, since the node standing there is then the removed
// row's. The upload states that node gone and then live under its own artifact.created, so the
// object pass, reading the queued key, finds the row's own node standing, owes it nothing, writes
// no statement of it and deletes its queue row.
//
// Its control is the trigger on artifacts without its read of document_nodes_owed: the upload
// then queues nothing, and the row's record is empty.
func objectPassWriterRecreatesDocument(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	issue := createInteractionIssue(t, handler, "OWA", "A document made again", "The spec.\n")
	removed := emptyDocument(t, handler, issue.Key, "Again.md")
	removeAsTheReleaseBefore(t, database, removed)
	if owed := owedOrphanAddresses(t, database); !slices.Contains(owed, removed.RefKey) {
		t.Fatalf("after the release before removed %s, document_nodes_owed holds %q, want its address", removed.RefKey, owed)
	}
	recordObjectQueue(t, database)
	again := emptyDocument(t, handler, issue.Key, "Again.md")
	if again.RefKey != removed.RefKey {
		t.Fatalf("the upload made the document again at %s, want the address %s the removed one held", again.RefKey, removed.RefKey)
	}
	want := []string{graphstore.KindArtifact + " " + again.RefKey}
	if queued := recordedObjectQueue(t, database); !slices.Equal(queued, want) {
		t.Fatalf("the upload at an address document_nodes_owed holds queued %q, want %q", queued, want)
	}
	var left bool
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from object_nodes_owed where kind = $1 and key = $2)`,
		graphstore.KindArtifact, again.RefKey).Scan(&left); err != nil || !left {
		t.Fatalf("before the pass object_nodes_owed holds the re-created document %s: %t (%v), want its key queued", again.RefKey, left, err)
	}
	history := func(when string) int {
		t.Helper()
		stated, err := graphstore.History(ctx, database.Pool, graphstore.KindArtifact, again.RefKey, graphstore.AttributeState)
		if err != nil {
			t.Fatalf("read the state history of %s %s: %v", again.RefKey, when, err)
		}
		return len(stated)
	}
	before := history("before the pass")
	pass, err := graphcensus.WriteOwedObjectNodes(ctx, database, 0)
	if err != nil || pass.Moved != nil || pass.Cleared < 1 {
		t.Fatalf("the object pass answered %+v (%v), want the queue row of %s cleared", pass, err, again.RefKey)
	}
	if err := database.Pool.QueryRow(ctx, `select exists (select 1 from object_nodes_owed where kind = $1 and key = $2)`,
		graphstore.KindArtifact, again.RefKey).Scan(&left); err != nil || left {
		t.Errorf("after the pass object_nodes_owed holds %s: %t (%v), want its queue row deleted", again.RefKey, left, err)
	}
	if after := history("after the pass"); after != before {
		t.Errorf("the pass stated the node of %s again: %d state statements before it, %d after, want the upload's own left as they are", again.RefKey, before, after)
	}
	if node := readDocumentNode(t, database, again.RefKey); node.State != graphstore.StateLive {
		t.Errorf("after the pass the node of %s is %+v, want it live", again.RefKey, node)
	}
}

// recordObjectQueue installs on object_nodes_owed a trigger that records, in
// test_object_queue_record, the kind and key of every row an insert of the queue writes or writes
// again (the triggers' `do update`), so a key queued and deleted since is still read
// (recordedObjectQueue).
func recordObjectQueue(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table test_object_queue_record (kind text not null, key text not null);
		create function test_object_queue_record() returns trigger language plpgsql as $$
		begin
		  insert into test_object_queue_record (kind, key) values (new.kind, new.key);
		  return null;
		end $$;
		create trigger test_object_queue_record after insert or update on object_nodes_owed for each row
		  execute function test_object_queue_record();
	`); err != nil {
		t.Fatalf("install the record of the object queue's writes: %v", err)
	}
}

// recordedObjectQueue is each "kind key" the record of recordObjectQueue holds, in its order.
func recordedObjectQueue(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select kind || ' ' || key from test_object_queue_record order by kind, key`)
	if err != nil {
		t.Fatalf("read the record of the object queue's writes: %v", err)
	}
	queued, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the record of the object queue's writes: %v", err)
	}
	return queued
}

// requireStandingObjectNode fails unless the store holds, not gone, the node of kind at the
// address column of the table row whose key column holds id.
func requireStandingObjectNode(t *testing.T, database *store.Store, table, key, id, kind, address string) {
	t.Helper()
	var ownAddress, state string
	var queued bool
	if err := database.Pool.QueryRow(context.Background(), `
		select o.`+address+`, coalesce(n.state, ''),
		       exists (select 1 from object_nodes_owed q where q.kind = $2 and q.key = o.`+address+`)
		from `+table+` o left join graph_nodes n on n.kind = $2 and n.id = o.`+address+`
		where o.`+key+`::text = $1
	`, id, kind).Scan(&ownAddress, &state, &queued); err != nil {
		t.Fatalf("read the node of %s %s: %v", table, id, err)
	}
	if state == "" || state == graphstore.StateGone || queued {
		t.Errorf("%s %s at %s holds node state %q and is queued %t, want its own node standing and no queue row", table, id, ownAddress, state, queued)
	}
}
