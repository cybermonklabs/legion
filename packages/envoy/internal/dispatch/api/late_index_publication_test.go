package api

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestALateIndexPublishesTheMentionsNoReadCouldHaveListed(t *testing.T) {
	// Serial: the negative control calls a test hook in package docs.
	for _, arm := range []string{"forms-drain", "block-index-drain"} {
		t.Run(arm, func(t *testing.T) {
			handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held(), documentClock: clocktest.Held()})
			service := deps.Docs.(*docs.Service)
			createReferenceAPIProject(t, handler, "CORE")
			createReferenceAPIProject(t, handler, "OPS")
			holder := createExcerptTargetIssue(t, handler, "OPS", "Late publication owner")
			owner := "/api/v1/issues/" + holder.Key
			cursor := int64(0)
			for number, kind := range []string{"new mention", "unrecorded version", "published tuple", "document to blocks", "second block", "unpublished tuple"} {
				t.Run(kind, func(t *testing.T) {
					ctx := t.Context()
					targetKey := fmt.Sprintf("CORE-%d", number+1)
					line := "Track " + targetKey + " closely."
					first := kind == "new mention" || kind == "unrecorded version"
					if !first {
						createExcerptTargetIssue(t, handler, "CORE", "Target "+kind)
					}
					name := fmt.Sprintf("late-%d.md", number)
					markdown := "# Notes\n\n" + line + "\n"
					if kind == "document to blocks" {
						markdown = "# Notes\n\nNo target yet.\n"
					}
					if first {
						markdown += "\n" + strings.Repeat("- x\n", itemsOverTheBlockBound)
					}
					document := uploadDocument(t, handler, owner, name, markdown).Artifact
					version := 1
					if first {
						createExcerptTargetIssue(t, handler, "CORE", "Target "+kind)
					} else {
						markdown = "# Notes\n\n" + line + "\n"
						if kind == "document to blocks" || kind == "second block" {
							markdown += "\nAnother mention of " + targetKey + ".\n"
						}
						markdown += "\n" + strings.Repeat("- x\n", itemsOverTheBlockBound)
						uploadDocument(t, handler, owner, name, markdown)
						version = 2
					}
					versionType := "artifact.version"
					if version == 1 {
						versionType = "artifact.created"
					}
					versionEvent := latestArtifactEventID(t, database, holder.Key, versionType, document.ID, version)
					cause := versionEvent
					if kind == "unrecorded version" {
						publicationExec(t, database, `delete from events where id = $1`, versionEvent)
						cause = graphstore.NoEvent
					}
					if got := blockIndexVersion(t, database, document.ID); got != nil {
						t.Fatalf("deployed 2,000-block bound indexed version %d", *got)
					}
					var oldSeq *int64
					var oldTupleCount int
					if kind == "published tuple" || kind == "unpublished tuple" {
						if err := database.Pool.QueryRow(ctx, `select source_seq from block_refs where artifact_id = $1 and to_id = $2`, document.ID, targetKey).Scan(&oldSeq); err != nil {
							t.Fatal(err)
						}
						publicationExec(t, database, `update block_refs set source_seq = null where artifact_id = $1`, document.ID)
						if kind == "unpublished tuple" {
							publicationExec(t, database, `update refs set source_seq = null where from_kind = 'artifact' and from_id = $1`, document.ID)
							var tuple graphstore.Tuple
							if err := database.Pool.QueryRow(ctx, `select node_kind, node_address, kind, to_kind, to_id, created_at from block_refs where artifact_id = $1 and to_id = $2`, document.ID, targetKey).Scan(&tuple.FromKind, &tuple.FromID, &tuple.Kind, &tuple.ToKind, &tuple.ToID, &tuple.At); err != nil {
								t.Fatal(err)
							}
							tuple.Who, tuple.Asserted = model.Actor{Kind: "system", ID: "block-index"}, true
							tx, err := database.Pool.Begin(ctx)
							if err != nil {
								t.Fatal(err)
							}
							defer tx.Rollback(ctx)
							if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{tuple}); err != nil {
								t.Fatal(err)
							}
							if err := tx.Commit(ctx); err != nil {
								t.Fatal(err)
							}
							cause = graphstore.NoEvent
						}
						if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_id in (select node_address from block_refs where artifact_id = $1) and kind = 'mentions'`, document.ID).Scan(&oldTupleCount); err != nil {
							t.Fatal(err)
						}
					}
					beforeRows := readArtifactRefRows(t, database, document.ID)
					if first {
						if len(beforeRows) != 0 {
							t.Fatalf("a target created after v already has document references: %+v", beforeRows)
						}
						if read := graphEdges(t, handler, url.Values{"to": {"dispatch://" + targetKey}, "kind": {"mentions"}}); len(read.Edges) != 0 {
							t.Fatalf("the mention was listed before the late pass: %+v", read.Edges)
						}
					}
					var beforeCreated *time.Time
					if len(beforeRows) != 0 {
						var at time.Time
						if err := database.Pool.QueryRow(ctx, `select created_at from refs where from_kind = 'artifact' and from_id = $1 and to_id = $2`, document.ID, targetKey).Scan(&at); err != nil {
							t.Fatal(err)
						}
						beforeCreated = &at
					}
					// The cursor is an answer's publication position, never max(events.id). This last
					// upload supplies an observable mention above every preceding fixture event.
					marker := uploadDocument(t, handler, owner, fmt.Sprintf("cursor-%d.md", number), "Read "+holder.Key+".\n").Artifact
					read := wholeSinceRead(t, "reader acquires its cursor", handler, func(bounded http.Handler) model.GraphReferences {
						return graphEdges(t, bounded, url.Values{"from": {"dispatch://" + holder.Key + "/artifact/" + marker.Slug}, "kind": {"mentions"}, "since": {strconv.FormatInt(cursor, 10)}})
					}, func(answer model.GraphReferences) bool {
						return len(answer.Edges) == 1 && answer.Edges[0].SourceSeq != nil
					})
					cursor = *read.Edges[0].SourceSeq
					if cursor < versionEvent {
						t.Fatalf("reader cursor %d is below version event %d", cursor, versionEvent)
					}
					var head int64
					if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&head); err != nil || head != cursor {
						t.Fatalf("cursor %d does not cover all preceding fixture events: head %d, %v", cursor, head, err)
					}
					passCtx := ctx
					if os.Getenv("DISPATCH_TEST_LATE_VERSION_STAMP") == "1" {
						passCtx = docs.StampLateReferencesWithVersionEventForTest(passCtx)
					}
					if arm == "forms-drain" {
						tick, err := service.ReconcileRefsForms(passCtx, refs.RefsFormsOwed, refs.Owed{}, zeroFormsMemo(service.ReconcileRefsForms))
						if err != nil || tick.Documents < 1 {
							t.Fatalf("forms pass = %+v, %v", tick, err)
						}
					} else {
						tick, err := service.ReconcileBlockIndex(passCtx, docs.BlockIndexCursors{}, nil)
						if err != nil || tick.Documents < 1 {
							t.Fatalf("block-index pass = %+v, %v", tick, err)
						}
					}
					want := 1
					if kind == "published tuple" || kind == "document to blocks" {
						want = 0
					}
					after := publicationWholeRead(t, handler, "v1", targetKey, cursor, want)
					publicationWholeRead(t, handler, "v2", targetKey, cursor, want)
					if want == 1 && (after.Edges[0].SourceSeq == nil || *after.Edges[0].SourceSeq <= cursor) {
						t.Fatalf("new mention has no publication above %d: %+v", cursor, after.Edges[0])
					}
					full := graphEdges(t, handler, url.Values{"to": {"dispatch://" + targetKey}, "kind": {"mentions"}})
					if len(full.Edges) < 1 {
						t.Fatal("full read lost the mention")
					}
					var publicationID int64
					var payload struct {
						ArtifactID     string `json:"artifact_id"`
						Version        int    `json:"version"`
						VersionEventID *int64 `json:"version_event_id"`
					}
					var issue, artifact, project *string
					var notify bool
					var actor model.Actor
					var eventTransaction string
					if err := database.Pool.QueryRow(ctx, `select id, payload, issue_key, artifact_id::text, project_key, notify, actor, xmin::text from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id desc limit 1`, document.ID).Scan(&publicationID, &payload, &issue, &artifact, &project, &notify, &actor, &eventTransaction); err != nil {
						t.Fatalf("read late pass publication: %v", err)
					}
					if issue != nil || artifact != nil || project != nil || notify || actor.Kind != "system" || actor.ID != "block-index" || publicationID <= cursor || payload.ArtifactID != document.ID || payload.Version != version {
						t.Fatalf("invalid publication %d: %+v owner %v/%v/%v actor %+v notify %t", publicationID, payload, issue, artifact, project, actor, notify)
					}
					var publications int
					if err := database.Pool.QueryRow(ctx, `select count(*) from events where type = 'references.published' and payload->>'artifact_id' = $1`, document.ID).Scan(&publications); err != nil || publications != 1 {
						t.Fatalf("late pass appended %d publication events for its fresh document, want one: %v", publications, err)
					}
					if cause == 0 && kind == "unrecorded version" {
						if payload.VersionEventID != nil {
							t.Fatalf("unrecorded version payload has event %d", *payload.VersionEventID)
						}
					} else if payload.VersionEventID == nil || *payload.VersionEventID != versionEvent {
						t.Fatalf("payload version event = %v, want %d", payload.VersionEventID, versionEvent)
					}
					row := readArtifactRefRows(t, database, document.ID)[refs.Target{Kind: "issue", ID: targetKey}]
					excerptVersion := version
					if before, exists := beforeRows[refs.Target{Kind: "issue", ID: targetKey}]; exists && before.Version != nil && before.Text != nil && *before.Text == line {
						excerptVersion = *before.Version
					}
					if row.Version == nil || *row.Version != excerptVersion || row.Text == nil || *row.Text != line {
						t.Fatalf("excerpt provenance = %+v, want version %d text %q", row, excerptVersion, line)
					}
					var rowCreated, versionAt time.Time
					var referenceTransaction string
					if err := database.Pool.QueryRow(ctx, `select r.created_at, v.created_at, r.xmin::text from refs r join artifact_versions v on v.artifact_id = $1 and v.number = $3 where r.from_kind = 'artifact' and r.from_id = $1::uuid::text and r.to_id = $2`, document.ID, targetKey, version).Scan(&rowCreated, &versionAt, &referenceTransaction); err != nil {
						t.Fatal(err)
					}
					if beforeCreated != nil {
						if !rowCreated.Equal(*beforeCreated) {
							t.Fatal("late pass changed refs.created_at")
						}
					} else if !rowCreated.Equal(versionAt) {
						t.Fatalf("new reference date %s, want version date %s", rowCreated, versionAt)
					}
					if first || kind == "unpublished tuple" {
						if row.Seq == nil || *row.Seq != publicationID {
							t.Fatalf("document source_seq = %v, want publication %d", row.Seq, publicationID)
						}
						if referenceTransaction != eventTransaction {
							t.Fatalf("reference row transaction %s differs from publication transaction %s", referenceTransaction, eventTransaction)
						}
					}
					rows, err := database.Pool.Query(ctx, `select b.block_id, b.created_version, b.created_at, b.source_seq, newest.source_event, newest.legacy_source_seq, b.xmin::text, newest.tuple_transaction from block_refs b cross join lateral (select source_event, legacy_source_seq, t.xmin::text as tuple_transaction from graph_tuples t where t.from_kind = b.node_kind and t.from_id = b.node_address and t.kind = b.kind and t.to_kind = b.to_kind and t.to_id = b.to_id order by seq desc limit 1) newest where b.artifact_id = $1 and b.to_id = $2`, document.ID, targetKey)
					if err != nil {
						t.Fatal(err)
					}
					count := 0
					for rows.Next() {
						var block string
						var createdVersion int
						var createdAt time.Time
						var seq, legacy *int64
						var source int64
						var rowTransaction, tupleTransaction string
						if err := rows.Scan(&block, &createdVersion, &createdAt, &seq, &source, &legacy, &rowTransaction, &tupleTransaction); err != nil {
							rows.Close()
							t.Fatal(err)
						}
						count++
						if seq == nil || legacy == nil || *seq != *legacy {
							t.Errorf("block %s row/tuple publication differ: %v/%v", block, seq, legacy)
							continue
						}
						if *seq == publicationID && (rowTransaction != eventTransaction || tupleTransaction != eventTransaction) {
							t.Errorf("block %s row/tuple transactions %s/%s differ from publication transaction %s", block, rowTransaction, tupleTransaction, eventTransaction)
						}
						if kind == "published tuple" {
							if oldSeq == nil || *seq != *oldSeq {
								t.Errorf("published tuple moved: %d, want %v", *seq, oldSeq)
							}
						} else if kind == "document to blocks" {
							if row.Seq == nil || *seq != *row.Seq {
								t.Errorf("moved block has publication %d, want document %v", *seq, row.Seq)
							}
						} else if kind != "second block" || *seq == publicationID {
							if *seq != publicationID || source != cause {
								t.Errorf("block %s tuple = cause %d publication %d, want %d/%d", block, source, *seq, cause, publicationID)
							}
						}
						if first && (createdVersion != version || !createdAt.Equal(versionAt)) {
							t.Errorf("new block provenance = %d/%s, want %d/%s", createdVersion, createdAt, version, versionAt)
						}
					}
					if err := rows.Err(); err != nil {
						t.Fatal(err)
					}
					rows.Close()
					if count != len(full.Edges) {
						t.Fatalf("read %d block tuples for %d full-read mentions", count, len(full.Edges))
					}
					if kind == "published tuple" {
						var count int
						if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_id in (select node_address from block_refs where artifact_id = $1) and kind = 'mentions'`, document.ID).Scan(&count); err != nil {
							t.Fatal(err)
						}
						if count != oldTupleCount {
							t.Fatalf("published tuple was reasserted: %d tuples, had %d", count, oldTupleCount)
						}
					}
					if want == 1 {
						cursor = *after.Edges[0].SourceSeq
					}
				})
			}
		})
	}
}

func publicationExec(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatal(err)
	}
}

func publicationWholeRead(t *testing.T, handler http.Handler, version, target string, cursor int64, want int) model.GraphReferences {
	t.Helper()
	return wholeSinceRead(t, fmt.Sprintf("%s reader's next whole since=%d read of %s wants %d mentions", version, cursor, target, want), handler, func(bounded http.Handler) model.GraphReferences {
		query := url.Values{"to": {"dispatch://" + target}, "kind": {"mentions"}}
		if version == "v1" {
			query.Set("since", strconv.FormatInt(cursor, 10))
			return graphEdges(t, bounded, query)
		}
		query.Set("after", strconv.FormatInt(cursor, 10))
		response := dispatchRequest(t, bounded, http.MethodGet, "/api/v2/references?"+query.Encode(), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("v2 references = %d %s", response.Code, response.Body.String())
		}
		answer := decodeBody[struct {
			Items []model.GraphEdge `json:"items"`
			Node  model.GraphNode   `json:"node"`
		}](t, response)
		return model.GraphReferences{Node: answer.Node, Edges: answer.Items}
	}, func(answer model.GraphReferences) bool { return len(answer.Edges) == want })
}
