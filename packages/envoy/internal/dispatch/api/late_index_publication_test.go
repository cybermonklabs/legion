package api

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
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
	t.Parallel()
	for _, arm := range []string{"forms-drain", "block-index-drain"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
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
						legionExec(t, database, `delete from events where id = $1`, versionEvent)
						cause = graphstore.NoEvent
					}
					if got := blockIndexVersion(t, database, document.ID); got != nil {
						t.Fatalf("deployed 2,000-block bound indexed version %d", *got)
					}
					var oldSeq *int64
					var oldTupleCount int
					mentionTuples := func() int {
						var total int
						if err := database.Pool.QueryRow(ctx, `select count(*) from graph_tuples where from_id in (select node_address from block_refs where artifact_id = $1) and kind = 'mentions'`, document.ID).Scan(&total); err != nil {
							t.Fatal(err)
						}
						return total
					}
					if kind == "published tuple" || kind == "unpublished tuple" {
						if err := database.Pool.QueryRow(ctx, `select source_seq from block_refs where artifact_id = $1 and to_id = $2`, document.ID, targetKey).Scan(&oldSeq); err != nil {
							t.Fatal(err)
						}
						legionExec(t, database, `update block_refs set source_seq = null where artifact_id = $1`, document.ID)
						if kind == "unpublished tuple" {
							legionExec(t, database, `update refs set source_seq = null where from_kind = 'artifact' and from_id = $1`, document.ID)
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
						oldTupleCount = mentionTuples()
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
					var payload model.ReferencesPublishedEventPayload
					var issue, artifact, project *string
					var notify bool
					var actor model.Actor
					var eventTransaction string
					if want == 0 {
						// The pass leaves no row of the document without a source_seq, so it has no
						// mention to publish and appends no event.
						if published := eventsNamed(t, database, `select id, type from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id`, document.ID); len(published) != 0 {
							t.Fatalf("late pass of the %s case appended %s, want no references.published event: it leaves no row of the document without a source_seq", kind, strings.Join(published, ", "))
						}
					} else {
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
						if kind == "unrecorded version" {
							if payload.VersionEventID != nil {
								t.Fatalf("unrecorded version payload has event %d", *payload.VersionEventID)
							}
						} else if payload.VersionEventID == nil || *payload.VersionEventID != versionEvent {
							t.Fatalf("payload version event = %v, want %d", payload.VersionEventID, versionEvent)
						}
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
						if currentTuples := mentionTuples(); currentTuples != oldTupleCount {
							t.Fatalf("published tuple was reasserted: %d tuples, had %d", currentTuples, oldTupleCount)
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

// A late index that leaves no row of the document without a source_seq has no mention to
// publish. So it appends no references.published event, and the event log's head stays where it
// stood. Two versions show it: one whose every mention an earlier write already published, and
// one that mentions nothing. Each pass still indexes and settles the document: its blocks stand
// indexed at the version, the version owes no index, and every row of its references keeps the
// source_seq it held. So neither case passes on a pass that did not run.
func TestALateIndexThatLeavesNoMentionUnpublishedAppendsNoEvent(t *testing.T) {
	t.Parallel()
	for _, arm := range []string{"forms-drain", "block-index-drain"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held(), documentClock: clocktest.Held()})
			service := deps.Docs.(*docs.Service)
			createReferenceAPIProject(t, handler, "CORE")
			createReferenceAPIProject(t, handler, "OPS")
			holder := createExcerptTargetIssue(t, handler, "OPS", "Quiet late index owner")
			owner := "/api/v1/issues/" + holder.Key
			items := "\n" + strings.Repeat("- x\n", itemsOverTheBlockBound)
			for number, kind := range []string{"every mention published", "no mention"} {
				t.Run(kind, func(t *testing.T) {
					ctx := t.Context()
					name := fmt.Sprintf("quiet-%d.md", number)
					var document string
					version := 1
					if kind == "every mention published" {
						// The first version is indexed by its own write, which publishes its
						// mention at the write's event. The second keeps that mention and is
						// past the block bound, so its blocks are left to the late pass.
						target := createExcerptTargetIssue(t, handler, "CORE", "Target "+kind)
						notes := "# Notes\n\nTrack " + target.Key + " closely.\n"
						document = uploadDocument(t, handler, owner, name, notes).Artifact.ID
						uploadDocument(t, handler, owner, name, notes+items)
						version = 2
					} else {
						document = uploadDocument(t, handler, owner, name, "# Notes\n\nNo target here.\n"+items).Artifact.ID
					}
					if got := blockIndexVersion(t, database, document); got != nil {
						t.Fatalf("the write indexed the %d-item version at %d, want it left to the late pass", itemsOverTheBlockBound, *got)
					}
					before := referencePositions(t, database, document)
					references, blockReferences := 0, 0
					for row, seq := range before {
						if seq == nil {
							t.Fatalf("before the late pass %s holds %s with no source_seq, so this test proves nothing", document, row)
						}
						if strings.HasPrefix(row, "refs ") {
							references++
						} else {
							blockReferences++
						}
					}
					if kind == "every mention published" && (references == 0 || blockReferences == 0) {
						t.Fatalf("before the late pass %s holds %d refs and %d block_refs rows, want its published mention in both", document, references, blockReferences)
					}
					if kind == "no mention" && len(before) != 0 {
						t.Fatalf("before the late pass %s holds the reference rows %v, want none", document, before)
					}
					head := eventHead(t, database)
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
					if appended := eventsNamed(t, database, `select id, type from events where id > $1 order by id`, head); len(appended) != 0 {
						t.Fatalf("the late pass of %s, which leaves none of its reference rows without a source_seq, appended %s, want no event: the event log's head moved past %d",
							document, strings.Join(appended, ", "), head)
					}
					if published := eventsNamed(t, database, `select id, type from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id`, document); len(published) != 0 {
						t.Fatalf("%s holds %s, want no references.published event", document, strings.Join(published, ", "))
					}
					requireIndexedAt(t, database, document, version)
					var owed bool
					if err := database.Pool.QueryRow(ctx, `
						select b.version is null or `+refs.OwedMarkListed("b", "$2::integer")+`
						from document_block_versions b where b.artifact_id = $1
					`, document, refs.BlockIndexMarkingRule).Scan(&owed); err != nil || owed {
						t.Fatalf("after the late pass %s still owes a block index: %t, %v", document, owed, err)
					}
					after := referencePositions(t, database, document)
					for row, seq := range before {
						if held := after[row]; held == nil || *held != *seq {
							t.Errorf("the late pass moved %s of %s from source_seq %d to %v, want it kept", row, document, *seq, positionText(held))
						}
					}
					for row, seq := range after {
						if seq == nil {
							t.Errorf("the late pass left %s of %s with no source_seq, which it would have had to publish", row, document)
						}
					}
				})
			}
		})
	}
}

// A late index states a mention of an agent's session and one of a person out of the block whose
// text names each (refs' blockIdentityMentions). The store held no mention of either out of that
// block, so no read could have listed it, and the pass publishes it at the references.published
// event it appends: the tuple's legacy_source_seq, which graph_edges answers as the edge's
// source_seq, is that event's id, appended in the same transaction, while its cause stays the
// version's event. The documents name no issue, so neither holds a refs or block_refs row for the
// pass's stamp to fill, and the mention alone has the pass append its event. A ?since= read whose
// cursor stands past the version's event, and every fixture event before the pass, lists the
// mention. A read lists an edge only to a node it resolves, and no write of this test reaches the
// session, so the test writes the session's node first, as the write that first reached it would
// have; the person's node is written beside the mention (graphstore.ToPerson).
func TestALateIndexPublishesTheIdentityMentionsItsBlocksNewlyName(t *testing.T) {
	t.Parallel()
	const session = "s-late-identity"
	for _, arm := range []string{"forms-drain", "block-index-drain"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := newTestServer(t, testServerOptions{clock: clocktest.Held(), documentClock: clocktest.Held()})
			service := deps.Docs.(*docs.Service)
			createReferenceAPIProject(t, handler, "OPS")
			holder := createExcerptTargetIssue(t, handler, "OPS", "Late identity owner")
			owner := "/api/v1/issues/" + holder.Key
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatalf("begin the write of session %s's node: %v", session, err)
			}
			defer tx.Rollback(t.Context())
			if err := graphstore.Write(t.Context(), tx, []graphstore.Node{
				graphstore.SessionNode(session, model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC(), graphstore.NoEvent),
			}, nil); err != nil {
				t.Fatalf("write session %s's node: %v", session, err)
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatalf("commit session %s's node: %v", session, err)
			}
			cursor := int64(0)
			for number, identity := range []struct{ kind, id, address string }{
				{graphstore.KindSession, session, "dispatch://agent/" + session},
				{graphstore.KindPerson, mentionedPerson, "dispatch://person/" + mentionedPerson},
			} {
				t.Run(identity.kind, func(t *testing.T) {
					ctx := t.Context()
					named := identity.kind + ":" + identity.id
					markdown := "# Notes\n\nOver to [them](" + identity.address + ") for the copy.\n\n" + strings.Repeat("- x\n", itemsOverTheBlockBound)
					document := uploadDocument(t, handler, owner, fmt.Sprintf("late-identity-%d.md", number), markdown).Artifact
					versionEvent := latestArtifactEventID(t, database, holder.Key, "artifact.created", document.ID, 1)
					if got := blockIndexVersion(t, database, document.ID); got != nil {
						t.Fatalf("the write indexed the %d-item version at %d, want it left to the late pass", itemsOverTheBlockBound, *got)
					}
					if rows := referencePositions(t, database, document.ID); len(rows) != 0 {
						t.Fatalf("before the late pass %s holds the reference rows %v, want none: the mention of %s alone is to make the pass publish", document.ID, rows, named)
					}
					mentionTuples := func() (causes []int64, positions []*int64, transactions []string) {
						rows, err := database.Pool.Query(ctx, `
							select t.source_event, t.legacy_source_seq, t.xmin::text
							from graph_tuples t
							join document_blocks b on b.node_kind = t.from_kind and b.node_address = t.from_id
							where b.artifact_id = $1::uuid and t.kind = 'mentions' and t.to_kind = $2 and t.to_id = $3
							order by t.seq
						`, document.ID, identity.kind, identity.id)
						if err != nil {
							t.Fatalf("read the block mentions of %s in %s: %v", named, document.ID, err)
						}
						defer rows.Close()
						for rows.Next() {
							var cause int64
							var position *int64
							var transaction string
							if err := rows.Scan(&cause, &position, &transaction); err != nil {
								t.Fatalf("scan a block mention of %s in %s: %v", named, document.ID, err)
							}
							causes, positions, transactions = append(causes, cause), append(positions, position), append(transactions, transaction)
						}
						if err := rows.Err(); err != nil {
							t.Fatalf("read the block mentions of %s in %s: %v", named, document.ID, err)
						}
						return causes, positions, transactions
					}
					if causes, _, _ := mentionTuples(); len(causes) != 0 {
						t.Fatalf("before the late pass %s holds %d block mentions of %s, want none", document.ID, len(causes), named)
					}
					// The cursor is an answer's publication position, never max(events.id). This last
					// upload supplies an observable mention above every preceding fixture event.
					marker := uploadDocument(t, handler, owner, fmt.Sprintf("identity-cursor-%d.md", number), "Read "+holder.Key+".\n").Artifact
					read := wholeSinceRead(t, "reader acquires its cursor", handler, func(bounded http.Handler) model.GraphReferences {
						return graphEdges(t, bounded, url.Values{"from": {"dispatch://" + holder.Key + "/artifact/" + marker.Slug}, "kind": {"mentions"}, "since": {strconv.FormatInt(cursor, 10)}})
					}, func(answer model.GraphReferences) bool {
						return len(answer.Edges) == 1 && answer.Edges[0].SourceSeq != nil
					})
					cursor = *read.Edges[0].SourceSeq
					if cursor <= versionEvent {
						t.Fatalf("reader cursor %d is not past version event %d, so a mention dated by the version would be listed", cursor, versionEvent)
					}
					if head := eventHead(t, database); head != cursor {
						t.Fatalf("cursor %d does not cover all preceding fixture events: head %d", cursor, head)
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
					requireIndexedAt(t, database, document.ID, 1)
					if published := eventsNamed(t, database, `select id, type from events where type = 'references.published' and payload->>'artifact_id' = $1 order by id`, document.ID); len(published) != 1 {
						t.Fatalf("the late pass of %s, whose blocks newly name %s and which leaves no reference row to stamp, appended %v, want one references.published event: the mention is published at it",
							document.ID, named, published)
					}
					var publicationID int64
					var payload model.ReferencesPublishedEventPayload
					var eventTransaction string
					if err := database.Pool.QueryRow(ctx, `select id, payload, xmin::text from events where type = 'references.published' and payload->>'artifact_id' = $1`, document.ID).Scan(&publicationID, &payload, &eventTransaction); err != nil {
						t.Fatalf("read the late pass's publication of %s: %v", document.ID, err)
					}
					if publicationID <= cursor || payload.Version != 1 || payload.VersionEventID == nil || *payload.VersionEventID != versionEvent {
						t.Fatalf("publication %d of %s = %+v, want it past cursor %d naming version 1 and its event %d", publicationID, document.ID, payload, cursor, versionEvent)
					}
					causes, positions, transactions := mentionTuples()
					if len(causes) != 1 {
						t.Fatalf("after the late pass %s holds %d block mentions of %s, want the one its block names", document.ID, len(causes), named)
					}
					if causes[0] != versionEvent || positions[0] == nil || *positions[0] != publicationID {
						t.Errorf("the block mention of %s is caused by %d and published at %s, want caused by version event %d and published at %d",
							named, causes[0], positionText(positions[0]), versionEvent, publicationID)
					}
					if transactions[0] != eventTransaction {
						t.Errorf("the block mention of %s was appended in transaction %s, want the publication's %s", named, transactions[0], eventTransaction)
					}
					// A document's outgoing read expands block_refs, which holds no identity mentions.
					// Read the naming block itself; an identity address is not a references-query target.
					documentRef := "dispatch://" + holder.Key + "/artifact/" + document.Slug
					blockID := blockIDsByText(t, handler, document.ID)["Over to [them]("+identity.address+") for the copy."]
					if blockID == "" {
						t.Fatalf("document %s lists no block with text %q", document.ID, "Over to [them]("+identity.address+") for the copy.")
					}
					wholeSinceRead(t, fmt.Sprintf("since=%d read of %s wanting its mention of %s at %d", cursor, document.ID, named, publicationID), handler, func(bounded http.Handler) model.GraphReferences {
						return graphEdges(t, bounded, url.Values{"from": {refs.BlockRef(documentRef, blockID)}, "kind": {"mentions"}, "since": {strconv.FormatInt(cursor, 10)}})
					}, func(answer model.GraphReferences) bool {
						return blockOf(answer.Node, "artifact", document.ID) && answer.Node.BlockID == blockID &&
							slices.ContainsFunc(answer.Edges, func(edge model.GraphEdge) bool {
								return edge.Kind == graphstore.TupleMentions && edge.Direction == "out" &&
									edge.Node.Kind == identity.kind && edge.Node.ID == identity.id &&
									edge.SourceSeq != nil && *edge.SourceSeq == publicationID
							})
					})
					cursor = publicationID
				})
			}
		})
	}
}

// referencePositions is the source_seq of every reference row of the document, its own refs rows
// and its block_refs rows, by a name of each row: "refs <to_kind>:<to_id>", or
// "block_refs <block_id> <kind> <to_kind>:<to_id>". nil is a row with no source_seq.
func referencePositions(t *testing.T, database *store.Store, artifactID string) map[string]*int64 {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'refs ' || to_kind || ':' || to_id, source_seq
		from refs where from_kind = 'artifact' and from_id = $1
		union all
		select 'block_refs ' || block_id || ' ' || kind || ' ' || to_kind || ':' || to_id, source_seq
		from block_refs where artifact_id = $2
	`, artifactID, artifactID)
	if err != nil {
		t.Fatalf("read the reference rows of %s: %v", artifactID, err)
	}
	defer rows.Close()
	positions := map[string]*int64{}
	for rows.Next() {
		var row string
		var seq *int64
		if err := rows.Scan(&row, &seq); err != nil {
			t.Fatalf("scan a reference row of %s: %v", artifactID, err)
		}
		positions[row] = seq
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reference rows of %s: %v", artifactID, err)
	}
	return positions
}

// positionText is a source_seq as a failure message names it: its id, or null.
func positionText(seq *int64) string {
	if seq == nil {
		return "null"
	}
	return strconv.FormatInt(*seq, 10)
}

// eventsNamed is each event query selects as its id and type, oldest first, named as a failure
// message names an event: "event <id> (<type>)".
func eventsNamed(t *testing.T, database *store.Store, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), query, args...)
	if err != nil {
		t.Fatalf("read the events (%s): %v", query, err)
	}
	defer rows.Close()
	var named []string
	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			t.Fatalf("scan an event (%s): %v", query, err)
		}
		named = append(named, fmt.Sprintf("event %d (%s)", id, kind))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the events (%s): %v", query, err)
	}
	return named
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
