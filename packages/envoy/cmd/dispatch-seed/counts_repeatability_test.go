package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// leftOutValue is a value the repeat row leaves out of its comparison of two seeds of one counts
// file: a value a writer of the server makes by itself on its write path, with no input from the
// seed, in the column column of table, or the part of it part names. rows, where set, picks
// the rows whose value that writer makes, for a column whose other rows hold a value the seed
// chose; where unset, every row's. keep, where set, is the part of the value the comparison keeps,
// for a composed value; where unset, the whole value is left out.
type leftOutValue struct {
	table, column, part, writer string
	rows                        func(row map[string]any, reading *shapeReading) bool
	keep                        func(value any, row map[string]any) any
}

// shapeReading is what a database's rows say of who wrote them, which leftOut's rows read.
type shapeReading struct {
	// live, liveRefKeys and liveAuthors are the documents the document service wrote (those
	// holding a doc_updates row), by id and by ref_key, and the people who wrote them; blockAsks
	// and blockAskIssues are the block asks its settlement opened and the issues that hold them.
	live, liveRefKeys, liveAuthors, blockAsks, blockAskIssues map[string]bool
	// uploaded is the removable documents (an issue's, not primary, with no role, of kind doc)
	// whose row the upload's shared steps made at the database clock (docs.QueueNewArtifact),
	// by id (uploadedDocument), and uploadedRefKeys the same documents by ref_key: the id of the
	// node that writer states and the from_id of its statements (nodeDatedByTheServer,
	// tupleDatedByTheServer).
	uploaded, uploadedRefKeys map[string]bool
	// serverDated is, by column (updated_at, last_event_at), the issues whose column holds the
	// time of an event the server appended on them (issueDatedByTheServer).
	serverDated map[string]map[string]bool
	// liveSpecIssues is the issues whose spec the document service wrote in their create, and
	// createDated those whose updated_at holds the time of the issue.created that create appended;
	// serverTimed is the events, by id, whose created_at the comparison leaves out.
	liveSpecIssues, createDated, serverTimed map[string]bool
}

// leftOutMark stands in a kept value for the part of it a writer makes.
const leftOutMark = "<left out>"

// leftOut is every value the repeat row leaves out. Every other value of every table that holds a
// row after the seed is compared, an id and a time the seed's own writer supplies included, an
// event's id among them. The ids the document service mints with no input from the seed - a block
// ask's (gen_random_uuid in its settlement), a block's whose markdown names none (pmdoc's
// newBlockID, a random UUID) and a version's it writes (gen_random_uuid) - are compared under
// their natural keys wherever they stand (mintedNames).
var leftOut = []leftOutValue{
	{table: "artifacts", column: "created_at", rows: uploadedDocument,
		writer: "the upload's docs.QueueNewArtifact, which reads graphstore.StatementTime from the database clock under the issue's owner lock; the plan's id, slug, name and author remain compared"},
	{table: "artifact_versions", column: "created_at", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's version write, dated by its ledger at the transaction's now() (docs.Ledger.QueueVersion, Ledger.NextVersion)"},
	{table: "artifact_versions", column: "doc_update_row", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's render stamp, the position of the doc_updates row the version renders, which Postgres numbers (docs.RenderStampColumns)"},
	{table: "ask_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "ask_blocks", column: "made_at", rows: ofBlockAsk("ask_id"),
		writer: "the part index of an ask a settlement opens, at the ask's time, the settlement's now() (refs.AskPartsAt)"},
	{table: "ask_blocks", column: "changed_at", rows: ofBlockAsk("ask_id"),
		writer: "the part index of an ask a settlement opens, at the ask's time, the settlement's now() (refs.AskPartsAt)"},
	{table: "asks", column: "created_at", rows: ofBlockAsk("id"),
		writer: "the settlement that opens a question block's ask, at its transaction's now()"},
	{table: "block_index_event_cursors", column: "event_at", rows: atAServerTimedEvent,
		writer: "the block index tick, which records the created_at of the event at its cursor (docs' startAgainIfTheEventLogWasReset, migration 20261206092814): an event whose created_at the entries below leave out, dated by events.Broker at its transaction's now()"},
	{table: "block_refs", column: "created_at", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's block index, at its statement's now() (docs.Service.IndexDocumentReferences)"},
	{table: "comment_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "doc_ask_block_authors", column: "recorded_at", rows: ofLiveDocument("artifact_id"),
		writer: "the credited decision block's durable author record, whose recorded_at column defaults to now() (docs.askAuthorsStatement, migration 20261101181501); the seed supplies its block id and actor, which remain compared"},
	{table: "doc_updates", column: "update", part: "its client id and clock, but in a grown document's editing-room updates",
		writer: "the document service's ygo update: compared in its decoded content (decoded_content), left out in its client id and clock, which the service's own CRDT documents draw (crdt.New in docs' encodeDocumentTree for SeedText, and in ygo's provider/websocket server.go for the room a settlement writes into; docs.decodeStoredState). An editing-room update of a document grown past the new-document limit is the seed's (growLiveDocument): it is compared struct by struct as well (editing_room_update), its client id and clocks included, but for the client id of the document's creation, which an origin of its first update names"},
	{table: "doc_updates", column: "created_at", writer: "the column's default, now()"},
	{table: "document_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "document_blocks", column: "changed_at", rows: ofLiveDocument("artifact_id"),
		writer: "the document service's block index, at the time of the version it indexes, its ledger's now()"},
	{table: "document_edit_notices", column: "due_at",
		writer: "the settlement's edit notice of a person's version, due a delay after its transaction's now() (docs' settledEditNotice)"},
	{table: "document_search", column: "created_at", rows: ofLiveDocument("artifact_id"),
		writer: "20261101182454's trigger on a version the document service writes, now()"},
	{table: "embedding_window_states", column: "written_at",
		writer: "the window writes' now() (refs.WriteDocumentWindows, refs.WriteItemWindows and its queued form, refs.ItemIndexing.QueueWindows, the block index tick's window arm)"},
	{table: "embeddings", column: "created_at", writer: "the embedding queue's default, now()"},
	{table: "embeddings", column: "next_attempt_at", writer: "the embedding queue's triggers, now()"},
	{table: "embeddings", column: "pending_since", writer: "the embedding queue's triggers, now()"},
	{table: "events", column: "created_at", rows: appendedByTheServer,
		writer: "the server's append of a block ask's ask.opened, a version's artifact.version or the upload's artifact.created, at its transaction's now() (events.Broker, api.QueueArtifactEvent)"},
	{table: "events", column: "published_at", rows: appendedByTheServer,
		writer: "publishShapeEvents, which copies created_at of the server's append (events.Broker, api.QueueArtifactEvent for an upload's artifact.created)"},
	{table: "events", column: "payload", part: "the created_at of a block ask, of the version an artifact.version records, and of the artifact and version its upload creates",
		rows: holdingAServerTime, keep: withoutServerTimes,
		writer: "the settlement that opens a block ask, the document service's version write and the upload's docs.QueueNewArtifact, at the database clock they read"},
	{table: "events", column: "created_at", rows: createdWithItsLiveSpec,
		writer: "events.Broker's append of a live subject issue's issue.created in the transaction that writes the issue's spec through the document service, at that transaction's now(), the time the spec's version 1 holds (createLiveDocument, as api's createIssueFrom appends it)"},
	{table: "events", column: "published_at", rows: createdWithItsLiveSpec,
		writer: "publishShapeEvents, which copies the created_at of that append of a live subject issue's issue.created"},
	{table: "graph_nodes", column: "made_at", rows: nodeDatedByTheServer,
		writer: "the document service's statements of a block, a block ask and a person, and the upload's docs.QueueNewArtifact for a removable document, at the database clock they read"},
	{table: "graph_tuples", column: "at", rows: tupleDatedByTheServer,
		writer: "the block index's statements of a document's blocks (refs.IndexBlocks), the document service's of a block ask and a person, and the upload's new document node (docs.QueueNewArtifact, api.QueueArtifactEvent), at the database clock they read"},
	{table: "graph_tuples", column: "seq",
		writer: "the bigserial's sequence at each append's insert, which numbers the tuples in the order the appends of the issue and document batches, committing on several connections at once, run (inPreparedBatches, shapeBatchWriters)"},
	{table: "issue_resolved_fill", column: "completed_at",
		writer: "the fill's last batch, which records it finished at its transaction's now() (store.Store.FillIssueResolved, store.CursorFill)"},
	{table: "issues", column: "updated_at", rows: issueDatedByTheServer("updated_at"),
		writer: "the trigger that dates an issue's row at now() when the server's append moves its last_seq (events.Broker, api.QueueArtifactEvent for an upload's artifact.created): an issue holding a block ask, or one whose updated_at is the time of such an event"},
	{table: "issues", column: "updated_at", rows: issueDatedByItsLiveCreate,
		writer: "events.Broker's append of a live subject issue's issue.created, which moves the issue's updated_at to the event's time, its transaction's now() (createLiveDocument): an issue whose updated_at is that event's time, no later append having moved it"},
	{table: "issues", column: "last_event_at", rows: issueDatedByTheServer("last_event_at"),
		writer: "the trigger that moves an issue's last_event_at to its newest event, where that event is the server's artifact.version, ask.opened or upload's artifact.created at its transaction's now() (events.Broker, api.QueueArtifactEvent)"},
	{table: "message_blocks", column: "created_at", writer: "the column's default, now()"},
	{table: "priority_members_fields_fill", column: "completed_at",
		writer: "the fill's last batch, which records it finished at its transaction's now() (store.Store.FillPriorityMembersFields, store.CursorFill)"},
	{table: "priority_members_fill", column: "completed_at",
		writer: "the fill's last batch, which records it finished at its transaction's now() (store.Store.FillPriorityMembers, store.CursorFill)"},
	{table: "question_document_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the document's question-map revision (20261203165018_question_map_revisions)"},
	{table: "question_owner_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the owner's question-map revision (20261203165018_question_map_revisions)"},
	{table: "question_project_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the project's question-map revision (20261203165018_question_map_revisions)"},
	{table: "question_version_revisions", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction whose trigger bumped the document version's question-map revision (20261203165018_question_map_revisions)"},
	{table: "refs", column: "created_at", rows: referenceOfALiveDocument,
		writer: "the document service's reference index of a document it writes, at its statement's now() (docs.Service.IndexDocumentReferences)"},
	{table: "refs_forms_owed", column: "enqueued_at", writer: "the forms queue's trigger, now()"},
	{table: "refs_grammar_owed", column: "enqueued_at", writer: "the grammar queue's trigger, now()"},
	{table: "search_coverage_deltas", column: "id",
		writer: "the identity at each insert of search_coverage_count_rows and the coverage triggers, which numbers the deltas in the order the statements of the issue and document batches, committing on several connections at once, run (inPreparedBatches, shapeBatchWriters)"},
	{table: "search_coverage_filled", column: "done_at",
		writer: "the coverage counts fill's record that it ended, at its last transaction's now() (embedqueue.FillCoverage, markFilled)"},
	{table: "search_coverage_issues", column: "waited_since", writer: "the coverage counts' trigger, now()"},
	{table: "search_coverage_issues", column: "inputs", part: "the xmin of the issue's embedding row and of its spec's version",
		keep: withoutCoverageXmins, writer: "search_coverage_issue_inputs (20261124011834), which reads the rows' xmin"},
	{table: "search_items", column: "written_at", rows: itemOfTheDocumentService,
		writer: "the search table's batch over a document the document service writes or a block ask, at the item's time, that service's now() (store.DrainSearchItemsQueue)"},
	{table: "search_term_queue", column: "xid",
		writer: "the column's default, pg_current_xact_id(), the id of the transaction that queued the row (20261101182508_search_term_queue), which a seed's term statistics build consumes and a grow row leaves queued"},
	{table: "search_term_totals", column: "refreshed_at", writer: "the related-terms build's now() (api.RefreshEverySearchTermStats)"},
	{table: "search_term_totals", column: "snapshot_at", writer: "the related-terms build's now() (api.RefreshEverySearchTermStats)"},
	{table: "search_term_totals", column: "snapshot", writer: "the related-terms build, the transaction snapshot (txids) it read"},
	{table: "search_text_versions", column: "started_at", rows: atAServerTimedEvent,
		writer: "the keyword fill, which starts a version at its event's time (textversions.FillToHorizonUnpaced): an event whose created_at the entries above leave out, dated by events.Broker at its transaction's now(), including api.QueueArtifactEvent's artifact.created"},
	{table: "search_text_versions_fill", column: "reach",
		writer: "the keyword fill's reach, the moment through which it has read the event log whole, which each batch takes from the database's clock (textversions.FillToHorizonUnpaced, advanceCursorQuery)"},
	{table: "search_text_versions_fill", column: "token",
		writer: "the column's default, gen_random_uuid(), which the keyword fill's cursor row takes as the fill creates it (textversions' createCursorQuery, migration 20261202072449)"},
	{table: "search_text_versions_fill", column: "updated_at",
		writer: "the keyword fill's batch, which writes the cursor row at its transaction's now() (textversions.FillToHorizonUnpaced, advanceCursorQuery)"},
	{table: "text_trees", column: "created_at", writer: "the column's default, now()"},
	{table: "user_threads", column: "read_through", rows: ofBlockAsk("thread_id"),
		writer: "the Replies trigger on a block ask the settlement opens, at its transaction's now()"},
}

// ofLiveDocument picks the rows whose column names a document the document service wrote.
func ofLiveDocument(column string) func(map[string]any, *shapeReading) bool {
	return func(row map[string]any, reading *shapeReading) bool { return reading.live[fmt.Sprint(row[column])] }
}

// uploadedDocument picks the artifacts whose row docs.QueueNewArtifact queued
// (shapeReading.uploaded), not a spec or a role document, whose created_at the seed supplies.
func uploadedDocument(row map[string]any, reading *shapeReading) bool {
	return reading.uploaded[fmt.Sprint(row["id"])]
}

// ofBlockAsk picks the rows whose column names a block ask a settlement opened.
func ofBlockAsk(column string) func(map[string]any, *shapeReading) bool {
	return func(row map[string]any, reading *shapeReading) bool {
		return reading.blockAsks[fmt.Sprint(row[column])]
	}
}

// appendedByTheServer picks the events the server's writers append at their transaction's now().
// The document service appends a block ask's ask.opened and a version's artifact.version.
// api.QueueArtifactEvent queues the upload's artifact.created. The seed writes none of its own.
func appendedByTheServer(row map[string]any, _ *shapeReading) bool {
	payload, _ := row["payload"].(map[string]any)
	return row["type"] == "artifact.created" || row["type"] == "artifact.version" || (row["type"] == "ask.opened" && payload["block_id"] != nil)
}

// createdWithItsLiveSpec picks the issue.created of an issue whose spec the document service wrote:
// the event that spec's create appends through events.Broker, at its transaction's now()
// (createLiveDocument). The seed writes every other issue.created of its own, dated at its issue
// (writeShapeIssueEvents).
func createdWithItsLiveSpec(row map[string]any, reading *shapeReading) bool {
	return row["type"] == "issue.created" && reading.liveSpecIssues[fmt.Sprint(row["issue_key"])]
}

// holdingAServerTime picks the events whose payload holds a time a server's writer chose.
// A block ask's event carries the ask whole, and an artifact.version carries its version.
// The upload's artifact.created carries the artifact and version from docs.QueueNewArtifact
// and docs.WriteDocumentText, whose created_at values use the database clock.
func holdingAServerTime(row map[string]any, _ *shapeReading) bool {
	payload, _ := row["payload"].(map[string]any)
	return row["type"] == "artifact.created" || row["type"] == "artifact.version" || (strings.HasPrefix(fmt.Sprint(row["type"]), "ask.") && payload["block_id"] != nil)
}

// atAServerTimedEvent picks the rows that name, by event_id, an event whose created_at the
// comparison leaves out (shapeReading.serverTimed): the keyword fill's versions that start at it,
// and the block index's cursor that stands at it.
func atAServerTimedEvent(row map[string]any, reading *shapeReading) bool {
	return reading.serverTimed[fmt.Sprint(row["event_id"])]
}

// withoutServerTimes is an event's payload with the times a server's writer chose taken out
// (holdingAServerTime): a version's, an artifact's and each of its versions', and a block ask's.
func withoutServerTimes(value any, _ map[string]any) any {
	payload, _ := value.(map[string]any)
	if version, ok := payload["version"].(map[string]any); ok {
		version["created_at"] = leftOutMark
	}
	if artifact, ok := payload["artifact"].(map[string]any); ok {
		artifact["created_at"] = leftOutMark
		versions, _ := artifact["versions"].([]any)
		for _, entry := range versions {
			if version, ok := entry.(map[string]any); ok {
				version["created_at"] = leftOutMark
			}
		}
	}
	if payload["block_id"] != nil {
		payload["created_at"] = leftOutMark
	}
	return value
}

// nodeDatedByTheServer picks the nodes whose times a server's writer chose.
// docs.QueueNewArtifact queues a removable document's node. The document service dates each block
// of a document it wrote, each block ask and the person who first writes through that service.
func nodeDatedByTheServer(row map[string]any, reading *shapeReading) bool {
	id := fmt.Sprint(row["id"])
	switch row["kind"] {
	case "artifact":
		return reading.uploadedRefKeys[id]
	case "block":
		document, _, _ := strings.Cut(id, "#")
		return reading.liveRefKeys[document]
	case "ask":
		return reading.blockAsks[id]
	case "person":
		return reading.liveAuthors[id]
	}
	return false
}

// tupleDatedByTheServer picks the tuples whose times a server's writer chose.
// The block index dates every document's block statements. docs.QueueNewArtifact dates a
// removable document's node statements, which api.QueueArtifactEvent queues under artifact.created.
// The document service dates statements of a block ask and the person who first writes through it.
func tupleDatedByTheServer(row map[string]any, reading *shapeReading) bool {
	from := fmt.Sprint(row["from_id"])
	switch row["from_kind"] {
	case "artifact":
		return reading.uploadedRefKeys[from]
	case "block":
		return true
	case "ask":
		return reading.blockAsks[from]
	case "person":
		return reading.liveAuthors[from]
	}
	return false
}

// issueDatedByTheServer picks the issues whose column holds a time a server's append dated it at:
// an issue holding a block ask, on which the document service appends, where the column is
// updated_at, and any issue whose column holds the time of an event a server's writer appended on
// it (shapeReading.serverDated).
func issueDatedByTheServer(column string) func(map[string]any, *shapeReading) bool {
	return func(row map[string]any, reading *shapeReading) bool {
		key := fmt.Sprint(row["key"])
		return (column == "updated_at" && reading.blockAskIssues[key]) || reading.serverDated[column][key]
	}
}

// issueDatedByItsLiveCreate picks the issues whose updated_at holds the time of the issue.created
// that their spec's create appended (createdWithItsLiveSpec): the broker's append dates updated_at
// at its event where that time is later, and no later append moved it on.
func issueDatedByItsLiveCreate(row map[string]any, reading *shapeReading) bool {
	return reading.createDated[fmt.Sprint(row["key"])]
}

// referenceOfALiveDocument picks the references a document the document service wrote holds.
func referenceOfALiveDocument(row map[string]any, reading *shapeReading) bool {
	return row["from_kind"] == "artifact" && reading.live[fmt.Sprint(row["from_id"])]
}

// itemOfTheDocumentService picks the search table's rows of a document the document service wrote
// and of a block ask.
func itemOfTheDocumentService(row map[string]any, reading *shapeReading) bool {
	id := fmt.Sprint(row["id"])
	return (row["kind"] == "document" && reading.live[id]) || (row["kind"] == "ask" && reading.blockAsks[id])
}

// withoutCoverageXmins is search_coverage_issue_inputs's text with the two xmins it holds taken
// out: `<created_at epoch>:<embedding id>:<embedding xmin>:<spec version id>:<spec version
// xmin>:<content hash>:<title>`.
func withoutCoverageXmins(value any, _ map[string]any) any {
	fields := strings.SplitN(fmt.Sprint(value), ":", 7)
	if len(fields) == 7 {
		fields[2], fields[4] = leftOutMark, leftOutMark
	}
	return strings.Join(fields, ":")
}

// readShape is what database's rows say of who wrote them (shapeReading).
func readShape(t *testing.T, database *store.Store) *shapeReading {
	t.Helper()
	reading := &shapeReading{live: map[string]bool{}, liveRefKeys: map[string]bool{}, liveAuthors: map[string]bool{},
		blockAsks: map[string]bool{}, blockAskIssues: map[string]bool{},
		uploaded: map[string]bool{}, uploadedRefKeys: map[string]bool{},
		serverDated:    map[string]map[string]bool{"updated_at": {}, "last_event_at": {}},
		liveSpecIssues: map[string]bool{}, createDated: map[string]bool{}, serverTimed: map[string]bool{}}
	rows, err := database.Pool.Query(context.Background(), `
		select 'live', a.id::text, a.ref_key, a.created_by->>'id' from artifacts a
		where exists (select 1 from doc_updates u where u.artifact_id = a.id)
		union all
		select 'uploaded', a.id::text, a.ref_key, '' from artifacts a
		where a.issue_key is not null and not a.is_primary and a.role is null and a.kind = 'doc'
		union all
		select 'ask', id::text, coalesce(issue_key, ''), '' from asks where block_id is not null
	`)
	if err != nil {
		t.Fatalf("read who wrote the documents and the block asks: %v", err)
	}
	var kind, id, key, author string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &id, &key, &author}, func() error {
		switch kind {
		case "live":
			reading.live[id], reading.liveRefKeys[key], reading.liveAuthors[author] = true, true, true
		case "uploaded":
			reading.uploaded[id], reading.uploadedRefKeys[key] = true, true
		default:
			reading.blockAsks[id], reading.blockAskIssues[key] = true, true
		}
		return nil
	}); err != nil {
		t.Fatalf("read who wrote the documents and the block asks: %v", err)
	}
	// The events a server's writer dates: a version's, a block ask's and the upload's create.
	dated, err := database.Pool.Query(context.Background(), `
		select i.key, bool_or(e.created_at = i.updated_at), bool_or(e.created_at = i.last_event_at)
		from issues i join events e on e.issue_key = i.key
		where e.type in ('artifact.created', 'artifact.version') or (e.type = 'ask.opened' and e.payload->>'block_id' is not null)
		group by i.key
	`)
	if err != nil {
		t.Fatalf("read the issue times the server's events dated: %v", err)
	}
	var updated, lastEvent bool
	if _, err := pgx.ForEachRow(dated, []any{&key, &updated, &lastEvent}, func() error {
		reading.serverDated["updated_at"][key], reading.serverDated["last_event_at"][key] = updated, lastEvent
		return nil
	}); err != nil {
		t.Fatalf("read the issue times the server's events dated: %v", err)
	}
	// The issues whose spec the document service wrote, whose create appended their issue.created
	// in that spec's transaction (createdWithItsLiveSpec), and whether each one's updated_at is
	// still that event's time.
	created, err := database.Pool.Query(context.Background(), `
		select i.key, bool_or(e.created_at = i.updated_at)
		from issues i
		join artifacts a on a.issue_key = i.key and a.is_primary
		join events e on e.issue_key = i.key and e.type = 'issue.created'
		where exists (select 1 from doc_updates u where u.artifact_id = a.id)
		group by i.key
	`)
	if err != nil {
		t.Fatalf("read the issues whose spec the document service wrote in their create: %v", err)
	}
	if _, err := pgx.ForEachRow(created, []any{&key, &updated}, func() error {
		reading.liveSpecIssues[key], reading.createDated[key] = true, updated
		return nil
	}); err != nil {
		t.Fatalf("read the issues whose spec the document service wrote in their create: %v", err)
	}
	// The events whose created_at the comparison leaves out, picked by the same rules as those
	// rows of events (appendedByTheServer, createdWithItsLiveSpec), read whole.
	timed, err := database.Pool.Query(context.Background(), `
		select row_to_json(e)::text from events e where e.type in ('artifact.created', 'artifact.version', 'ask.opened', 'issue.created')
	`)
	if err != nil {
		t.Fatalf("read the events the server dated: %v", err)
	}
	var text string
	if _, err := pgx.ForEachRow(timed, []any{&text}, func() error {
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.UseNumber()
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			return err
		}
		if appendedByTheServer(row, reading) || createdWithItsLiveSpec(row, reading) {
			reading.serverTimed[fmt.Sprint(row["id"])] = true
		}
		return nil
	}); err != nil {
		t.Fatalf("read the events the server dated: %v", err)
	}
	return reading
}

// mintedNames is the natural key of each id the document service minted in database with no
// input from the seed, by the id: a block ask by its document and block id, a block whose
// markdown names no id by its document, its type and the digest of its text (blocks alike in all
// three are interchangeable in a comparison of rows as a multiset), and a version of a document
// it wrote by its number and document.
func mintedNames(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select id::text, 'block ask of ' || block_artifact_id::text || '#' || block_id from asks where block_id is not null
		union all
		select block_id, 'block of ' || artifact_id::text || ' ' || type || ' ' || text_sha256 from document_blocks
		where block_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
		union all
		select id::text, 'version ' || number || ' of ' || artifact_id::text from artifact_versions
		where artifact_id in (select artifact_id from doc_updates)
	`)
	if err != nil {
		t.Fatalf("read the ids the document service minted: %v", err)
	}
	names := map[string]string{}
	var id, name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error {
		names[id] = "<" + name + ">"
		return nil
	}); err != nil {
		t.Fatalf("read the ids the document service minted: %v", err)
	}
	return names
}

// uuidText is a UUID inside a text, which mintedNames may name.
var uuidText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// shapeTable is the rows of one table of a seeded database as the repeat row compares them, each
// row its values by column, read whole (row_to_json) and canonical: the values leftOut names
// taken out or cut to the part kept, and each minted id named by its natural key.
type shapeTable struct {
	columns []string
	types   map[string]string
	rows    []map[string]any
}

// shapeRows reads every table of database's schema that holds a row, by name, and answers the
// tables pg_class lists with a row, which the comparison must read: a table the catalogue's
// columns name no column of, or whose every column leftOut takes out, is one it does not read.
// grown is the documents database's seed grew past the new-document limit, by artifact id, with
// the versions their editing-room updates were stored at (their shape-seed-document lines): each
// of those rows of doc_updates is compared struct by struct too (editing_room_update).
func shapeRows(t *testing.T, database *store.Store, grown map[string]editingRoomSpan) (map[string]*shapeTable, []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = current_schema() and c.relkind in ('r', 'p') order by c.relname
	`)
	if err != nil {
		t.Fatalf("list the tables from pg_class: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables from pg_class: %v", err)
	}
	var held []string
	for _, table := range tables {
		var any bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from `+pgx.Identifier{table}.Sanitize()+`)`).Scan(&any); err != nil {
			t.Fatalf("read whether %s holds a row: %v", table, err)
		}
		if any {
			held = append(held, table)
		}
	}
	columnRows, err := database.Pool.Query(ctx, `
		select table_name, column_name, data_type from information_schema.columns
		where table_schema = current_schema() order by table_name, ordinal_position
	`)
	if err != nil {
		t.Fatalf("list the columns: %v", err)
	}
	read := map[string]*shapeTable{}
	var table, column, dataType string
	if _, err := pgx.ForEachRow(columnRows, []any{&table, &column, &dataType}, func() error {
		if read[table] == nil {
			read[table] = &shapeTable{types: map[string]string{}}
		}
		read[table].columns = append(read[table].columns, column)
		read[table].types[column] = dataType
		return nil
	}); err != nil {
		t.Fatalf("list the columns: %v", err)
	}
	names := mintedNames(t, database)
	reading := readShape(t, database)
	compared := map[string]*shapeTable{}
	for _, name := range held {
		each := read[name]
		if each == nil {
			continue
		}
		query := `select row_to_json(t)::text from ` + pgx.Identifier{name}.Sanitize() + ` t`
		if name == "doc_updates" {
			// Replay each document's updates in the order docs.eachUpdateThrough reads them.
			query += ` order by artifact_id, version`
			each.columns = append(each.columns, "decoded_content", "editing_room_update")
		}
		rows, err := database.Pool.Query(ctx, query)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var artifact string
		var document *crdt.Doc
		// creation is the clients of the update the document was made with, its first, which the
		// document service encoded in a CRDT document of its own (docs' encodeDocumentTree).
		var creation map[uint64]bool
		for _, text := range texts {
			decoder := json.NewDecoder(strings.NewReader(text))
			decoder.UseNumber()
			var row map[string]any
			if err := decoder.Decode(&row); err != nil {
				t.Fatalf("decode a row of %s: %v", name, err)
			}
			if name == "doc_updates" {
				if id := fmt.Sprint(row["artifact_id"]); document == nil || artifact != id {
					artifact = id
					// As docs.newDocumentCopy does, replay without adding format-cleanup writes.
					document = crdt.New(crdt.WithFormatCleanup(false))
					creation = nil
				}
				row["decoded_content"] = decodedShapeUpdate(t, document, row)
				version, err := strconv.ParseInt(fmt.Sprint(row["version"]), 10, 64)
				if err != nil {
					t.Fatalf("read the version of a doc_updates row of %s: %v", artifact, err)
				}
				if span, ok := grown[artifact]; ok {
					if version == 1 {
						creation = updateClients(t, rowUpdate(t, row))
					}
					if version >= span.first && version <= span.last {
						row["editing_room_update"] = editingRoomUpdate(t, rowUpdate(t, row), creation)
					}
				}
			}
			for _, value := range leftOut {
				if value.table != name || (value.rows != nil && !value.rows(row, reading)) {
					continue
				}
				if value.keep == nil {
					delete(row, value.column)
				} else if held, ok := row[value.column]; ok {
					row[value.column] = value.keep(held, row)
				}
			}
			for column, value := range row {
				row[column] = renamed(value, names)
			}
			each.rows = append(each.rows, row)
		}
		if len(each.rows) > 0 && len(each.rows[0]) > 0 {
			compared[name] = each
		}
	}
	return compared, held
}

// rowUpdate is the update a row of doc_updates, read whole (row_to_json), stores.
func rowUpdate(t *testing.T, row map[string]any) []byte {
	t.Helper()
	update, err := hex.DecodeString(strings.TrimPrefix(fmt.Sprint(row["update"]), `\x`))
	if err != nil {
		t.Fatalf("decode doc_updates bytea for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	return update
}

// decodedShapeUpdate reads the content after this row's update, not its random CRDT client id or
// clock. It uses the server's decoder (docs.decodeStoredState) and Proof reader (docs.treeOf).
func decodedShapeUpdate(t *testing.T, document *crdt.Doc, row map[string]any) string {
	t.Helper()
	update := rowUpdate(t, row)
	if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
		t.Fatalf("apply doc_updates for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	tree, err := pmdoc.Read(document.GetXmlFragment(liveFragment))
	if err != nil {
		t.Fatalf("read doc_updates content for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	content, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render doc_updates content for %s at version %s: %v", row["artifact_id"], row["version"], err)
	}
	return content
}

// renamed is value with each minted id it holds, at any depth, named by its natural key.
func renamed(value any, names map[string]string) any {
	switch held := value.(type) {
	case string:
		return uuidText.ReplaceAllStringFunc(held, func(id string) string {
			if name, ok := names[id]; ok {
				return name
			}
			return id
		})
	case []any:
		for index := range held {
			held[index] = renamed(held[index], names)
		}
	case map[string]any:
		for key := range held {
			held[key] = renamed(held[key], names)
		}
	}
	return value
}

// canonicalRows is each row of table as one text, its columns in their order (json.Marshal sorts
// the keys of a map), sorted, so two tables holding the same rows in any order answer one list.
func canonicalRows(t *testing.T, table *shapeTable) []string {
	t.Helper()
	texts := make([]string, 0, len(table.rows))
	for _, row := range table.rows {
		encoded, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("encode a row: %v", err)
		}
		texts = append(texts, string(encoded))
	}
	sort.Strings(texts)
	return texts
}

// assertSameShapeRows checks that every column of every table that holds a row after
// either seed holds the same values in both, the values leftOut names aside. Its inventory comes
// first: each table pg_class lists with a row that the comparison does not read fails, by name,
// so a table a later writer fills cannot be left out unseen. A table whose rows differ is named,
// with the columns whose values differ and up to three rows only one seed holds. firstGrown and
// secondGrown are the documents each seed grew past the new-document limit (shapeRows), nil for
// none.
func assertSameShapeRows(t *testing.T, first, second *store.Store, firstGrown, secondGrown map[string]editingRoomSpan) {
	t.Helper()
	firstTables, firstHeld := shapeRows(t, first, firstGrown)
	secondTables, secondHeld := shapeRows(t, second, secondGrown)
	for _, held := range [][]string{firstHeld, secondHeld} {
		for _, table := range held {
			if firstTables[table] == nil || secondTables[table] == nil {
				t.Errorf("%s holds rows and the comparison reads no column of it in both seeds", table)
			}
		}
	}
	if len(firstTables) == 0 {
		t.Fatal("the comparison read no table, so it proves nothing")
	}
	for _, table := range slices.Sorted(func(yield func(string) bool) {
		for name := range firstTables {
			if !yield(name) {
				return
			}
		}
	}) {
		firstRows, secondRows := firstTables[table], secondTables[table]
		if secondRows == nil {
			continue
		}
		a, b := canonicalRows(t, firstRows), canonicalRows(t, secondRows)
		if slices.Equal(a, b) {
			continue
		}
		t.Errorf("%s: the two seeds write different rows (%d and %d); the columns that differ: %v; rows only in the first: %q; rows only in the second: %q",
			table, len(a), len(b), differingColumns(firstRows, secondRows), onlyIn(a, b), onlyIn(b, a))
	}
}

// differingColumns is each column whose values, as a multiset, differ between two reads of one
// table.
func differingColumns(first, second *shapeTable) []string {
	values := func(table *shapeTable, column string) []string {
		held := make([]string, 0, len(table.rows))
		for _, row := range table.rows {
			encoded, _ := json.Marshal(row[column])
			held = append(held, string(encoded))
		}
		sort.Strings(held)
		return held
	}
	var differ []string
	for _, column := range first.columns {
		if !slices.Equal(values(first, column), values(second, column)) {
			differ = append(differ, column)
		}
	}
	return differ
}

// onlyIn is up to three of the rows a holds more often than b.
func onlyIn(a, b []string) []string {
	counts := map[string]int{}
	for _, row := range b {
		counts[row]++
	}
	var only []string
	for _, row := range a {
		if counts[row] > 0 {
			counts[row]--
			continue
		}
		if len(only) < 3 {
			only = append(only, row)
		}
	}
	return only
}

// timesOnOrAfter is each timestamp column whose values the seed chooses - each one the repeat
// row compares, leftOut's aside - that holds a value on or after day, named by its table and
// column with the first such value, in the order of the tables' names and the columns'. The day's
// events are the one set of rows dated in it, with what is read off them: an event whose actor is
// a session of roster is one of them, since no other event of the shape has one as its actor; a
// row that names a roster session is one a trigger writes from them (issue_sessions,
// events_session_actor's projection); an issue's last_event_at is the time of its newest
// event, which settleEventCounters reads off the events, the day's among them; and the keyword
// fill's search_text_versions_fill.event_at and the block index's
// block_index_event_cursors.event_at are the time of the event at each one's cursor, the newest
// event, which each reads off it. Those columns, and the cursor the seed opens the display tree
// fill at, are passed over (cursorColumns). A row template holds as it stands, template being
// a database of the same migrated template that holds no shape, is one the migrations wrote at
// their own time (schema_migrations, the store's attribute nodes), and is passed over too.
func timesOnOrAfter(t *testing.T, database, template *store.Store, day time.Time, roster []string) []string {
	t.Helper()
	tables, _ := shapeRows(t, database, nil)
	migrated := map[string]map[string]bool{}
	templateTables, _ := shapeRows(t, template, nil)
	for name, table := range templateTables {
		migrated[name] = map[string]bool{}
		for _, row := range canonicalRows(t, table) {
			migrated[name][row] = true
		}
	}
	var late []string
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range tables {
			if !yield(name) {
				return
			}
		}
	}) {
		table := tables[name]
		for _, column := range table.columns {
			if !strings.HasPrefix(table.types[column], "timestamp") && table.types[column] != "date" {
				continue
			}
			if slices.Contains(cursorColumns, name+"."+column) {
				continue
			}
		rows:
			for _, row := range table.rows {
				if actor, ok := row["actor"].(map[string]any); ok && actor["kind"] == "session" && slices.Contains(roster, fmt.Sprint(actor["id"])) {
					continue
				}
				for _, value := range row {
					if text, ok := value.(string); ok && slices.Contains(roster, text) {
						continue rows
					}
				}
				text, ok := row[column].(string)
				if !ok {
					continue
				}
				if encoded, err := json.Marshal(row); err == nil && migrated[name][string(encoded)] {
					continue
				}
				at, err := time.Parse(time.RFC3339Nano, text)
				if err != nil {
					if at, err = time.Parse(time.DateOnly, text); err != nil {
						t.Fatalf("read %s.%s %q as a time: %v", name, column, text, err)
					}
				}
				if !at.Before(day) {
					late = append(late, fmt.Sprintf("%s.%s (%s)", name, column, text))
					break
				}
			}
		}
	}
	return late
}

// cursorColumns are the timestamp columns timesOnOrAfter passes over, each by its table and its
// column: the time of an issue's newest event (issues.last_event_at) and of the event at the
// keyword fill's cursor (search_text_versions_fill.event_at) and at the block index's
// (block_index_event_cursors.event_at), each the time of a day's event where that is the newest,
// and the cursor the seed opens the display tree fill at (text_tree_rebuild.through,
// shapeTextTreeCursor), past every stored text and the database's clock, which no row of the shape
// is dated at.
var cursorColumns = []string{"block_index_event_cursors.event_at", "issues.last_event_at", "search_text_versions_fill.event_at", "text_tree_rebuild.through"}
