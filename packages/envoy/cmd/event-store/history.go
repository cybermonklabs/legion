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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// `event-store history` copies, once, the rows Dispatch's Postgres wrote before the bus began
// carrying their writes into events.dispatch_history_by_issue, each row as its JSON beside its
// table and id. A table's cut is the publish time of the oldest message events.bus holds on the
// subjects that carry the table's writes, plus a clock margin (cutSources); legion_observations,
// which Dispatch writes after the daemon publishes, is cut per project instead
// (observationCuts). A row written before its cut is copied: a row is written before its message
// is published, so a row whose message the stream no longer held when the writer started is
// written before the cut and never lost. A row both the copy and the bus hold is read once, from
// the bus, matched by the id each copied row carries. It reads the front door's history route only,
// as the ClickHouse login that route names, and keeps no state of its own: a restart reads, for
// each table, the highest id it stored and goes on after it.

// historyTarget is ordered by issue first, so one issue's timeline reads its history rows alone.
const historyTarget = "events.dispatch_history_by_issue"

const historyInsert = "INSERT INTO " + historyTarget + " (source_table, source_id, at, project, issue_key, row) FORMAT JSONEachRow"

const (
	// historyPageRows is the most rows one Postgres read answers. A read of five of the tables walks
	// the table's primary key from the last row read, so it stays well inside the read-only login's
	// statement timeout however many rows lie after the cut. workflow_nodes is read in the byte order
	// of kind/id, the order ClickHouse compares its stored source_id in, which its primary key does
	// not hold, and pull_requests in the order of a key no table holds, so each of their reads scans
	// and sorts the whole table.
	historyPageRows = 5000
	// historyRequestBytes is the most body bytes one insert carries: far below the front door's body
	// limit, and an insert of that size uses a small part of the history profile's fixed memory and
	// run time, which the copy cannot raise.
	historyRequestBytes = 16 << 20
	// cutMargin is added to every cut the bus gives: Postgres stamps a row's write and the stream a
	// message's publish, each on its own clock. The copy refuses to start while the two disagree by
	// more than half of it (checkSkew), so a row written before its message's publish is written
	// before the cut.
	cutMargin = 10 * time.Minute
)

// The types of Dispatch's events of a step's write and of a plan's write, each published on its
// issue's lane under a subject that ends in its type.
const (
	stepRecorded = "step.recorded"
	planRecorded = "plan.recorded"
)

// The names a page binds its cuts by (historyTable.args), besides its key and its page's size.
const (
	// The cuts cutSources give, each the publish time of the oldest stored message on its subjects
	// plus cutMargin.
	dispatchLanesCut = "dispatch_lanes"
	stepRecordedCut  = "step_recorded"
	planRecordedCut  = "plan_recorded"
	// copyStartCut is the copy's start on Dispatch's clock: the cut of the rows no bus event
	// carries.
	copyStartCut = "copy_start"
	// observationProjects and observationCutTimes are legion_observations' cuts, a project's at the
	// same place in each (observationCuts).
	observationProjects = "observation_projects"
	observationCutTimes = "observation_cuts"
)

// A cutSource is a set of subjects of events.bus: the copy refuses to start while none of its
// messages is stored, and the publish time of its oldest stored message, plus margin, is the cut a
// page binds by name. lacking names, in the refusal, what the copy waits for.
type cutSource struct {
	name     string
	subjects string
	margin   time.Duration
	lacking  string
}

// natsMatch is the ClickHouse condition that a message's subject matches the NATS filter pattern,
// '*' one token and '>' the rest, as a NATS consumer's filter matches it.
func natsMatch(pattern string) string {
	expression := regexp.QuoteMeta(pattern)
	expression = strings.ReplaceAll(expression, `\*`, `[^.]+`)
	expression = strings.ReplaceAll(expression, ">", ".+")
	return "match(subject, " + clickHouseString("^"+expression+"$") + ")"
}

// clickHouseString is s as a ClickHouse string literal.
func clickHouseString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

// dispatchLanes are the subjects Dispatch's outbox publishes its events on: an issue's lanes, a
// document's and a project's (outbox's envelope). Its other subjects, notifications.dispatch.server.started
// among them, carry no write of a table the copy reads.
var dispatchLanes = "(" + natsMatch(bus.DispatchTopicPrefix+"issue.>") + " OR " +
	natsMatch(bus.DispatchTopicPrefix+"document.>") + " OR " + natsMatch(bus.DispatchTopicPrefix+"project.>") + ")"

// stateLane is the daemons' state lane as Dispatch's intake filters it (legion's intake.go,
// stateSubject): a Legion deployment's token and then `.state`. The Legion family's other lanes,
// the wake reports, the hand-offs to a session and the controller's notices, carry no observation.
var stateLane = natsMatch(contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix)

// cutSources are the subjects every cut is read from, and the presence the copy waits for, in the
// order the refusal and the log name them. The three capture families are cut too but bound no
// table: the copy waits for each, as the writer's stream carries each. legion_observations is cut
// per project from the state lane (observationCuts).
var cutSources = []cutSource{
	{name: "legion_family", subjects: natsMatch(legionFamily), margin: cutMargin, lacking: "message of " + legionFamily},
	{name: "dispatch_family", subjects: natsMatch(dispatchFamily), margin: cutMargin, lacking: "message of " + dispatchFamily},
	{name: "github_family", subjects: natsMatch(githubFamily), margin: cutMargin, lacking: "message of " + githubFamily},
	{name: "state_lane", subjects: stateLane, margin: cutMargin,
		lacking: "state message (" + contracts.LegionNoticeTopicPrefix + "*" + contracts.LegionStateSuffix + "), which cuts legion_observations"},
	{name: dispatchLanesCut, subjects: dispatchLanes, margin: cutMargin,
		lacking: "message on Dispatch's issue, document or project lanes, which cut the event log, the handoffs and the versions"},
	{name: stepRecordedCut, subjects: natsMatch(bus.DispatchTopicPrefix+"issue.>") + " AND endsWith(subject, '." + stepRecorded + "')", margin: cutMargin,
		lacking: stepRecorded + ", Dispatch's event of a step's write, which cuts the step nodes and tuples"},
	{name: planRecordedCut, subjects: natsMatch(bus.DispatchTopicPrefix+"issue.>") + " AND endsWith(subject, '." + planRecorded + "')", margin: cutMargin,
		lacking: planRecorded + ", Dispatch's event of a plan's write, which cuts the plan nodes and tuples"},
}

// historyTable is one table of Dispatch's Postgres the copy reads.
type historyTable struct {
	name string
	// args are the names page binds besides @after and @rows, each a cut or a list of them the
	// run sets (bound): page is run with exactly these (pgx.StrictNamedArgs), so a name page uses
	// and args lacks, or one no run sets, stops the copy rather than reading as time zero.
	args []string
	// numeric marks a bigint id, whose highest stored value is read as a number; every other id is
	// text that sorts in ClickHouse as its read sorts in Postgres.
	numeric bool
	// start is the key before the first row.
	start string
	// resume marks a table a restart goes on with after the highest key stored; a table without it
	// is copied whole at every run.
	resume bool
	// page reads the rows after the key @after, at most @rows of them, in key order: each row's key
	// and, for a row written before its cut that a reader beyond its parties may read, its line for
	// historyInsert.
	page string
}

// historyLine is the SQL of one JSONEachRow line of historyTarget.
func historyLine(table, id, at, project, issue, row string) string {
	return fmt.Sprintf(`json_build_object('source_table', '%s', 'source_id', %s, `+
		`'at', to_char(%s AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS.MS'), 'project', %s, 'issue_key', %s, `+
		`'row', %s::text)::text`, table, id, at, project, issue, row)
}

// historyPage is the SQL of a page read: each row's key, and the line of a row written (at) before
// its cut that keep holds for, from the rows after the key @after in key order. A row skipped for
// either reason still advances the key.
func historyPage(key, at, cut, keep, line, from, after, order string) string {
	return "SELECT " + key + ", CASE WHEN " + at + " < " + cut + " AND " + keep + " THEN " + line + " END FROM " + from +
		" WHERE " + after + " ORDER BY " + order + " LIMIT @rows"
}

// historyBodyColumns are the columns of artifact_versions that hold a version's document rather
// than its metadata: its text, its file bytes and the search vector made from its text.
var historyBodyColumns = []string{"markdown", "content", "search"}

const nilUUID = "00000000-0000-0000-0000-000000000000"

// nodeAttributesAt is a node's attributes as they stood at its cut, read from its value tuples,
// each the record of one attribute's setting with its time. An attribute no tuple sets at or after
// the cut keeps the value the node holds; one set again after the cut takes the newest value tuple
// before it; and one set only at or after the cut is left out. A tuple holds the text Dispatch's
// writer made of the value (workflowstore's write.go and plans.go): a string's own text, and the
// JSON of any other value (a number's digits, a list's JSON). So a string attribute takes the text
// as it is, and any other attribute the text read as JSON.
func nodeAttributesAt(cut string) string {
	return `(SELECT coalesce(jsonb_object_agg(a.key, held.value), '{}')
	FROM jsonb_each(n.attributes) a
	CROSS JOIN LATERAL (SELECT CASE
		WHEN NOT EXISTS (SELECT FROM workflow_tuples v WHERE v.from_kind = n.kind AND v.from_id = n.id
			AND v.kind = a.key AND v.to_kind = 'value' AND v.at >= ` + cut + `) THEN a.value
		ELSE (SELECT CASE WHEN jsonb_typeof(a.value) = 'string' THEN to_jsonb(v.to_id) ELSE v.to_id::jsonb END
			FROM workflow_tuples v WHERE v.from_kind = n.kind AND v.from_id = n.id AND v.kind = a.key
				AND v.to_kind = 'value' AND v.at < ` + cut + ` ORDER BY v.at DESC, v.seq DESC LIMIT 1)
		END AS value) held
	WHERE held.value IS NOT NULL)`
}

// eventDeliveryColumns are the columns of an event that hold its outbox's delivery state: its
// attempts, its next attempt, the destinations it reached and was refused, its last publish error
// and the keys it still owes. Dispatch sets them after the row is written and keeps no time of their
// change, so the copy leaves them out, as a jsonb text[] of keys.
const eventDeliveryColumns = "ARRAY['attempt_count', 'next_attempt_at', 'published_destinations', 'refused_destinations', " +
	"'publish_error', 'owed_keys', 'owed_seq']::text[]"

// historyTables are the tables the copy reads, in the order it copies them, each cut where the bus
// began carrying its writes. Dispatch publishes each owned event on its lanes, the event log
// itself; a handoff with handoff.recorded and a document version with artifact.version, both on
// its lanes; a step's write, its node and tuples, with step.recorded, and a plan's with
// plan.recorded. A node of another kind has no cut and is not copied; workflow_nodes holds steps
// and plans alone. The daemon's field changes are the one table Dispatch writes after the daemon
// publishes (observationCuts). The columns of artifact_versions are read from the catalogue, so a
// column a later migration adds is copied unless it is one of historyBodyColumns.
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
// So the copy writes a step or plan node's attributes as they stood at its cut (nodeAttributesAt)
// and leaves out an event's published_at when it is at or after the cut. It leaves out the rest of
// an event's outbox state too (eventDeliveryColumns): Dispatch's delivery bookkeeping, which keeps
// no time of its own and which no reader of the store reads. The other fields that change keep no
// time of their own and are values at the copy: a payload Dispatch adds to later (an approval's
// digest), and a document version's summary, rename and acceptance by a comment and its render
// stamp. The observations, the handoffs and the tuples never change.
//
// A pull request's credited issue is the one source here no bus event carried the history of:
// Dispatch re-resolved it with no event until its attribution fix, which appends an event for every
// move, of a head row or of a merged pull request's row with no head row. So the copy writes, as
// pull_requests, one row a pull request with the issue it is credited to as it stands at the copy,
// stamped with the copy's start, at every run, so a reader takes each pull request's newest row; a
// move after the copy reaches the store as an event, since the copy runs in production only once
// that fix is deployed. The credit is the one Dispatch's issue read answers,
// pull_request_heads.issue_key, where Dispatch holds a head row, and
// delivery_pull_requests.issue_key for a merged pull request it holds no head row of. Each table
// keeps GitHub's spelling of the repository, so the two are matched without case, a pull request's
// key is its repository in lower case, '#', and its number, and among several rows of one key the
// head row Dispatch heard of last, then the repository's exact name, decides.
func historyTables(ctx context.Context, db *dispatchDB) ([]historyTable, error) {
	owned := "coalesce(e.issue_key, e.project_key, e.artifact_id::text) IS NOT NULL"
	eventCut := "(CASE WHEN " + owned + " THEN @" + dispatchLanesCut + "::timestamptz ELSE @" + copyStartCut + "::timestamptz END)"
	nodeCut := func(kind string) string {
		return "(CASE " + kind + " WHEN 'step' THEN @" + stepRecordedCut + "::timestamptz WHEN 'plan' THEN @" + planRecordedCut + "::timestamptz END)"
	}
	metadata, err := metadataColumns(ctx, db)
	if err != nil {
		return nil, err
	}
	return []historyTable{{
		name: "events", args: []string{dispatchLanesCut, copyStartCut}, numeric: true, start: "0", resume: true,
		page: historyPage("e.id::text", "e.created_at", eventCut,
			"(coalesce(e.issue_key, e.project_key, ar.issue_key, ar.project_key) IS NOT NULL OR "+
				"(NOT "+owned+" AND "+
				"(e.type IN ('priority.updated', 'access_group.changed') OR (e.type = 'references.published' AND referenced.project_key IS NOT NULL))))",
			historyLine("events", "e.id::text", "e.created_at",
				"coalesce(e.project_key, i.project_key, ar.project_key, '')", "coalesce(e.issue_key, ar.issue_key, '')",
				"(to_jsonb(e) - "+eventDeliveryColumns+" - CASE WHEN e.published_at >= "+eventCut+" THEN 'published_at' ELSE '' END)"),
			"events e LEFT JOIN issues i ON i.key = e.issue_key LEFT JOIN artifacts ar ON ar.id = e.artifact_id "+
				"LEFT JOIN artifacts referenced ON referenced.id = CASE WHEN e.type = 'references.published' AND e.payload ->> 'artifact_id' ~ "+
				"'^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN (e.payload ->> 'artifact_id')::uuid END",
			"e.id > @after::text::bigint", "e.id"),
	}, {
		// Each project's cut, the copy's start for a project observationCuts gives none.
		name: "legion_observations", args: []string{observationProjects, observationCutTimes, copyStartCut}, numeric: true, start: "0", resume: true,
		page: historyPage("o.id::text", "o.observed_at", "coalesce(c.cut, @"+copyStartCut+"::timestamptz)", "true",
			historyLine("legion_observations", "o.id::text", "o.observed_at", "o.project", "o.issue_key", "row_to_json(o)"),
			"legion_observations o LEFT JOIN unnest(@"+observationProjects+"::text[], @"+observationCutTimes+"::timestamptz[]) AS c(project, cut) ON c.project = o.project",
			"o.id > @after::text::bigint", "o.id"),
	}, {
		name: "handoffs", args: []string{dispatchLanesCut}, start: nilUUID, resume: true,
		page: historyPage("h.id::text", "h.created_at", "@"+dispatchLanesCut+"::timestamptz", "true",
			historyLine("handoffs", "h.id::text", "h.created_at", "coalesce(i.project_key, '')", "h.issue_key", "row_to_json(h)"),
			"handoffs h LEFT JOIN issues i ON i.key = h.issue_key", "h.id > @after::text::uuid", "h.id"),
	}, {
		// The node's key is two columns, read as one text key in byte order, which is the order
		// ClickHouse compares the stored source_id in.
		name: "workflow_nodes", args: []string{stepRecordedCut, planRecordedCut}, start: "", resume: true,
		page: historyPage("n.kind || '/' || n.id", "n.made_at", nodeCut("n.kind"), "true",
			historyLine("workflow_nodes", "n.kind || '/' || n.id", "n.made_at",
				"coalesce(n.attributes ->> 'project', '')", "coalesce(n.attributes ->> 'issue', '')",
				"(to_jsonb(n) || jsonb_build_object('attributes', "+nodeAttributesAt(nodeCut("n.kind"))+"))"),
			"workflow_nodes n", `(n.kind || '/' || n.id) COLLATE "C" > @after::text`, `(n.kind || '/' || n.id) COLLATE "C"`),
	}, {
		name: "workflow_tuples", args: []string{stepRecordedCut, planRecordedCut}, numeric: true, start: "0", resume: true,
		page: historyPage("t.seq::text", "t.at", nodeCut("t.from_kind"), "true",
			historyLine("workflow_tuples", "t.seq::text", "t.at", "coalesce(n.attributes ->> 'project', '')",
				"coalesce(n.attributes ->> 'issue', CASE WHEN t.to_kind = 'issue' THEN t.to_id END, '')", "row_to_json(t)"),
			"workflow_tuples t LEFT JOIN workflow_nodes n ON n.kind = t.from_kind AND n.id = t.from_id",
			"t.seq > @after::text::bigint", "t.seq"),
	}, {
		name: "artifact_versions", args: []string{dispatchLanesCut}, start: nilUUID, resume: true,
		page: historyPage("v.id::text", "v.created_at", "@"+dispatchLanesCut+"::timestamptz", "coalesce(ar.issue_key, ar.project_key) IS NOT NULL",
			historyLine("artifact_versions", "v.id::text", "v.created_at", "coalesce(ar.project_key, '')",
				"coalesce(ar.issue_key, '')", "row_to_json(m)"),
			"artifact_versions v LEFT JOIN artifacts ar ON ar.id = v.artifact_id CROSS JOIN LATERAL (SELECT "+metadata+") m",
			"v.id > @after::text::uuid", "v.id"),
	}, {
		// Every pull request is copied: its time is the copy's start and its cut 'infinity', so
		// every row is before its cut, stamped with the copy's start.
		name: "pull_requests", args: []string{copyStartCut}, start: "",
		page: historyPage("p.key", "@"+copyStartCut+"::timestamptz", "'infinity'::timestamptz", "true",
			historyLine("pull_requests", "p.key", "@"+copyStartCut+"::timestamptz", "coalesce(i.project_key, '')", "coalesce(p.issue_key, '')",
				"json_build_object('repo', p.repo, 'number', p.number, 'url', p.url, 'issue_key', p.issue_key, 'credited_by', p.credited_by)"),
			`(SELECT DISTINCT ON (key) lower(coalesce(h.repo, d.repo)) || '#' || coalesce(h.number, d.number) AS key,
				coalesce(h.repo, d.repo) AS repo, coalesce(h.number, d.number) AS number, coalesce(nullif(h.url, ''), d.url) AS url,
				CASE WHEN h.repo IS NOT NULL THEN h.issue_key ELSE d.issue_key END AS issue_key,
				CASE WHEN h.repo IS NOT NULL THEN 'pull_request_heads' ELSE 'delivery_pull_requests' END AS credited_by
			FROM pull_request_heads h FULL JOIN delivery_pull_requests d ON lower(d.repo) = lower(h.repo) AND d.number = h.number
			ORDER BY key, h.repo IS NULL, h.event_at DESC NULLS LAST, h.repo COLLATE "C", d.updated_at DESC NULLS LAST, d.repo COLLATE "C"
			) p LEFT JOIN issues i ON i.key = p.issue_key`,
			`p.key COLLATE "C" > @after::text`, `p.key COLLATE "C"`),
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

// queryRows runs sql, a statement ending in FORMAT JSONEachRow, and decodes each row it answers
// into a new T.
func queryRows[T any](ctx context.Context, d historyDoor, sql string) ([]T, error) {
	body, err := d.query(ctx, sql)
	if err != nil {
		return nil, err
	}
	var rows []T
	decoder := json.NewDecoder(bytes.NewReader(body))
	for decoder.More() {
		var row T
		if err := decoder.Decode(&row); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// nanoseconds is the time a ClickHouse toUnixTimestamp64Nano wrote as text.
func nanoseconds(text string) (time.Time, error) {
	nanos, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(0, nanos).UTC(), nil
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

// run reads the cuts, refusing to start while a source of one holds no message, while the stream's
// clock and Dispatch's disagree by more than half the margin, or while its Dispatch login cannot
// read a table it copies from; then it copies each table through one Postgres connection.
func (h *history) run(ctx context.Context, databaseURL string) error {
	bound, err := h.cuts(ctx)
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
	if bound[copyStartCut], err = h.checkSkew(ctx, db); err != nil {
		return err
	}
	projects, cuts, err := h.observationCuts(ctx, db)
	if err != nil {
		return refuseDenied(config.User, err)
	}
	bound[observationProjects], bound[observationCutTimes] = projects, cuts
	tables, err := historyTables(ctx, db)
	if err != nil {
		return refuseDenied(config.User, err)
	}
	if err := h.checkGrants(ctx, db, config.User, tables, bound); err != nil {
		return err
	}
	if err := h.recordRun(ctx, bound[copyStartCut].(time.Time)); err != nil {
		return err
	}
	for _, table := range tables {
		if err := h.copyTable(ctx, db, table, bound); err != nil {
			return fmt.Errorf("copy %s: %w", table.name, err)
		}
	}
	return nil
}

// recordRun measures the largest lag between a stored state message's commit, its payload's `at`,
// and its publish, and stores it with the run as copy_runs, one row a run keyed by its start, before
// the copy writes anything else. An intake observation is stamped with its message's commit time,
// so a reader matching a copied observation to a stored state item looks that far past it: the
// larger of cutMargin and the measured lag (window_tail_ms).
func (h *history) recordRun(ctx context.Context, started time.Time) error {
	lags, err := queryRows[struct{ Lag string }](ctx, h.door, "SELECT toString(greatest(ifNull(max(toUnixTimestamp64Milli(published_at) - "+
		"toUnixTimestamp64Milli(parseDateTime64BestEffortOrNull(JSONExtractString(JSONExtractString(raw, 'payload'), 'at'), 3, 'UTC'))), 0), 0)) AS lag "+
		"FROM events.bus WHERE "+stateLane+" FORMAT JSONEachRow")
	if err != nil || len(lags) != 1 {
		return fmt.Errorf("measure the state lane's publish lag: %d rows, %w", len(lags), err)
	}
	lag, err := strconv.ParseInt(lags[0].Lag, 10, 64)
	if err != nil {
		return fmt.Errorf("measure the state lane's publish lag: %w", err)
	}
	margin := cutMargin.Milliseconds()
	id := started.UTC().Format(time.RFC3339Nano)
	row, err := json.Marshal(map[string]any{"started_at": id, "margin_ms": margin, "state_publish_lag_ms": lag, "window_tail_ms": max(margin, lag)})
	if err != nil {
		return err
	}
	line, err := json.Marshal(map[string]string{"source_table": "copy_runs", "source_id": id, "at": started.UTC().Format("2006-01-02 15:04:05.000"),
		"project": "", "issue_key": "", "row": string(row)})
	if err != nil {
		return err
	}
	slog.Info("history run", "started_at", id, "state_publish_lag_ms", lag, "window_tail_ms", max(margin, lag))
	return h.store(ctx, []string{string(line)})
}

// cuts reads, for each of cutSources, the publish time of the oldest message events.bus holds on
// its subjects, in one scan of the stream's subjects and publish times, and answers each cut, that
// time plus the source's margin rounded up to the microsecond Postgres keeps, by name. It refuses
// while any source holds no message, naming each such.
func (h *history) cuts(ctx context.Context) (map[string]any, error) {
	var columns []string
	for _, source := range cutSources {
		columns = append(columns, fmt.Sprintf("toString(toUnixTimestamp64Nano(minIf(published_at, %s))) AS `%s`, toString(countIf(%s)) AS `%s_count`",
			source.subjects, source.name, source.subjects, source.name))
	}
	rows, err := queryRows[map[string]string](ctx, h.door, "SELECT "+strings.Join(columns, ", ")+" FROM events.bus FORMAT JSONEachRow")
	if err != nil || len(rows) != 1 {
		return nil, fmt.Errorf("read the oldest stored message of each cut's subjects: %d rows, %w", len(rows), err)
	}
	bound := map[string]any{}
	var lacking []string
	for _, source := range cutSources {
		if rows[0][source.name+"_count"] == "0" {
			lacking = append(lacking, source.lacking)
			continue
		}
		oldest, err := nanoseconds(rows[0][source.name])
		if err != nil {
			return nil, fmt.Errorf("read the oldest stored message of %s: %w", source.name, err)
		}
		cut := microsecondAfter(oldest.Add(source.margin))
		bound[source.name] = cut
		slog.Info("history cut", "of", source.name, "oldest_published", oldest.Format(time.RFC3339Nano), "cut", cut.Format(time.RFC3339Nano))
	}
	if len(lacking) > 0 {
		return nil, fmt.Errorf("events.bus holds no %s: the cut of each is the oldest such message the writer stored, so the copy starts once the writer has stored one of each", strings.Join(lacking, "; no "))
	}
	return bound, nil
}

// checkSkew reads the publish time of the newest message events.bus holds and, right after it,
// Dispatch's clock, and refuses to start while they are more than half the margin apart: either
// the two clocks disagree that much or the writer has stored nothing that recent, and a cut is
// then no longer the time it names on Dispatch's clock. It answers Dispatch's clock, the copy's
// start.
func (h *history) checkSkew(ctx context.Context, db *dispatchDB) (time.Time, error) {
	rows, err := queryRows[struct{ Newest string }](ctx, h.door, "SELECT toString(toUnixTimestamp64Nano(max(published_at))) AS newest FROM events.bus FORMAT JSONEachRow")
	if err != nil || len(rows) != 1 {
		return time.Time{}, fmt.Errorf("read the newest stored message: %d rows, %w", len(rows), err)
	}
	newest, err := nanoseconds(rows[0].Newest)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the newest stored message: %w", err)
	}
	now, err := dispatchRead(ctx, db, func(rows pgx.Rows) (time.Time, error) { return pgx.CollectExactlyOneRow(rows, pgx.RowTo[time.Time]) },
		"SELECT clock_timestamp()")
	if err != nil {
		return time.Time{}, fmt.Errorf("read Dispatch's clock: %w", err)
	}
	now = now.UTC()
	skew := now.Sub(newest)
	slog.Info("history clocks", "dispatch_now", now.Format(time.RFC3339Nano), "newest_published", newest.Format(time.RFC3339Nano), "skew", skew)
	if skew.Abs() > cutMargin/2 {
		return time.Time{}, fmt.Errorf("the newest message events.bus holds was published at %s and Dispatch's clock reads %s, %s apart, more than half the %s margin: "+
			"the stream's clock and Dispatch's disagree, or the writer has stored nothing lately, so the copy refuses to start",
			newest.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), skew.Abs(), cutMargin)
	}
	return now, nil
}

// observationCuts answers legion_observations' cut of each project, in two lists, a project's at
// the same place in each. Dispatch writes an observation after the daemon publishes it, from its
// state intake or from its once-a-minute whole read of the daemon's state, and keeps no id of the
// message it came from. So a project's cut is its first good whole read (legion_reads) after its
// oldest stored state message, plus cutMargin: that read wrote every field as the daemon held it,
// and each change after it is on the stored state lane. A project with no such read, or with no
// stored state message, is not in the lists, and its cut is the copy's start. A state message's
// project is its payload's, read for each lane's oldest message alone, so the scan reads the
// lane's subjects and publish times only.
func (h *history) observationCuts(ctx context.Context, db *dispatchDB) ([]string, []time.Time, error) {
	lanes, err := queryRows[struct{ Subject, Oldest string }](ctx, h.door,
		"SELECT subject, toString(toUnixTimestamp64Nano(min(published_at))) AS oldest FROM events.bus WHERE "+stateLane+" GROUP BY subject FORMAT JSONEachRow")
	if err != nil {
		return nil, nil, fmt.Errorf("read the oldest stored message of each state lane: %w", err)
	}
	if len(lanes) == 0 {
		return nil, nil, errors.New("events.bus holds no state message")
	}
	var oldest []string
	for _, lane := range lanes {
		oldest = append(oldest, "("+clickHouseString(lane.Subject)+", "+lane.Oldest+")")
	}
	named, err := queryRows[struct{ Subject, Project, Oldest string }](ctx, h.door,
		"SELECT subject, JSONExtractString(JSONExtractString(raw, 'payload'), 'project') AS project, toString(toUnixTimestamp64Nano(published_at)) AS oldest "+
			"FROM events.bus WHERE (subject, toUnixTimestamp64Nano(published_at)) IN ("+strings.Join(oldest, ", ")+") LIMIT 1 BY subject FORMAT JSONEachRow")
	if err != nil {
		return nil, nil, fmt.Errorf("read the project of each state lane's oldest message: %w", err)
	}
	first := map[string]time.Time{}
	for _, lane := range named {
		published, err := nanoseconds(lane.Oldest)
		if err != nil {
			return nil, nil, fmt.Errorf("read the oldest stored message of %s: %w", lane.Subject, err)
		}
		if lane.Project == "" {
			slog.Warn("the oldest stored state message of a lane names no project; that lane cuts nothing", "subject", lane.Subject)
			continue
		}
		if held, ok := first[lane.Project]; !ok || published.Before(held) {
			first[lane.Project] = published
		}
	}
	var projects []string
	var oldestTimes []time.Time
	for project, published := range first {
		projects, oldestTimes = append(projects, project), append(oldestTimes, published)
	}
	type read struct {
		Project string
		At      *time.Time
	}
	reads, err := dispatchRead(ctx, db, func(rows pgx.Rows) ([]read, error) { return pgx.CollectRows(rows, pgx.RowToStructByPos[read]) },
		`SELECT s.project, (SELECT min(r.read_at) FROM legion_reads r WHERE r.project = s.project AND r.ok AND r.read_at > s.oldest)
		FROM unnest($1::text[], $2::timestamptz[]) AS s(project, oldest)`, projects, oldestTimes)
	if err != nil {
		return nil, nil, fmt.Errorf("read each project's first good whole read: %w", err)
	}
	var cutProjects []string
	var cuts []time.Time
	for _, read := range reads {
		if read.At == nil {
			slog.Info("history observation cut", "project", read.Project, "oldest_state_message", first[read.Project].Format(time.RFC3339Nano), "cut", "the copy's start: no good whole read after it")
			continue
		}
		cut := microsecondAfter(read.At.UTC().Add(cutMargin))
		cutProjects, cuts = append(cutProjects, read.Project), append(cuts, cut)
		slog.Info("history observation cut", "project", read.Project, "oldest_state_message", first[read.Project].Format(time.RFC3339Nano),
			"first_good_read", read.At.UTC().Format(time.RFC3339Nano), "cut", cut.Format(time.RFC3339Nano))
	}
	return cutProjects, cuts, nil
}

// checkGrants runs each table's page with a page of no rows before anything is copied: Postgres
// checks a statement's privileges on every table it reads when the statement starts, so a login
// that cannot read one is refused here, naming each table, rather than part-way through the copy.
func (h *history) checkGrants(ctx context.Context, db *dispatchDB, user string, tables []historyTable, bound map[string]any) error {
	var denied []string
	for _, table := range tables {
		_, err := h.readPage(ctx, db, table, table.start, bound, 0)
		if err != nil && db.closed() {
			_, err = h.readPage(ctx, db, table, table.start, bound, 0)
		}
		var refused *pgconn.PgError
		if errors.As(err, &refused) && refused.Code == "42501" {
			denied = append(denied, strings.TrimPrefix(refused.Message, "permission denied for table "))
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", table.name, err)
		}
	}
	if len(denied) > 0 {
		return deniedRefusal(user, denied)
	}
	return nil
}

// refuseDenied answers a read the login was refused as checkGrants refuses one, and any other
// error as it is.
func refuseDenied(user string, err error) error {
	var refused *pgconn.PgError
	if errors.As(err, &refused) && refused.Code == "42501" {
		return deniedRefusal(user, []string{strings.TrimPrefix(refused.Message, "permission denied for table ")})
	}
	return err
}

// deniedRefusal names the tables the login cannot read and asks for the reader role, which grants
// each table's columns the reader may read, rather than a grant of a whole table, which could hold
// a column the reader is not to read.
func deniedRefusal(user string, tables []string) error {
	return fmt.Errorf("the Dispatch login %s cannot read %s, which the copy reads, so it refuses to start: ask for the reader role",
		user, strings.Join(tables, ", "))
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

// dispatchRead runs sql and hands its rows to collect, and runs both again on a new session when
// the server ended the session they ran on.
func dispatchRead[T any](ctx context.Context, d *dispatchDB, collect func(pgx.Rows) (T, error), sql string, args ...any) (T, error) {
	read := func() (T, error) {
		rows, err := d.query(ctx, sql, args...)
		if err != nil {
			var none T
			return none, err
		}
		return collect(rows)
	}
	value, err := read()
	if err != nil && d.closed() {
		value, err = read()
	}
	return value, err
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
// stored where the table resumes, a page at a time, each page's rows in key order. The highest
// stored key is therefore the end of what is stored, and a page read again after the session ended
// starts after the last key read.
func (h *history) copyTable(ctx context.Context, db *dispatchDB, table historyTable, bound map[string]any) error {
	after := table.start
	if table.resume {
		var err error
		if after, err = h.lastStored(ctx, table); err != nil {
			return err
		}
	}
	resumed := after
	copied, skipped := 0, 0
	for {
		page, err := h.readPage(ctx, db, table, after, bound, h.pageRows)
		if err != nil && db.closed() {
			page, err = h.readPage(ctx, db, table, after, bound, h.pageRows)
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
	slog.Info("history copied a table", "table", table.name, "resumed_after", resumed, "rows_copied", copied, "rows_skipped", skipped)
	return nil
}

// microsecondAfter is t rounded up to the microsecond, which keeps every row Postgres, with its
// microseconds, wrote before t.
func microsecondAfter(t time.Time) time.Time {
	before := t.Truncate(time.Microsecond)
	if before.Before(t) {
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

// readPage reads at most rows rows of table after the key after, binding each of the table's args
// by its name from bound. A name bound lacks stops the read: no cut is ever read as time zero.
func (h *history) readPage(ctx context.Context, db *dispatchDB, table historyTable, after string, bound map[string]any, rows int) (historyRead, error) {
	var page historyRead
	args := pgx.StrictNamedArgs{"after": after, "rows": rows}
	for _, name := range table.args {
		value, ok := bound[name]
		if !ok {
			return page, fmt.Errorf("%s's page binds %s, which this run has not set", table.name, name)
		}
		args[name] = value
	}
	read, err := db.query(ctx, table.page, args)
	if err != nil {
		return page, err
	}
	defer read.Close()
	for read.Next() {
		var line *string
		if err := read.Scan(&page.last, &line); err != nil {
			return page, err
		}
		page.read++
		if line != nil {
			page.lines = append(page.lines, *line)
		}
	}
	return page, read.Err()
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
