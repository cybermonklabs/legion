package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// historyTable is one table of Dispatch's Postgres the copy reads.
type historyTable struct {
	name string
	// args are the names page binds besides @after and @rows, which the run sets (bound): page is
	// run with exactly these (pgx.StrictNamedArgs), so a name page uses and args lacks, or one no
	// run sets, stops the copy; an unset cut is never read as time zero. The windows run alone binds
	// the build cut at time zero, on purpose, so only its windows' rows fall before a cut.
	args []string
	// numeric marks a bigint id, whose highest stored value is read as a number; every other id is
	// text that sorts in ClickHouse as its read sorts in Postgres.
	numeric bool
	// start is the key before the first row.
	start string
	// resume marks a table a restart goes on with after the highest key stored; a table without it
	// is copied whole at every run.
	resume bool
	// page is the SQL of a read of the rows after the key @after, at most @rows of them (pageSQL).
	page string
}

// pageSQL is the parts of a page's read. Each row it reads gives its key, and for a row written
// (at) before its cut that keep holds for, its line for historyInsert and refusal, the reason the
// copy cannot copy the row, or null. A row skipped still advances the key.
type pageSQL struct {
	key, at, cut, keep, line, refusal, from, after, order string
}

func (p pageSQL) sql() string {
	keep := p.keep
	if keep == "" {
		keep = "true"
	}
	refusal := p.refusal
	if refusal == "" {
		refusal = "NULL::text"
	}
	copied := p.at + " < " + p.cut + " AND " + keep
	return "SELECT " + p.key + ", CASE WHEN " + copied + " THEN " + p.line + " END, CASE WHEN " + copied + " THEN " + refusal + " END" +
		" FROM " + p.from + " WHERE " + p.after + " ORDER BY " + p.order + " LIMIT @rows"
}

// historyLine is the SQL of one JSONEachRow line of historyTarget.
func historyLine(table, id, at, project, issue, row string) string {
	return fmt.Sprintf(`json_build_object('source_table', '%s', 'source_id', %s, `+
		`'at', to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.MS'), 'project', %s, 'issue_key', %s, `+
		`'row', %s::text)::text`, table, id, at, project, issue, row)
}

// historyBodyColumns are the columns of artifact_versions that hold a version's document rather
// than its metadata: its text, its file bytes and the search vector made from its text.
var historyBodyColumns = []string{"markdown", "content", "search"}

const nilUUID = "00000000-0000-0000-0000-000000000000"

// eventDeliveryColumns are the columns of an event that hold its outbox's delivery state: its
// attempts, its next attempt, the destinations it reached and was refused, its last publish error
// and the keys it still owes. Dispatch sets them after the row is written and keeps no time of their
// change, so the copy leaves them out, as a jsonb text[] of keys.
const eventDeliveryColumns = "ARRAY['attempt_count', 'next_attempt_at', 'published_destinations', 'refused_destinations', " +
	"'publish_error', 'owed_keys', 'owed_seq']::text[]"

// nodeAtCut is a lateral read of a node n's attributes as they stood at its cut, as at_cut's two
// columns: attributes, and refusal, the reason the copy cannot write them, or null. Each attribute
// is read from its value tuples, each the record of one attribute's setting with its time. An
// attribute no tuple sets at or after the cut keeps the value the node holds; one set again after
// the cut takes the newest value tuple before it; and one set only at or after the cut is left out.
// A tuple holds the text Dispatch's writer made of the value (workflowstore's write.go and
// plans.go): a string's own text, and the JSON of any other value (a number's digits, a list's
// JSON). So a string attribute takes the text as it is, and any other attribute the text read as
// JSON. A text that is not JSON for an attribute that is not a string is no value the writer
// makes: the copy stops on that node, naming the attribute and its text, rather than guess.
func nodeAtCut(cut string) string {
	return `LATERAL (
	SELECT coalesce(jsonb_object_agg(s.key, s.value) FILTER (WHERE s.value IS NOT NULL), '{}') AS attributes, min(s.refusal) AS refusal
	FROM (
		SELECT a.key,
			CASE WHEN NOT t.late THEN a.value
				WHEN t.text IS NULL THEN NULL
				WHEN jsonb_typeof(a.value) = 'string' THEN to_jsonb(t.text)
				WHEN pg_input_is_valid(t.text, 'jsonb') THEN t.text::jsonb END AS value,
			CASE WHEN t.late AND t.text IS NOT NULL AND jsonb_typeof(a.value) <> 'string' AND NOT pg_input_is_valid(t.text, 'jsonb')
				THEN format('its attribute %s, which is no string, holds the text %s before its cut, which is not JSON, the form Dispatch''s writer gives every value that is no string',
					a.key, quote_literal(t.text)) END AS refusal
		FROM jsonb_each(n.attributes) a
		CROSS JOIN LATERAL (SELECT
			EXISTS (SELECT FROM workflow_tuples v WHERE v.from_kind = n.kind AND v.from_id = n.id
				AND v.kind = a.key AND v.to_kind = 'value' AND v.at >= ` + cut + `) AS late,
			(SELECT v.to_id FROM workflow_tuples v WHERE v.from_kind = n.kind AND v.from_id = n.id AND v.kind = a.key
				AND v.to_kind = 'value' AND v.at < ` + cut + ` ORDER BY v.at DESC, v.seq DESC LIMIT 1) AS text) t
	) s
) at_cut`
}

// historyTables are the tables the copy reads, in the order it copies them, each cut where the bus
// began carrying its writes. Dispatch publishes each owned event on its lanes, the event log
// itself; a handoff with handoff.recorded and a document version with artifact.version, both on
// its lanes. A step's, a run's and a plan's write reaches the bus only from a build that publishes
// step.recorded and plan.recorded, so workflow_nodes and workflow_tuples are cut where the fleet
// began serving such a build, with a window for each rollback below it (historyBuilds). The cut
// reads no node's kind: workflow_nodes holds steps and plans alone (workflowstore's KindStep and
// KindPlan). The daemon's field changes are the one table Dispatch writes after the daemon
// publishes (observationCuts); a row a whole read wrote carries the read's time and the time of
// the project's whole read before it (walkWholeReads). The columns of artifact_versions are read
// from the catalogue, so a column a later migration adds is copied unless it is one of
// historyBodyColumns.
//
// Every caller of the store reads the history table, so the copy leaves out the rows Dispatch keeps
// for their parties alone, which the bus never carries either: a document a session owns, with no
// issue and no project, with its versions and events; and every event with no owner but the kinds
// that belong to no party. Those kinds, an explicit list so a kind Dispatch adds later is left out
// until it is named here, are priority.updated and access_group.changed, whose priority or group
// belongs to no project, issue or document, and references.published when the document its payload
// names has a project. A session's message or state, and any other event with no owner, is not
// copied. The bus never carries an event with no owner, so the copy takes each of the kept kinds
// written before its own start, and one written after it reaches no store.
//
// A row written before its cut can still change after it, and the bus carries what changes then.
// So the copy writes a step or plan node's attributes as they stood at its cut (nodeAtCut) and
// leaves out an event's published_at when it is at or after the cut. It leaves out the rest of an
// event's outbox state too (eventDeliveryColumns): Dispatch's delivery bookkeeping, which keeps no
// time of its own and which no reader of the store reads. The other fields that change keep no
// time of their own and are values at the copy: a payload Dispatch adds to later (an approval's
// digest), and a document version's summary, rename and acceptance by a comment and its render
// stamp. The observations, the handoffs and the tuples never change.
//
// A pull request's credited issue is the one source here no bus event carried the history of:
// Dispatch re-resolved it with no event until its attribution fix, which appends an event for every
// move, of a head row or of a merged pull request's row with no head row. Those events are each
// row's own and carry that row's spelling of the repository, so the copy stores Dispatch's rows as
// Dispatch holds them, one stored row a source row: every pull_request_heads row, keyed by the
// repository GitHub spelled and the number, and every delivery_pull_requests row, keyed the same
// way. An event then names one stored row, and the copy decides nothing among them. Both tables
// are written again at every run, stamped with the copy's start, since no cut bounds them and a
// row changes with no event of its own; a reader takes each key's newest row.
//
// Which issue a pull request belongs to is one rule over those rows and the events after the copy,
// and it lives in the store, not here: the view events.pull_request_issue (the deployment
// repository's transcript-store-infra/events_0002_timeline.sql at commit
// f3e3805b46c17424ad973612dc9026bf1d3bda2e), which the README names and the acceptance runs. A
// head row before a delivery row, the newest move among them, and the row Dispatch's delivery row
// follows on a tie.
func historyTables(ctx context.Context, db *dispatchDB) ([]historyTable, error) {
	owned := "coalesce(e.issue_key, e.project_key, e.artifact_id::text) IS NOT NULL"
	eventCut := "(CASE WHEN " + owned + " THEN @" + dispatchLanesCut + "::timestamptz ELSE @" + copyStartCut + "::timestamptz END)"
	// A step, run or plan row written before the build cut is the copy's; one written inside a
	// rollback's window is the copy's until that window closes, which is also when the bus began
	// carrying its changes again, so the row's attributes are read as they stood then. A row
	// written after the cut and outside every window has no cut here: the bus carries it.
	nodeCut := func(at string) string {
		return "(CASE WHEN " + at + " < @" + serverStartedCut + "::timestamptz THEN @" + serverStartedCut + "::timestamptz ELSE " +
			"(SELECT w.close FROM unnest(@" + rollbackOpens + "::timestamptz[], @" + rollbackCloses + "::timestamptz[]) AS w(open, close) " +
			"WHERE " + at + " >= w.open AND " + at + " < w.close ORDER BY w.close LIMIT 1) END)"
	}
	nodeArgs := []string{serverStartedCut, rollbackOpens, rollbackCloses}
	metadata, err := metadataColumns(ctx, db)
	if err != nil {
		return nil, err
	}
	return []historyTable{{
		name: "events", args: []string{dispatchLanesCut, copyStartCut}, numeric: true, start: "0", resume: true,
		page: pageSQL{key: "e.id::text", at: "e.created_at", cut: eventCut,
			keep: "(coalesce(e.issue_key, e.project_key, ar.issue_key, ar.project_key) IS NOT NULL OR " +
				"(NOT " + owned + " AND " +
				"(e.type IN ('priority.updated', 'access_group.changed') OR (e.type = 'references.published' AND referenced.project_key IS NOT NULL))))",
			line: historyLine("events", "e.id::text", "e.created_at",
				"coalesce(e.project_key, i.project_key, ar.project_key, '')", "coalesce(e.issue_key, ar.issue_key, '')",
				"(to_jsonb(e) - "+eventDeliveryColumns+" - CASE WHEN e.published_at >= "+eventCut+" THEN 'published_at' ELSE '' END)"),
			from: "events e LEFT JOIN issues i ON i.key = e.issue_key LEFT JOIN artifacts ar ON ar.id = e.artifact_id " +
				"LEFT JOIN artifacts referenced ON referenced.id = CASE WHEN e.type = 'references.published' AND e.payload ->> 'artifact_id' ~ " +
				"'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN (e.payload ->> 'artifact_id')::uuid END",
			after: "e.id > @after::text::bigint", order: "e.id"}.sql(),
	}, {
		// Each project's cut, the copy's start for a project observationCuts gives none; and the
		// two times of the whole read whose stamp a row carries.
		name: "legion_observations", numeric: true, start: "0", resume: true,
		args: []string{observationProjects, observationCutTimes, copyStartCut,
			wholeReadProjects, wholeReadTxs, wholeReadFirstIDs, wholeReadStamps, wholeReadTimes, wholeReadPrevious},
		page: pageSQL{key: "o.id::text", at: "o.observed_at", cut: "coalesce(c.cut, @" + copyStartCut + "::timestamptz)",
			line: historyLine("legion_observations", "o.id::text", "o.observed_at", "o.project", "o.issue_key",
				"(CASE WHEN w.project IS NULL THEN to_jsonb(o) "+
					"ELSE to_jsonb(o) || jsonb_build_object('whole_read_at', w.read_at, 'previous_whole_read_at', w.previous) END)"),
			from: "legion_observations o " +
				"LEFT JOIN unnest(@" + observationProjects + "::text[], @" + observationCutTimes + "::timestamptz[]) AS c(project, cut) ON c.project = o.project " +
				"LEFT JOIN unnest(@" + wholeReadProjects + "::text[], @" + wholeReadTxs + "::bigint[], @" + wholeReadFirstIDs + "::bigint[], @" +
				wholeReadStamps + "::timestamptz[], @" + wholeReadTimes + "::timestamptz[], @" + wholeReadPrevious + "::timestamptz[]) " +
				"AS w(project, tx, first_id, stamp, read_at, previous) " +
				"ON w.project = o.project AND w.tx = o.xmin::text::bigint AND o.id >= w.first_id AND w.stamp = o.observed_at",
			after: "o.id > @after::text::bigint", order: "o.id"}.sql(),
	}, {
		name: "handoffs", args: []string{dispatchLanesCut}, start: nilUUID, resume: true,
		page: pageSQL{key: "h.id::text", at: "h.created_at", cut: "@" + dispatchLanesCut + "::timestamptz",
			line: historyLine("handoffs", "h.id::text", "h.created_at", "coalesce(i.project_key, '')", "h.issue_key", "row_to_json(h)"),
			from: "handoffs h LEFT JOIN issues i ON i.key = h.issue_key", after: "h.id > @after::text::uuid", order: "h.id"}.sql(),
	}, {
		// The node's key is two columns, read as one text key in byte order, which is the order
		// ClickHouse compares the stored source_id in.
		name: "workflow_nodes", args: nodeArgs, start: "", resume: true,
		page: pageSQL{key: "n.kind || '/' || n.id", at: "n.made_at", cut: nodeCut("n.made_at"),
			line: historyLine("workflow_nodes", "n.kind || '/' || n.id", "n.made_at",
				"coalesce(n.attributes ->> 'project', '')", "coalesce(n.attributes ->> 'issue', '')",
				"(to_jsonb(n) || jsonb_build_object('attributes', at_cut.attributes))"),
			refusal: "at_cut.refusal",
			from:    "workflow_nodes n CROSS JOIN " + nodeAtCut(nodeCut("n.made_at")),
			after:   `(n.kind || '/' || n.id) COLLATE "C" > @after::text`, order: `(n.kind || '/' || n.id) COLLATE "C"`}.sql(),
	}, {
		name: "workflow_tuples", args: nodeArgs, numeric: true, start: "0", resume: true,
		page: pageSQL{key: "t.seq::text", at: "t.at", cut: nodeCut("t.at"),
			line: historyLine("workflow_tuples", "t.seq::text", "t.at", "coalesce(n.attributes ->> 'project', '')",
				"coalesce(n.attributes ->> 'issue', CASE WHEN t.to_kind = 'issue' THEN t.to_id END, '')", "row_to_json(t)"),
			from:  "workflow_tuples t LEFT JOIN workflow_nodes n ON n.kind = t.from_kind AND n.id = t.from_id",
			after: "t.seq > @after::text::bigint", order: "t.seq"}.sql(),
	}, {
		name: "artifact_versions", args: []string{dispatchLanesCut}, start: nilUUID, resume: true,
		page: pageSQL{key: "v.id::text", at: "v.created_at", cut: "@" + dispatchLanesCut + "::timestamptz", keep: "coalesce(ar.issue_key, ar.project_key) IS NOT NULL",
			line:  historyLine("artifact_versions", "v.id::text", "v.created_at", "coalesce(ar.project_key, '')", "coalesce(ar.issue_key, '')", "row_to_json(m)"),
			from:  "artifact_versions v LEFT JOIN artifacts ar ON ar.id = v.artifact_id CROSS JOIN LATERAL (SELECT " + metadata + ") m",
			after: "v.id > @after::text::uuid", order: "v.id"}.sql(),
	}, {
		// Every head row is copied as Dispatch holds it, under the repository GitHub spelled: its
		// time is the copy's start and its cut 'infinity', so every row is before its cut, stamped
		// with the copy's start.
		name: "pull_request_heads", args: []string{copyStartCut}, start: "",
		page: pageSQL{key: "h.repo || '#' || h.number", at: "@" + copyStartCut + "::timestamptz", cut: "'infinity'::timestamptz",
			line: historyLine("pull_request_heads", "h.repo || '#' || h.number", "@"+copyStartCut+"::timestamptz",
				"coalesce(i.project_key, '')", "coalesce(h.issue_key, '')", "row_to_json(h)"),
			from:  "pull_request_heads h LEFT JOIN issues i ON i.key = h.issue_key",
			after: `(h.repo || '#' || h.number) COLLATE "C" > @after::text`, order: `(h.repo || '#' || h.number) COLLATE "C"`}.sql(),
	}, {
		// Every merged population row, under its own spelling, the same way: a pull request with no
		// head row is credited by this row, and one with head rows is decided among them by the
		// spelling this row carries.
		name: "delivery_pull_requests", args: []string{copyStartCut}, start: "",
		page: pageSQL{key: "d.repo || '#' || d.number", at: "@" + copyStartCut + "::timestamptz", cut: "'infinity'::timestamptz",
			line: historyLine("delivery_pull_requests", "d.repo || '#' || d.number", "@"+copyStartCut+"::timestamptz",
				"coalesce(i.project_key, '')", "coalesce(d.issue_key, '')", "row_to_json(d)"),
			from:  "delivery_pull_requests d LEFT JOIN issues i ON i.key = d.issue_key",
			after: `(d.repo || '#' || d.number) COLLATE "C" > @after::text`, order: `(d.repo || '#' || d.number) COLLATE "C"`}.sql(),
	}}, nil
}

// metadataColumns is the select list of artifact_versions' metadata, every column but
// historyBodyColumns, each qualified by the alias v.
func metadataColumns(ctx context.Context, db *dispatchDB) (string, error) {
	names, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]string, error) { return pgx.CollectRows(rows, pgx.RowTo[string]) },
		`SELECT attname FROM pg_attribute WHERE attrelid = 'artifact_versions'::regclass AND attnum > 0 AND NOT attisdropped ORDER BY attnum`)
	if err != nil {
		return "", fmt.Errorf("read the columns of artifact_versions: %w", err)
	}
	var list []string
	for _, name := range names {
		if !slices.Contains(historyBodyColumns, name) {
			list = append(list, "v."+pgx.Identifier{name}.Sanitize())
		}
	}
	if len(list) == 0 {
		return "", errors.New("artifact_versions has no metadata column")
	}
	return strings.Join(list, ", "), nil
}
