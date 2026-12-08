package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Issues name ('issue', key), and documents name ('artifact', ref_key), exactly as their
// writers and the object pass derive their nodes. The AFTER INSERT trigger sees the row after
// ref_key's BEFORE trigger, but before a later UPDATE or a worker could repair its marker.
func TestObjectPassMarkerWritersNameTheirNodesAtInsert(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{
		"createIssueFrom issue and primary spec",
		"QueueNewArtifact through upload",
		"QueueNewArtifact through docs.CreateDocument",
		"seed shared issue-document steps",
	} {
		t.Run(writer, func(t *testing.T) {
			handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{settle: time.Hour})
			fixture := createInteractionIssue(t, handler, "MRK", "The marker writers' fixture", "The fixture spec.\n")
			requireObjectMarkersAtInsert(t, database)
			ctx := t.Context()
			var issue, document string
			switch writer {
			case "createIssueFrom issue and primary spec":
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
					"project": "MRK", "title": "Markers belong to the inserted rows", "spec": "The new spec.\n",
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create issue with node_kind/node_address at INSERT: status=%d body=%s", response.Code, response.Body)
				}
				created := decodeBody[model.Issue](t, response)
				issue, document = created.Key, created.PrimaryArtifactID
			case "QueueNewArtifact through upload":
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.Key+"/artifacts", map[string]string{
					"name": "markers.md", "content": "The uploaded document.\n",
				}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("upload with node_kind/node_address at INSERT: status=%d body=%s", response.Code, response.Body)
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
				project := "MRK"
				actor := model.Actor{Kind: "user", ID: "alice"}
				row := docs.NewArtifact{ID: uuid.NewString(), IssueKey: &fixture.Key, Project: &project,
					RefPrefix: fixture.Key, Slug: "markers-md", Name: "markers.md", Kind: "doc", CreatedBy: actor}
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
					t.Fatalf("queue the real document writer: %v", err)
				}
				event := issueOwner(fixture.Key).event("artifact.created", actor, docs.ArtifactCreatedEventPayload(artifact, written.Changes))
				if _, err := QueueArtifactEvent(ledger, deps.Events, &event, "artifact", artifact.ID, written.Blocks, written.Node); err != nil {
					t.Fatal(err)
				}
				if err := ledger.Commit(documentCtx); err != nil {
					t.Fatalf("commit with node_kind/node_address at INSERT: %v", err)
				}
				document = artifact.ID
			}
			if issue != "" {
				requireCommittedObjectMarker(t, database, "issues", "key", issue, graphstore.KindIssue, "key")
			}
			requireCommittedObjectMarker(t, database, "artifacts", "id", document, graphstore.KindArtifact, "ref_key")
		})
	}
}

func requireObjectMarkersAtInsert(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create function test_object_marker_at_insert() returns trigger language plpgsql as $$
		declare address text := to_jsonb(new)->>tg_argv[1];
		begin
		  if new.node_kind is distinct from tg_argv[0] or new.node_address is distinct from address then
		    raise exception '% INSERT node_kind/node_address=(%, %), expected own identity (%, %)',
		      tg_table_name, new.node_kind, new.node_address, tg_argv[0], address;
		  end if;
		  return new;
		end $$;
		create trigger test_issue_marker_at_insert after insert on issues for each row
		  execute function test_object_marker_at_insert('issue', 'key');
		create trigger test_artifact_marker_at_insert after insert on artifacts for each row
		  execute function test_object_marker_at_insert('artifact', 'ref_key');
	`); err != nil {
		t.Fatalf("install insertion-time node_kind/node_address assertions: %v", err)
	}
}

func requireCommittedObjectMarker(t *testing.T, database *store.Store, table, key, id, kind, address string) {
	t.Helper()
	var ownAddress, nodeKind, nodeAddress, state string
	if err := database.Pool.QueryRow(context.Background(), `
		select o.`+address+`, coalesce(o.node_kind, ''), coalesce(o.node_address, ''), coalesce(n.state, '')
		from `+table+` o left join graph_nodes n on n.kind = o.node_kind and n.id = o.node_address
		where o.`+key+`::text = $1
	`, id).Scan(&ownAddress, &nodeKind, &nodeAddress, &state); err != nil {
		t.Fatalf("read committed marker of %s %s: %v", table, id, err)
	}
	if nodeKind != kind || nodeAddress != ownAddress || state == "" || state == graphstore.StateGone {
		t.Fatalf("%s %s node_kind/node_address=(%q, %q), referenced state=%q; want own identity (%q, %q) and a standing node",
			table, id, nodeKind, nodeAddress, state, kind, ownAddress)
	}
}
