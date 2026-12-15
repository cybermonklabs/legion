package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// `event-store history` copies, once, the rows Dispatch's Postgres wrote before the writer's first
// stored message into events.dispatch_history_by_issue, each row as its JSON beside its table and
// id. Its cut for a table is the publish time of the oldest message events.bus holds in the capture
// family that carries that table's facts after it. It reads the front door's history route only, as
// the ClickHouse login that route names, and keeps no state of its own: a restart reads, for each
// table, the highest id it stored and goes on after it.

// historyTarget is ordered by issue first, so one issue's timeline reads its history rows alone.
const historyTarget = "events.dispatch_history_by_issue"

const historyInsert = "INSERT INTO " + historyTarget + " (source_table, source_id, at, project, issue_key, row) FORMAT JSONEachRow"

const (
	// historyPageRows is the most rows one Postgres read answers. A read of five of the tables walks
	// the table's primary key from the last row read, so it stays well inside the read-only login's
	// statement timeout however many rows lie after the cut. workflow_nodes is read in the byte order
	// of kind/id, the order ClickHouse compares its stored source_id in, which its primary key does
	// not hold, so each of its reads scans and sorts the whole table.
	historyPageRows = 5000
	// historyRequestBytes is the most body bytes one insert carries: far below the front door's body
	// limit, and an insert of that size uses a small part of the history profile's fixed memory and
	// run time, which the copy cannot raise.
	historyRequestBytes = 16 << 20
)

// stepRecorded names the cut of a step's node and tuples: the publish time of the first
// step.recorded the store holds, Dispatch's event of a step's write, from which the bus carries
// every step write.
const stepRecorded = "step.recorded"

// historyTable is one table of Dispatch's Postgres the copy reads.
type historyTable struct {
	name string
	// family is the capture filter whose oldest stored message is this table's cut ($2): the bus
	// carries the table's facts from then on.
	family string
	// steps marks a table that holds a step's rows, whose cut is the first stored step.recorded
	// ($4) instead.
	steps bool
	// numeric marks a bigint id, whose highest stored value is read as a number; every other id is
	// text that sorts in ClickHouse as its read sorts in Postgres.
	numeric bool
	// start is the key before the first row.
	start string
	// page reads the rows after the key $1, at most $3 of them, in key order: each row's key and,
	// for a row written before its cut that a reader beyond its parties may read, its line for
	// historyInsert.
	page string
}

// historyLine is the SQL of one JSONEachRow line of historyTarget.
func historyLine(table, id, at, project, issue, row string) string {
	return fmt.Sprintf(`json_build_object('source_table', '%s', 'source_id', %s, `+
		`'at', to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.MS'), 'project', %s, 'issue_key', %s, `+
		`'row', %s::text)::text`, table, id, at, project, issue, row)
}

// historyPage is the SQL of a page read: each row's key, and the line of a row written before its
// cut that keep holds for, from the rows after the key $1 in key order. A row skipped for either
// reason still advances the key.
func historyPage(key, at, cut, keep, line, from, after, order string) string {
	return "SELECT " + key + ", CASE WHEN " + at + " < " + cut + " AND " + keep + " THEN " + line + " END FROM " + from +
		" WHERE " + after + " ORDER BY " + order + " LIMIT $3"
}

// historyBodyColumns are the columns of artifact_versions that hold a version's document rather
// than its metadata: its text, its file bytes and the search vector made from its text.
var historyBodyColumns = []string{"markdown", "content", "search"}

const nilUUID = "00000000-0000-0000-0000-000000000000"

// nodeAttributesAt is a node's attributes as they stood at its cut, read from its value tuples,
// each the record of one attribute's setting with its time. An attribute no tuple sets at or after
// the cut keeps the value the node holds; one set again after the cut takes the newest value tuple
// before it; and one set only at or after the cut is left out. A string attribute's tuple text is
// its value; another attribute's text is read as JSON of that attribute's type where it reads as
// one.
func nodeAttributesAt(cut string) string {
	return `(SELECT coalesce(jsonb_object_agg(a.key, held.value), '{}')
	FROM jsonb_each(n.attributes) a
	CROSS JOIN LATERAL (SELECT CASE
		WHEN NOT EXISTS (SELECT FROM workflow_tuples v WHERE v.from_kind = n.kind AND v.from_id = n.id
			AND v.kind = a.key AND v.to_kind = 'value' AND v.at >= ` + cut + `) THEN a.value
		ELSE (SELECT CASE WHEN jsonb_typeof(a.value) = 'string' THEN to_jsonb(v.to_id)
				ELSE coalesce(CASE WHEN pg_input_is_valid(v.to_id, 'jsonb') THEN
					CASE WHEN jsonb_typeof(v.to_id::jsonb) = jsonb_typeof(a.value) THEN v.to_id::jsonb END END, to_jsonb(v.to_id)) END
			FROM workflow_tuples v WHERE v.from_kind = n.kind AND v.from_id = n.id AND v.kind = a.key
				AND v.to_kind = 'value' AND v.at < ` + cut + ` ORDER BY v.at DESC, v.seq DESC LIMIT 1)
		END AS value) held
	WHERE held.value IS NOT NULL)`
}

// historyTables are the tables the copy reads, in the order it copies them, each cut where the bus
// began carrying its writes. Dispatch publishes each owned event on its lanes, the event log
// itself; a handoff with handoff.recorded and a document version with artifact.version, both on
// Dispatch's lanes; a step's write, its node and tuples, with step.recorded. The daemon's field
// changes reach Dispatch as its state lane's events, and a whole read of the daemon's state,
// which Dispatch makes over HTTP, writes the same fields with no event of its own; they keep the
// state lane's cut. A plan's write, its node and tuples, reaches no bus event; plans keep the state
// lane's cut too. The columns of artifact_versions are read from the catalogue, so a column a later
// migration adds is copied unless it is one of historyBodyColumns.
//
// Every caller of the store reads the history table, so the copy leaves out the rows Dispatch keeps
// for their parties alone, which the bus never carries either: a document a session owns, with no
// issue and no project, with its versions and events; and every event with no owner but the kinds
// that belong to no party. Those kinds, an explicit list so a kind Dispatch adds later is left out
// until it is named here, are priority.updated and access_group.changed, whose priority or group
// belongs to no project, issue or document, and references.published when the document its payload
// names has a project. A session's message or state, and any other event with no owner, is not
// copied.
//
// A row written before its cut can still change after it, and the bus carries what changes then.
// So the copy writes a step or plan node's attributes as they stood at its cut (nodeAttributesAt)
// and leaves out an event's published_at when it is at or after the cut. The other fields that
// change keep no time of their own and are copied as they stand at the copy: an event's outbox
// bookkeeping (attempts, the next attempt, destinations, refusals, owed keys) and a payload Dispatch
// adds to later (an approval's digest), and a document version's summary, rename and acceptance by
// a comment and its render stamp. The observations, the handoffs and the tuples never change.
func historyTables(ctx context.Context, db *dispatchDB) ([]historyTable, error) {
	nodeCut := "(CASE WHEN n.kind = 'step' THEN $4::timestamptz ELSE $2::timestamptz END)"
	tupleCut := "(CASE WHEN t.from_kind = 'step' THEN $4::timestamptz ELSE $2::timestamptz END)"
	metadata, err := metadataColumns(ctx, db)
	if err != nil {
		return nil, err
	}
	return []historyTable{{
		name: "events", family: dispatchFamily, numeric: true, start: "0",
		page: historyPage("e.id::text", "e.created_at", "$2",
			"(coalesce(e.issue_key, e.project_key, ar.issue_key, ar.project_key) IS NOT NULL OR "+
				"(e.issue_key IS NULL AND e.project_key IS NULL AND e.artifact_id IS NULL AND "+
				"(e.type IN ('priority.updated', 'access_group.changed') OR (e.type = 'references.published' AND referenced.project_key IS NOT NULL))))",
			historyLine("events", "e.id::text", "e.created_at",
				"coalesce(e.project_key, i.project_key, ar.project_key, '')", "coalesce(e.issue_key, ar.issue_key, '')",
				"(to_jsonb(e) - CASE WHEN e.published_at >= $2 THEN 'published_at' ELSE '' END)"),
			"events e LEFT JOIN issues i ON i.key = e.issue_key LEFT JOIN artifacts ar ON ar.id = e.artifact_id "+
				"LEFT JOIN artifacts referenced ON referenced.id = CASE WHEN e.type = 'references.published' AND e.payload ->> 'artifact_id' ~ "+
				"'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN (e.payload ->> 'artifact_id')::uuid END",
			"e.id > $1::text::bigint", "e.id"),
	}, {
		name: "legion_observations", family: legionFamily, numeric: true, start: "0",
		page: historyPage("o.id::text", "o.observed_at", "$2", "true",
			historyLine("legion_observations", "o.id::text", "o.observed_at", "o.project", "o.issue_key", "row_to_json(o)"),
			"legion_observations o", "o.id > $1::text::bigint", "o.id"),
	}, {
		name: "handoffs", family: dispatchFamily, start: nilUUID,
		page: historyPage("h.id::text", "h.created_at", "$2", "true",
			historyLine("handoffs", "h.id::text", "h.created_at", "coalesce(i.project_key, '')", "h.issue_key", "row_to_json(h)"),
			"handoffs h LEFT JOIN issues i ON i.key = h.issue_key", "h.id > $1::text::uuid", "h.id"),
	}, {
		// The node's key is two columns, read as one text key in byte order, which is the order
		// ClickHouse compares the stored source_id in.
		name: "workflow_nodes", family: legionFamily, steps: true, start: "",
		page: historyPage("n.kind || '/' || n.id", "n.made_at", nodeCut, "true",
			historyLine("workflow_nodes", "n.kind || '/' || n.id", "n.made_at",
				"coalesce(n.attributes ->> 'project', '')", "coalesce(n.attributes ->> 'issue', '')",
				"(to_jsonb(n) || jsonb_build_object('attributes', "+nodeAttributesAt(nodeCut)+"))"),
			"workflow_nodes n", `(n.kind || '/' || n.id) COLLATE "C" > $1::text`, `(n.kind || '/' || n.id) COLLATE "C"`),
	}, {
		name: "workflow_tuples", family: legionFamily, steps: true, numeric: true, start: "0",
		page: historyPage("t.seq::text", "t.at", tupleCut, "true",
			historyLine("workflow_tuples", "t.seq::text", "t.at", "coalesce(n.attributes ->> 'project', '')",
				"coalesce(n.attributes ->> 'issue', CASE WHEN t.to_kind = 'issue' THEN t.to_id END, '')", "row_to_json(t)"),
			"workflow_tuples t LEFT JOIN workflow_nodes n ON n.kind = t.from_kind AND n.id = t.from_id",
			"t.seq > $1::text::bigint", "t.seq"),
	}, {
		name: "artifact_versions", family: dispatchFamily, start: nilUUID,
		page: historyPage("v.id::text", "v.created_at", "$2", "coalesce(ar.issue_key, ar.project_key) IS NOT NULL",
			historyLine("artifact_versions", "v.id::text", "v.created_at", "coalesce(ar.project_key, '')",
				"coalesce(ar.issue_key, '')", "row_to_json(m)"),
			"artifact_versions v LEFT JOIN artifacts ar ON ar.id = v.artifact_id CROSS JOIN LATERAL (SELECT "+metadata+") m",
			"v.id > $1::text::uuid", "v.id"),
	}}, nil
}

// metadataColumns is the select list of artifact_versions' metadata, every column but
// historyBodyColumns, each qualified by the alias v.
func metadataColumns(ctx context.Context, db *dispatchDB) (string, error) {
	rows, err := db.query(ctx, `SELECT attname FROM pg_attribute
		WHERE attrelid = 'artifact_versions'::regclass AND attnum > 0 AND NOT attisdropped ORDER BY attnum`)
	if err != nil {
		return "", fmt.Errorf("read the columns of artifact_versions: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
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

// historyDoor sends requests to the front door's history route, which signs them in to ClickHouse
// as the history login.
type historyDoor struct {
	url       string
	tokenFile string
	client    *http.Client
}

// doorError is a request the door or ClickHouse refused.
type doorError struct {
	status int
	code   string
	detail string
}

func (e *doorError) Error() string {
	if e.code != "" {
		return fmt.Sprintf("HTTP %d, ClickHouse code %s: %s", e.status, e.code, e.detail)
	}
	return fmt.Sprintf("HTTP %d: %s", e.status, e.detail)
}

// overBound reports a request too large to run: one the door refused for its body's size, or one
// ClickHouse stopped at the history profile's memory or run-time limit (MEMORY_LIMIT_EXCEEDED,
// TIMEOUT_EXCEEDED, TOO_SLOW). A smaller request of the same rows can run.
func (e *doorError) overBound() bool {
	return e.status == http.StatusRequestEntityTooLarge || e.code == "241" || e.code == "159" || e.code == "160"
}

// post sends one request. It reads the projected token file before every request: the token
// lives at most 600 seconds and the kubelet replaces the file before it expires, while the copy
// runs longer.
func (d historyDoor) post(ctx context.Context, params url.Values, body []byte) ([]byte, error) {
	token, err := os.ReadFile(d.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the token file: %w", err)
	}
	endpoint, err := url.Parse(d.url)
	if err != nil {
		return nil, err
	}
	endpoint.RawQuery = params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint.String(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := d.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		detail, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &doorError{status: resp.StatusCode, code: resp.Header.Get("X-ClickHouse-Exception-Code"), detail: strings.TrimSpace(string(detail))}
	}
	return io.ReadAll(resp.Body)
}

func (d historyDoor) query(ctx context.Context, sql string) ([]byte, error) {
	return d.post(ctx, url.Values{"query": {sql}}, nil)
}

type history struct {
	door     historyDoor
	pageRows int
	maxBytes int
}

func newHistory(doorURL, tokenFile string) *history {
	return &history{
		door:     historyDoor{url: doorURL, tokenFile: tokenFile, client: &http.Client{Timeout: 330 * time.Second}},
		pageRows: historyPageRows,
		maxBytes: historyRequestBytes,
	}
}

// runHistory is `event-store history`.
func runHistory(ctx context.Context) error {
	databaseURL, doorURL, tokenFile := os.Getenv("DISPATCH_DATABASE_URL"), os.Getenv("HISTORY_URL"), os.Getenv("HISTORY_TOKEN_FILE")
	if databaseURL == "" || doorURL == "" || tokenFile == "" {
		return errors.New("DISPATCH_DATABASE_URL, HISTORY_URL and HISTORY_TOKEN_FILE are required")
	}
	return newHistory(doorURL, tokenFile).run(ctx, databaseURL)
}

// run reads the cuts, refusing to start while a family has none, and then copies each table
// through one Postgres connection.
func (h *history) run(ctx context.Context, databaseURL string) error {
	cuts, err := h.cuts(ctx)
	if err != nil {
		return err
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return fmt.Errorf("parse DISPATCH_DATABASE_URL: %w", err)
	}
	config.RuntimeParams["application_name"] = "event-store-history"
	// Each row's JSON writes its timestamps in the session's zone.
	config.RuntimeParams["timezone"] = "UTC"
	db, err := connectDispatch(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = db.conn.Close(context.Background()) }()
	tables, err := historyTables(ctx, db)
	if err != nil {
		return err
	}
	for _, table := range tables {
		if err := h.copyTable(ctx, db, table, cuts); err != nil {
			return fmt.Errorf("copy %s: %w", table.name, err)
		}
	}
	return nil
}

// dispatchDB is the copy's one connection to Dispatch's database. The read-only login's server ends
// a session idle past its timeout, and a page's inserts leave the session idle, so a read that finds
// its session ended opens one again (closed).
type dispatchDB struct {
	config *pgx.ConnConfig
	conn   *pgx.Conn
}

func connectDispatch(ctx context.Context, config *pgx.ConnConfig) (*dispatchDB, error) {
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to Dispatch's database: %w", err)
	}
	return &dispatchDB{config: config, conn: conn}, nil
}

func (d *dispatchDB) query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if d.closed() {
		slog.Warn("Dispatch's database ended the session; connecting again")
		opened, err := connectDispatch(ctx, d.config)
		if err != nil {
			return nil, err
		}
		d.conn = opened.conn
	}
	return d.conn.Query(ctx, sql, args...)
}

// closed reports a session the server ended, which a read opens again.
func (d *dispatchDB) closed() bool { return d.conn.IsClosed() }

// cuts reads, for each capture family, the publish time of the oldest message events.bus holds, and
// the publish time of the first step.recorded it holds (Dispatch's subjects end in the event's
// type). A family with none, or no step.recorded, has no cut yet, and the copy refuses to start.
func (h *history) cuts(ctx context.Context) (map[string]time.Time, error) {
	var family strings.Builder
	family.WriteString("multiIf(")
	for _, filter := range captureFilters {
		fmt.Fprintf(&family, "startsWith(subject, '%s'), '%s', ", strings.TrimSuffix(filter, ">"), filter)
	}
	family.WriteString("'')")
	body, err := h.door.query(ctx, "SELECT family, toString(toUnixTimestamp64Nano(min(published_at))) AS oldest FROM "+
		"(SELECT "+family.String()+" AS family, published_at FROM events.bus) WHERE family != '' GROUP BY family UNION ALL "+
		"SELECT '"+stepRecorded+"' AS family, toString(toUnixTimestamp64Nano(min(published_at))) AS oldest FROM events.bus "+
		"WHERE startsWith(subject, '"+strings.TrimSuffix(dispatchFamily, ">")+"') AND endsWith(subject, '."+stepRecorded+"') "+
		"HAVING count() > 0 FORMAT JSONEachRow")
	if err != nil {
		return nil, fmt.Errorf("read the oldest stored message of each family: %w", err)
	}
	cuts := map[string]time.Time{}
	decoder := json.NewDecoder(bytes.NewReader(body))
	for decoder.More() {
		var row struct{ Family, Oldest string }
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("read the oldest stored message of each family: %w", err)
		}
		nanos, err := strconv.ParseInt(row.Oldest, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("read the oldest stored message of %s: %w", row.Family, err)
		}
		cuts[row.Family] = time.Unix(0, nanos).UTC()
	}
	var missing []string
	for _, filter := range captureFilters {
		if _, ok := cuts[filter]; !ok {
			missing = append(missing, filter)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("events.bus holds no message of %s, so the cut, the oldest message the writer stored in each family, does not exist yet; the copy starts once the writer has stored one of each", strings.Join(missing, ", "))
	}
	if _, ok := cuts[stepRecorded]; !ok {
		return nil, fmt.Errorf("events.bus holds no %s, Dispatch's event of a step's write, so the steps' cut does not exist yet: until Dispatch publishes it the bus carries no step write, and the copy starts once the writer has stored one", stepRecorded)
	}
	for _, name := range append(slices.Clone(captureFilters), stepRecorded) {
		slog.Info("history cut", "of", name, "oldest_stored", cuts[name].Format(time.RFC3339Nano))
	}
	return cuts, nil
}

// lastStored is the key of the last row of table the store holds, or the table's start.
func (h *history) lastStored(ctx context.Context, table historyTable) (string, error) {
	highest := "max(source_id)"
	if table.numeric {
		highest = "toString(max(toUInt64OrZero(source_id)))"
	}
	body, err := h.door.query(ctx, "SELECT "+highest+" AS last FROM "+historyTarget+" WHERE source_table = '"+table.name+"' FORMAT JSONEachRow")
	if err != nil {
		return "", fmt.Errorf("read the last row stored: %w", err)
	}
	var row struct{ Last string }
	if err := json.Unmarshal(body, &row); err != nil {
		return "", fmt.Errorf("read the last row stored: %w", err)
	}
	if row.Last == "" || (table.numeric && row.Last == "0") {
		return table.start, nil
	}
	return row.Last, nil
}

// copyTable stores the rows of table written before their cut, from the row after the last one
// stored, a page at a time, each page's rows in key order. The highest stored key is therefore the
// end of what is stored, and a page read again after the session ended starts after the last key
// read.
func (h *history) copyTable(ctx context.Context, db *dispatchDB, table historyTable, cuts map[string]time.Time) error {
	after, err := h.lastStored(ctx, table)
	if err != nil {
		return err
	}
	resumed := after
	bounds := []time.Time{microsecondAfter(cuts[table.family])}
	logged := []any{"table", table.name, "cut", cuts[table.family].Format(time.RFC3339Nano)}
	if table.steps {
		bounds = append(bounds, microsecondAfter(cuts[stepRecorded]))
		logged = append(logged, "steps_cut", cuts[stepRecorded].Format(time.RFC3339Nano))
	}
	copied, skipped := 0, 0
	for {
		page, err := h.readPage(ctx, db, table, after, bounds)
		if err != nil && db.closed() {
			page, err = h.readPage(ctx, db, table, after, bounds)
		}
		if err != nil {
			return fmt.Errorf("read a page: %w", err)
		}
		if err := h.store(ctx, page.lines); err != nil {
			return err
		}
		copied += len(page.lines)
		skipped += page.read - len(page.lines)
		after = page.last
		if page.read < h.pageRows {
			break
		}
	}
	slog.Info("history copied a table", append(logged, "resumed_after", resumed, "rows_copied", copied, "rows_skipped", skipped)...)
	return nil
}

// microsecondAfter is cut rounded up to the microsecond, which keeps every row Postgres, with its
// microseconds, wrote before cut.
func microsecondAfter(cut time.Time) time.Time {
	before := cut.Truncate(time.Microsecond)
	if before.Before(cut) {
		before = before.Add(time.Microsecond)
	}
	return before
}

// historyRead is one page: the rows it read, the last key among them, and the lines of the rows it
// keeps.
type historyRead struct {
	read  int
	last  string
	lines []string
}

// readPage reads the page after the key after: $2 is the table's cut and, for a table of steps, $4
// the steps' cut.
func (h *history) readPage(ctx context.Context, db *dispatchDB, table historyTable, after string, bounds []time.Time) (historyRead, error) {
	var page historyRead
	args := []any{after, bounds[0], h.pageRows}
	for _, bound := range bounds[1:] {
		args = append(args, bound)
	}
	rows, err := db.query(ctx, table.page, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var line *string
		if err := rows.Scan(&page.last, &line); err != nil {
			return page, err
		}
		page.read++
		if line != nil {
			page.lines = append(page.lines, *line)
		}
	}
	return page, rows.Err()
}

// store inserts lines in order, in requests of at most maxBytes each (a single longer line goes
// alone).
func (h *history) store(ctx context.Context, lines []string) error {
	start, size := 0, 0
	for i, line := range lines {
		if i > start && size+len(line)+1 > h.maxBytes {
			if err := h.insert(ctx, lines[start:i]); err != nil {
				return err
			}
			start, size = i, 0
		}
		size += len(line) + 1
	}
	if start < len(lines) {
		return h.insert(ctx, lines[start:])
	}
	return nil
}

// insert sends lines as one insert. Every insert goes with deduplicate_insert=disable, as the
// writer's do: the table's key collapses a row sent again, and a block Keeper keeps through a
// restore would drop a page the copy must send again. A request ClickHouse stops at the history
// profile's limits, or the door refuses for its size, is sent again as two halves, in order. Each
// request has a body of its own, since the transport may still read a refused request's body.
func (h *history) insert(ctx context.Context, lines []string) error {
	size := 0
	for _, line := range lines {
		size += len(line) + 1
	}
	body := make([]byte, 0, size)
	for _, line := range lines {
		body = append(body, line...)
		body = append(body, '\n')
	}
	_, err := h.door.post(ctx, url.Values{"query": {historyInsert}, "wait_end_of_query": {"1"}, "deduplicate_insert": {"disable"}}, body)
	var refused *doorError
	if errors.As(err, &refused) && refused.overBound() && len(lines) > 1 {
		slog.Warn("history insert over the profile's bound; sending it as two halves", "rows", len(lines), "bytes", len(body), "error", err)
		half := len(lines) / 2
		if err := h.insert(ctx, lines[:half]); err != nil {
			return err
		}
		return h.insert(ctx, lines[half:])
	}
	if err != nil {
		return fmt.Errorf("insert %d rows (%d bytes): %w", len(lines), len(body), err)
	}
	return nil
}
