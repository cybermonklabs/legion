package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// `event-store history` copies, once, the rows Dispatch's Postgres wrote before the bus began
// carrying their writes into events.dispatch_history_by_issue, each row as its JSON beside its
// table and id. A table's cut is the publish time of the oldest message events.bus holds on the
// subjects that carry the table's writes, plus a clock margin (history_cuts.go); legion_observations,
// which Dispatch writes after the daemon publishes, is cut per project instead
// (history_observations.go). A row written before its cut is copied: a row is written before its
// message is published, so a row whose message the stream no longer held when the writer started
// is written before the cut and never lost. A row both the copy and the bus hold is read once, from
// the bus, matched by the id each copied row carries. What each table's read copies is
// history_tables.go's. It reads the front door's history route only, as the ClickHouse login that
// route names, and keeps no state of its own: a restart reads, for each table, the highest id it
// stored and goes on after it.

// historyTarget is ordered by issue first, so one issue's timeline reads its history rows alone.
const historyTarget = "events.dispatch_history_by_issue"

const historyInsert = "INSERT INTO " + historyTarget + " (source_table, source_id, at, project, issue_key, row) FORMAT JSONEachRow"

const (
	// historyPageRows is the most rows one Postgres read answers. A read of five of the tables walks
	// the table's primary key from the last row read, so it stays well inside the read-only login's
	// statement timeout however many rows lie after the cut. workflow_nodes is read in the byte order
	// of kind/id, the order ClickHouse compares its stored source_id in, which its primary key does
	// not hold, and pull_request_heads and delivery_pull_requests in the byte order of repo#number,
	// which neither primary key holds, so each of their reads scans and sorts the whole table.
	historyPageRows = 5000
	// historyRequestBytes is the most body bytes one insert carries: far below the front door's body
	// limit, and an insert of that size uses a small part of the history profile's fixed memory and
	// run time, which the copy cannot raise.
	historyRequestBytes = 16 << 20
)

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

// nodeTable is whether table is one of the step, run and plan tables, which Dispatch's
// announcements of its builds cut (historyBuilds) rather than a stored message.
func nodeTable(table historyTable) bool { return slices.Contains(table.args, serverStartedCut) }

// windowTables are the tables a windows run copies: the step, run and plan tables, each read whole
// rather than resumed, since a window's rows lie below the keys the one-time copy stored and a key
// the store already holds collapses.
func windowTables(tables []historyTable) []historyTable {
	var windows []historyTable
	for _, table := range tables {
		if !nodeTable(table) {
			continue
		}
		table.resume = false
		windows = append(windows, table)
	}
	return windows
}

// leaveNodeTables are tables without the step, run and plan tables, which a run leaves while they
// have no cut, and the names of those it left.
func leaveNodeTables(tables []historyTable) ([]historyTable, []string) {
	var kept []historyTable
	var left []string
	for _, table := range tables {
		if nodeTable(table) {
			left = append(left, table.name)
			continue
		}
		kept = append(kept, table)
	}
	return kept, left
}

func newHistory(doorURL, tokenFile string) *history {
	return &history{
		door:     historyDoor{url: doorURL, tokenFile: tokenFile, client: &http.Client{Timeout: 330 * time.Second}},
		pageRows: historyPageRows,
		maxBytes: historyRequestBytes,
	}
}

// historyFromEnv is the copy the environment names, and the Dispatch database it reads.
func historyFromEnv() (*history, string, error) {
	databaseURL, doorURL, tokenFile := os.Getenv("DISPATCH_DATABASE_URL"), os.Getenv("HISTORY_URL"), os.Getenv("HISTORY_TOKEN_FILE")
	if databaseURL == "" || doorURL == "" || tokenFile == "" {
		return nil, "", errors.New("DISPATCH_DATABASE_URL, HISTORY_URL and HISTORY_TOKEN_FILE are required")
	}
	return newHistory(doorURL, tokenFile), databaseURL, nil
}

// runHistory is `event-store history`, the copy of everything written before each table's cut.
func runHistory(ctx context.Context) error {
	h, databaseURL, err := historyFromEnv()
	if err != nil {
		return err
	}
	return h.run(ctx, databaseURL)
}

// runHistoryWindows is `event-store history windows`, which copies the rows of the rollback
// windows alone. A deployment runs it daily beside the one-time copy: a rollback below the release
// that publishes step.recorded and plan.recorded writes the step, run and plan tables with no event
// for its whole length, and a run that finds no window has nothing to copy.
func runHistoryWindows(ctx context.Context) error {
	h, databaseURL, err := historyFromEnv()
	if err != nil {
		return err
	}
	return h.runWindows(ctx, databaseURL, false)
}

// runHistoryWindowsDryRun is `event-store history windows --dry-run`, which prints each kind's
// window count on standard output and copies nothing.
func runHistoryWindowsDryRun(ctx context.Context) error {
	h, databaseURL, err := historyFromEnv()
	if err != nil {
		return err
	}
	return h.runWindows(ctx, databaseURL, true)
}

// historyStart is what both runs read before anything else: the open Dispatch connection, its
// login, the names a page binds so far (the cuts and the copy's start), and why the step, run and
// plan tables have no cut yet from the stream's side, empty when nothing of theirs is missing.
type historyStart struct {
	db      *dispatchDB
	user    string
	bound   map[string]any
	waiting string
}

// start reads the cuts, refusing to start while a source of one holds no message; connects to
// Dispatch's database; and refuses while the stream's clock and Dispatch's disagree by more than
// half the margin. The caller closes the connection.
func (h *history) start(ctx context.Context, databaseURL string) (historyStart, error) {
	bound, waiting, err := h.cuts(ctx)
	if err != nil {
		return historyStart{}, err
	}
	config, err := pgx.ParseConfig(databaseURL)
	if err != nil {
		return historyStart{}, fmt.Errorf("parse DISPATCH_DATABASE_URL: %w", err)
	}
	config.RuntimeParams["application_name"] = "event-store-history"
	// Each row's JSON writes its timestamps in the session's zone.
	config.RuntimeParams["timezone"] = "UTC"
	db, err := connectDispatch(ctx, config)
	if err != nil {
		return historyStart{}, err
	}
	started := historyStart{db: db, user: config.User, bound: bound}
	if len(waiting) > 0 {
		started.waiting = "events.bus holds no " + strings.Join(waiting, "; no ")
	}
	if bound[copyStartCut], err = h.checkSkew(ctx, db); err != nil {
		_ = db.conn.Close(context.Background())
		return historyStart{}, err
	}
	return started, nil
}

// builds answers the step, run and plan tables' cut and the windows a rollback opens in it, or why
// those tables have no cut yet.
func (h *history) builds(ctx context.Context, started historyStart) (buildWindows, string, error) {
	if started.waiting != "" {
		return buildWindows{}, started.waiting, nil
	}
	builds, why, err := h.historyBuilds(ctx, started.db, started.bound[copyStartCut].(time.Time))
	return builds, why, refuseDenied(started.user, err)
}

// copyTables refuses while the login cannot read one of tables, then copies each.
func (h *history) copyTables(ctx context.Context, started historyStart, tables []historyTable) error {
	if err := h.checkGrants(ctx, started.db, started.user, tables, started.bound); err != nil {
		return err
	}
	for _, table := range tables {
		if err := h.copyTable(ctx, started.db, table, started.bound); err != nil {
			return fmt.Errorf("copy %s: %w", table.name, err)
		}
	}
	return nil
}

// run is the one-time copy. After start, it reads each project's observation cut and the whole
// reads' marks, then the step, run and plan tables' cut, and copies every table through one
// Postgres connection, refusing first while its Dispatch login cannot read a table it copies from.
// While the step, run and plan tables have no cut (no stored step.recorded or plan.recorded, no
// build whose emits lists both, or no stored announcement of one), it copies every other table,
// leaves those for a later run, names the tables it left and why, and exits 0.
func (h *history) run(ctx context.Context, databaseURL string) error {
	started, err := h.start(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = started.db.conn.Close(context.Background()) }()
	projects, cuts, err := h.observationCuts(ctx, started.db)
	if err != nil {
		return refuseDenied(started.user, err)
	}
	started.bound[observationProjects], started.bound[observationCutTimes] = projects, cuts
	marks, err := walkWholeReads(ctx, started.db, wholeReadPageRows)
	if err != nil {
		return refuseDenied(started.user, err)
	}
	maps.Copy(started.bound, marks)
	builds, why, err := h.builds(ctx, started)
	if err != nil {
		return err
	}
	tables, err := historyTables(ctx, started.db)
	if err != nil {
		return refuseDenied(started.user, err)
	}
	if why != "" {
		var left []string
		tables, left = leaveNodeTables(tables)
		slog.Info("history left the step, run and plan tables for a later run", "tables", strings.Join(left, ","), "why", why)
	} else {
		maps.Copy(started.bound, builds.bind())
	}
	return h.copyTables(ctx, started, tables)
}

// runWindows is the windows run: after start, it reads the step, run and plan tables' cut and the
// windows a rollback opens in it, logs each kind's window count, and copies those tables' rows
// inside the windows alone; it copies nothing where there is no window. With dryRun it prints each
// kind's window count on standard output and copies nothing.
func (h *history) runWindows(ctx context.Context, databaseURL string, dryRun bool) error {
	started, err := h.start(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer func() { _ = started.db.conn.Close(context.Background()) }()
	builds, why, err := h.builds(ctx, started)
	if err != nil {
		return err
	}
	if why != "" {
		slog.Info("history rollback windows alone: the step, run and plan tables have no cut yet", "why", why)
	}
	slog.Info("history rollback windows alone", "kind", eventsKind, "windows", len(builds.opens))
	if dryRun {
		fmt.Printf("%s\t%d\n", eventsKind, len(builds.opens))
		return nil
	}
	if len(builds.opens) == 0 {
		return nil
	}
	// The build cut is bound at time zero on purpose: every row before the cut is the one-time
	// copy's, so this run takes a row only inside a window.
	builds.cut = time.Time{}
	tables, err := historyTables(ctx, started.db)
	if err != nil {
		return refuseDenied(started.user, err)
	}
	maps.Copy(started.bound, builds.bind())
	return h.copyTables(ctx, started, windowTables(tables))
}

// checkGrants runs each table's page with a page of no rows before anything is copied: Postgres
// checks a statement's privileges on every table it reads when the statement starts, so a login
// that cannot read one is refused here, naming each table, rather than part-way through the copy.
func (h *history) checkGrants(ctx context.Context, db *dispatchDB, user string, tables []historyTable, bound map[string]any) error {
	var denied []string
	for _, table := range tables {
		_, err := h.readPage(ctx, db, table, table.start, bound, 0)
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

// lastStored is the key of the last row of table the store holds, or the table's start. For the
// step, run and plan tables it counts only the rows written before before, the build cut: a windows
// run stores a rollback window's rows under the same table names, and their keys lie above nearly
// every row before the cut, so a resume from them would skip those rows for good. The cut is
// floored to the millisecond the stored write time keeps, so a window row of the cut's own
// millisecond is not counted; a row before the cut left out only makes the copy resume earlier, and
// the rows it reads again collapse on their keys.
func (h *history) lastStored(ctx context.Context, table historyTable, before time.Time) (string, error) {
	highest := "max(source_id)"
	if table.numeric {
		highest = "toString(max(toUInt64OrZero(source_id)))"
	}
	written := ""
	if !before.IsZero() {
		written = " AND at < toDateTime64('" + before.UTC().Truncate(time.Millisecond).Format("2006-01-02 15:04:05.000") + "', 3, 'UTC')"
	}
	body, err := h.door.query(ctx, "SELECT "+highest+" AS last FROM "+historyTarget+" WHERE source_table = '"+table.name+"'"+written+" FORMAT JSONEachRow")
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
// stored key is therefore the end of what is stored.
func (h *history) copyTable(ctx context.Context, db *dispatchDB, table historyTable, bound map[string]any) error {
	after := table.start
	if table.resume {
		var before time.Time
		if nodeTable(table) {
			cut, bound := bound[serverStartedCut].(time.Time)
			if !bound {
				return fmt.Errorf("resume %s: no build cut is bound", table.name)
			}
			before = cut
		}
		var err error
		if after, err = h.lastStored(ctx, table, before); err != nil {
			return err
		}
	}
	resumed := after
	copied, skipped := 0, 0
	for {
		page, err := h.readPage(ctx, db, table, after, bound, h.pageRows)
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
// by its name from bound, through dispatchRead, so a page whose session the server ended is read
// again from the same key. A name bound lacks stops the read, so an unset cut is never read as time
// zero; the windows run alone binds the build cut at time zero, on purpose, so only its windows'
// rows fall before a cut. A row the page refuses to copy stops it too, naming the row and why.
func (h *history) readPage(ctx context.Context, db *dispatchDB, table historyTable, after string, bound map[string]any, rows int) (historyRead, error) {
	args := pgx.StrictNamedArgs{"after": after, "rows": rows}
	for _, name := range table.args {
		value, ok := bound[name]
		if !ok {
			return historyRead{}, fmt.Errorf("%s's page binds %s, which this run has not set", table.name, name)
		}
		args[name] = value
	}
	return dispatchRead(ctx, db, func(read pgx.Rows) (historyRead, error) {
		defer read.Close()
		var page historyRead
		for read.Next() {
			var line, refusal *string
			if err := read.Scan(&page.last, &line, &refusal); err != nil {
				return page, err
			}
			if refusal != nil {
				return page, fmt.Errorf("%s %s cannot be copied: %s", table.name, page.last, *refusal)
			}
			page.read++
			if line != nil {
				page.lines = append(page.lines, *line)
			}
		}
		return page, read.Err()
	}, table.page, args)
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
