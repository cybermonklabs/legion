//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// identifierGuardWindow is the table guard (identifierTableGuard) of one request whose case
// compares storage through reads of its own, not through captureEffectSnapshot: before the
// request, the fingerprint of every table of the stack's schema public but the tables the case
// compares.
type identifierGuardWindow struct {
	pool     *pgxpool.Pool
	compared map[string]struct{}
	before   identifierEffectSnapshot
}

// beginTableGuard opens the guard's window just before a request, after the case's own seeding:
// compared names the tables the case reads and compares for that request, and every other table
// must stay as it is until endTableGuard.
func beginTableGuard(t testing.TB, pool *pgxpool.Pool, compared ...string) *identifierGuardWindow {
	t.Helper()
	w := &identifierGuardWindow{pool: pool, compared: map[string]struct{}{}}
	for _, table := range compared {
		w.compared[table] = struct{}{}
	}
	w.before = w.fingerprint(t)
	return w
}

// endTableGuard closes the window just after the request and fails t naming each table outside
// the compared set that the request, or any background work, changed in between.
func (w *identifierGuardWindow) endTableGuard(t testing.TB, label string) {
	t.Helper()
	for _, finding := range identifierTableGuard(w.before, w.fingerprint(t)) {
		t.Errorf("%s: %s", label, finding)
	}
}

func (w *identifierGuardWindow) fingerprint(t testing.TB) identifierEffectSnapshot {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	at := time.Now()
	unlisted, err := readUnlistedTableFingerprints(context.Background(), w.pool, w.compared)
	if err != nil {
		t.Fatalf("table guard: %v", err)
	}
	return identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted, At: at}
}

// identifierDeclaredTables is the set the core snapshots for a built request: the default tables
// and the request's own (identifierBuiltRequest.ExtraTables).
func identifierDeclaredTables(req identifierBuiltRequest) []string {
	return append(slices.Clone(defaultSnapshotTables), req.ExtraTables...)
}

// identifierR4Window is one R4 request's window: a row snapshot of every table of the stack's schema
// public before the request. Its end is the request's delta, every row inserted, updated or
// deleted between the window's two snapshots in any table, which the case compares on the
// request's observed answer (identifierObservedAnswer.RequestEffects) under its W-to-B and B-to-H
// comparisons, with the effect bindings every request delta takes (compareIdentifierRequestEffects).
// No table is left out, and no whole table is compared across stacks: only the rows the window
// changed. The tables the rulings hold to their own side alone are judged there and leave the
// delta once they pass (identifierJudgeR4Window), for which the window keeps the event_horizon
// image and the count of credentials presented to its database as it opened.
type identifierR4Window struct {
	pool        *pgxpool.Pool
	label       string
	before      identifierEffectSnapshot
	horizon     *identifierTableImage
	presentedAt int
}

// beginR4Window opens a request's window on the database at pool just before the request, after
// the case's own seeding.
func beginR4Window(t *testing.T, pool *pgxpool.Pool, label string) *identifierR4Window {
	t.Helper()
	w := &identifierR4Window{pool: pool, label: label}
	w.before = w.snapshot(t)
	horizon, err := identifierWindowHorizonImage(pool.Config().ConnString(), w.before)
	if err != nil {
		t.Fatalf("%s R4 window event_horizon image: %v", label, err)
	}
	w.horizon, w.presentedAt = horizon, identifierPresentedCount(pool.Config().ConnString())
	return w
}

// r4WindowSettleBound is how long a window's end waits for the request's own rows to settle. The
// coverage counts loop folds its delta rows every 10 s (embedqueue.RunCounts).
const r4WindowSettleBound = r4PreparedWait

// end closes the window once every row the window wrote that a worker carries on has reached the
// state it settles in (r4SettleRules), save the effects the stack holds on purpose as the window
// ends (r4HoldEffects), whose held state is what is compared. It answers the window's delta: each
// table that holds a row the window inserted, updated or deleted, and no other, so a table one
// side's schema lacks is no difference unless a row of it changed, less each table whose rows its
// side alone answers for and whose judgment passed (identifierJudgeR4Window); a judgment that fails
// fails the case. A row that does not settle within r4WindowSettleBound fails the case, named by
// its table and a digest of its key. Every row a window's comparison or single-build oracle
// (identifierOwnWriteProblems) reads passes through here.
func (w *identifierR4Window) end(t *testing.T) *identifierRequestEffectDelta {
	t.Helper()
	deadline := time.Now().Add(r4WindowSettleBound)
	for {
		after := w.snapshot(t)
		delta, err := identifierRequestEffectsDelta(w.before, after)
		if err != nil {
			t.Fatalf("%s R4 window delta: %v", w.label, err)
		}
		for table, rows := range delta.Tables {
			if len(rows) == 0 {
				delete(delta.Tables, table)
			}
		}
		waits := r4UnsettledRows(delta, after, r4HeldOf(w.pool))
		if len(waits) == 0 {
			database := w.pool.Config().ConnString()
			violations, drop := identifierJudgeR4Window(database, w.before, after, w.horizon, identifierPresentedSince(database, w.presentedAt), time.Now())
			for _, violation := range violations {
				t.Errorf("%s R4 window: %s", w.label, violation)
			}
			for _, table := range drop {
				delete(delta.Tables, table)
			}
			return delta
		}
		r4PreparedPoll(t, w.label+" R4 window's own rows settling", time.Until(deadline), func() (string, bool) {
			var unsettled []string
			for _, wait := range waits {
				if !wait.settled(t, w.pool) {
					unsettled = append(unsettled, wait.name)
				}
			}
			return strings.Join(unsettled, ", "), len(unsettled) == 0
		})
	}
}

func (w *identifierR4Window) snapshot(t *testing.T) identifierEffectSnapshot {
	t.Helper()
	identifierInventoryPhase(t, "snapshot")
	snap, err := captureSchemaRows(context.Background(), w.pool)
	if err != nil {
		t.Fatalf("%s R4 window snapshot: %v", w.label, err)
	}
	return snap
}

// r4Held names the asynchronous request effects a case holds on purpose on a stack, which a
// window's end then does not wait for.
type r4Held uint8

const (
	// r4HeldPublication: the outbox does not publish (no NATS for the process).
	r4HeldPublication r4Held = 1 << iota
	// r4HeldDeliveries: the listener's answers are shaped, cut or absent, so attempts stay as the
	// case left them.
	r4HeldDeliveries
)

var (
	r4HoldsMu sync.Mutex
	r4Holds   = map[*pgxpool.Pool]map[r4Held]int{}
)

// r4HoldEffects records that the case holds held on the stack whose database is at pool, until
// release.
func r4HoldEffects(pool *pgxpool.Pool, held r4Held) (release func()) {
	r4HoldsMu.Lock()
	defer r4HoldsMu.Unlock()
	if r4Holds[pool] == nil {
		r4Holds[pool] = map[r4Held]int{}
	}
	r4Holds[pool][held]++
	var once sync.Once
	return func() {
		once.Do(func() {
			r4HoldsMu.Lock()
			defer r4HoldsMu.Unlock()
			r4Holds[pool][held]--
		})
	}
}

func r4HeldOf(pool *pgxpool.Pool) r4Held {
	r4HoldsMu.Lock()
	defer r4HoldsMu.Unlock()
	var held r4Held
	for kind, count := range r4Holds[pool] {
		if count > 0 {
			held |= kind
		}
	}
	return held
}

// r4SettleRule is how a row a worker carries on settles: unsettled reads the row as the window
// left it, and settled is the SQL condition, on that row as it stands, of its settled state; a row
// the worker deletes as it settles it (gone) settles once it is gone.
type r4SettleRule struct {
	held      r4Held
	unsettled func(row map[string]any) bool
	settled   string
	gone      bool
}

// r4SettleRules are the request effects a worker carries on after the request answers: the
// outbox's publication of an event (a pending event, or one backing off to a later attempt, is not
// in flight, as for the core's settle), a delivery attempt's end, the search queue's indexing and
// the coverage counts' fold.
var r4SettleRules = map[string]r4SettleRule{
	"events": {held: r4HeldPublication, settled: "published_at is not null or (payload->>'pending') = 'true' or next_attempt_at > now()",
		unsettled: func(row map[string]any) bool {
			published, has := row["published_at"]
			payload, _ := row["payload"].(map[string]any)
			return has && published == nil && payload["pending"] != true
		}},
	"message_deliveries":     {held: r4HeldDeliveries, settled: "state <> 'pending'", unsettled: r4DeliveryPending},
	"comment_deliveries":     {held: r4HeldDeliveries, settled: "state <> 'pending'", unsettled: r4DeliveryPending},
	"search_items_queue":     {gone: true},
	"search_coverage_deltas": {gone: true},
}

func r4DeliveryPending(row map[string]any) bool { return row["state"] == "pending" }

// r4SettleWait is one row a window's end waits for, named by its table and a digest of its key.
type r4SettleWait struct {
	name   string
	query  string
	values []any
}

func (wait r4SettleWait) settled(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	var settled bool
	if err := pool.QueryRow(context.Background(), wait.query, wait.values...).Scan(&settled); err != nil {
		t.Fatalf("read whether %s settled: %v", wait.name, err)
	}
	return settled
}

// r4UnsettledRows is each row of delta, as after holds it, that a worker has yet to carry on, of
// an effect the stack does not hold.
func r4UnsettledRows(delta *identifierRequestEffectDelta, after identifierEffectSnapshot, held r4Held) []r4SettleWait {
	var waits []r4SettleWait
	for _, table := range slices.Sorted(maps.Keys(delta.Tables)) {
		rule, ok := r4SettleRules[table]
		pk := after.Rows[table].PrimaryKey
		if !ok || held&rule.held != 0 || len(pk) == 0 {
			continue
		}
		for _, row := range delta.Tables[table] {
			image, _ := row.Columns["after"].(map[string]any)
			if image == nil || (!rule.gone && !rule.unsettled(image)) {
				continue
			}
			var where []string
			var values []any
			for _, column := range pk {
				text, ok := identifierLeafText(image[column])
				if !ok {
					continue
				}
				values = append(values, text)
				where = append(where, fmt.Sprintf("%s::text = $%d", pgx.Identifier{column}.Sanitize(), len(values)))
			}
			from := pgx.Identifier{"public", table}.Sanitize() + " where " + strings.Join(where, " and ")
			query := "select not exists (select 1 from " + from + ")"
			if !rule.gone {
				query = "select coalesce((select " + rule.settled + " from " + from + "), true)"
			}
			waits = append(waits, r4SettleWait{name: fmt.Sprintf("%s row #%s", table, sha256HexString(row.Key)[:12]), query: query, values: values})
		}
	}
	return waits
}

// r4ObserveWindow puts a window's delta on the observed answer name of obs, which the case's
// comparison then compares with the other side's. A request whose case keeps no answer of its own
// gets an answer named window:<name> that holds the delta alone.
func r4ObserveWindow(obs *r4Observation, name string, delta *identifierRequestEffectDelta) {
	if obs.Answers == nil {
		obs.Answers = map[string]identifierObservedAnswer{}
	}
	answer, ok := obs.Answers[name]
	if !ok {
		name = "window:" + name
		answer = identifierObservedAnswer{Window: delta.Window}
	}
	answer.RequestEffects = delta
	obs.Answers[name] = answer
}

// captureSchemaRows is a row snapshot of every table of pool's schema public in two statements: the
// catalog's list of the tables with their primary keys, and one statement that reads every row of
// them. A partitioned table's rows are its partitions', each a table of its own.
func captureSchemaRows(ctx context.Context, pool *pgxpool.Pool) (identifierEffectSnapshot, error) {
	snap := identifierEffectSnapshot{
		Tables: map[string]string{},
		Counts: map[string]int{},
		Probes: map[string]int64{},
		Rows:   map[string]identifierSnapshotTable{},
		At:     time.Now(),
	}
	listed, err := pool.Query(ctx, `
		SELECT c.relname, coalesce((
			SELECT array_agg(a.attname::text ORDER BY array_position(i.indkey, a.attnum))
			FROM pg_index i JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
			WHERE i.indrelid = c.oid AND i.indisprimary), '{}')
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'r' ORDER BY c.relname`)
	if err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("list the tables of schema public: %w", err)
	}
	type table struct {
		name string
		pk   []string
	}
	tables, err := pgx.CollectRows(listed, func(row pgx.CollectableRow) (table, error) {
		var tbl table
		err := row.Scan(&tbl.name, &tbl.pk)
		return tbl, err
	})
	if err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("list the tables of schema public: %w", err)
	}
	if len(tables) == 0 {
		return snap, nil
	}
	var query strings.Builder
	for i, tbl := range tables {
		snap.Rows[tbl.name] = identifierSnapshotTable{PrimaryKey: tbl.pk, Rows: map[string]map[string]json.RawMessage{}}
		if i > 0 {
			query.WriteString("\nUNION ALL ")
		}
		fmt.Fprintf(&query, `SELECT %d, row_to_json(r)::text FROM %s r`, i, pgx.Identifier{"public", tbl.name}.Sanitize())
	}
	rows, err := pool.Query(ctx, query.String())
	if err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("read the rows of schema public: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var at int
		var line string
		if err := rows.Scan(&at, &line); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("scan a row of schema public: %w", err)
		}
		tbl := tables[at]
		var cols map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &cols); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("decode a row of %s: %w", tbl.name, err)
		}
		key, err := identifierSnapshotRowKey(tbl.pk, cols)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("key a row of %s: %w", tbl.name, err)
		}
		snap.Rows[tbl.name].Rows[key] = cols
		snap.Counts[tbl.name]++
	}
	if err := rows.Err(); err != nil {
		return identifierEffectSnapshot{}, fmt.Errorf("read the rows of schema public: %w", err)
	}
	return snap, nil
}

// identifierRouteWordRe is a path segment that names a route, not a resource: `v1`, `issues`,
// `status-change`.
var identifierRouteWordRe = regexp.MustCompile(`^(v[0-9]+|[a-z]+(-[a-z]+)*)$`)

// identifierColumnDefaultRe is a column default that is a constant: a quoted literal with its cast,
// a number or a boolean. A default that calls a function (now(), nextval, gen_random_uuid) is no
// constant: its value is a time the clock rule judges or an id the answer must name.
var identifierColumnDefaultRe = regexp.MustCompile(`^(?:'((?:[^']|'')*)'::[a-z][a-z0-9 _"]*(?:\[\])?|(-?[0-9]+(?:\.[0-9]+)?)|(true|false))$`)

// readColumnDefaults answers, by table and column of schema public, the text of each constant
// column default, as identifierLeafText writes the value it gives.
func readColumnDefaults(ctx context.Context, pool *pgxpool.Pool) (map[string]map[string]string, error) {
	rows, err := pool.Query(ctx, `SELECT table_name::text, column_name::text, column_default FROM information_schema.columns
		WHERE table_schema = 'public' AND column_default IS NOT NULL`)
	if err != nil {
		return nil, fmt.Errorf("read the column defaults of schema public: %w", err)
	}
	defaults := map[string]map[string]string{}
	for rows.Next() {
		var table, column, def string
		if err := rows.Scan(&table, &column, &def); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan a column default: %w", err)
		}
		match := identifierColumnDefaultRe.FindStringSubmatch(def)
		if match == nil {
			continue
		}
		if defaults[table] == nil {
			defaults[table] = map[string]string{}
		}
		defaults[table][column] = strings.ReplaceAll(match[1], "''", "'") + match[2] + match[3]
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the column defaults of schema public: %w", err)
	}
	return defaults, nil
}

// identifierDefaulted answers a column's constant default where a row's stored value of it can be
// the schema's and not the handler's: the default as the stack's own schema holds it
// (readColumnDefaults), of a column the build at commit never writes (identifierBuildWrites).
func identifierDefaulted(t *testing.T, pool *pgxpool.Pool, commit string) func(table, column string) (string, bool) {
	t.Helper()
	defaults, err := readColumnDefaults(context.Background(), pool)
	if err != nil {
		t.Fatal(err)
	}
	return func(table, column string) (string, bool) {
		def, ok := defaults[table][column]
		if !ok || identifierBuildWrites(t, commit, table)[column] {
			return "", false
		}
		return def, true
	}
}

var identifierBuildWritesSeen sync.Map

// identifierBuildWrites is each column of table that the build at commit's own source writes: one
// an INSERT into table names in its column list, or an UPDATE of table, or an INSERT's ON CONFLICT
// DO UPDATE, sets, in any Go or SQL file of packages/envoy/internal/dispatch and
// packages/envoy/cmd/dispatch but tests, migrations' trigger functions among them. A statement
// whose table name and keyword stand on different lines, or a column list built at run time, is not
// read.
func identifierBuildWrites(t *testing.T, commit, table string) map[string]bool {
	t.Helper()
	if seen, ok := identifierBuildWritesSeen.Load(commit + "\x00" + table); ok {
		return seen.(map[string]bool)
	}
	name := `(?:public\.)?"?` + regexp.QuoteMeta(table) + `"?`
	output := identifierBuildGit(t, commit, "grep", "-h", "-i", "-E", "-A40",
		`(insert[[:space:]]+into|update)[[:space:]]+(public\.)?"?`+regexp.QuoteMeta(table)+`"?([^a-z0-9_]|$)`, commit, "--",
		"packages/envoy/internal/dispatch", "packages/envoy/cmd/dispatch", ":(exclude)*_test.go")
	written := map[string]bool{}
	insertRe := regexp.MustCompile(`(?is)insert\s+into\s+` + name + `\s*\(([^)]*)\)`)
	setRe := regexp.MustCompile(`(?is)(?:update\s+` + name + `(?:\s+(?:as\s+)?[a-z_][a-z0-9_]*)?|do\s+update)\s+set\s+(.*?)(?:\bwhere\b|\breturning\b|\bfrom\b|` + "`" + `|;|$)`)
	setColumnRe := regexp.MustCompile(`(?is)(?:^|,)\s*(?:\(([^)]*)\)|"?([a-z_][a-z0-9_]*)"?)\s*=`)
	for _, chunk := range strings.Split(output, "\n--\n") {
		for _, match := range insertRe.FindAllStringSubmatch(chunk, -1) {
			for _, column := range strings.Split(match[1], ",") {
				written[strings.ToLower(strings.Trim(strings.TrimSpace(column), `"`))] = true
			}
		}
		for _, match := range setRe.FindAllStringSubmatch(chunk, -1) {
			for _, set := range setColumnRe.FindAllStringSubmatch(match[1], -1) {
				for _, column := range strings.Split(set[1]+","+set[2], ",") {
					if column = strings.ToLower(strings.Trim(strings.TrimSpace(column), `"`)); column != "" {
						written[column] = true
					}
				}
			}
		}
	}
	identifierBuildWritesSeen.Store(commit+"\x00"+table, written)
	return written
}

// identifierBuildGit runs git on the repository the test runs in, with no configuration of the
// user's or the system's, to read the build at commit's own source. git grep's exit 1, no line
// found, answers nothing.
func identifierBuildGit(t *testing.T, commit string, args ...string) string {
	t.Helper()
	here, err := os.Getwd()
	if err != nil {
		t.Fatalf("read the test's directory: %v", err)
	}
	home := t.TempDir()
	cmd := exec.Command("git", append([]string{"-C", here}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ATTR_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var exit *exec.ExitError
	if errors.As(err, &exit) && args[0] == "grep" && exit.ExitCode() == 1 && stderr.Len() == 0 {
		return ""
	}
	if err != nil {
		t.Fatalf("read build %s's source: git %s: %v: %s", commit, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return string(out)
}

// identifierKeyedLayerTables are the tables the keyed layer writes as it stores an answer under a
// request's Idempotency-Key.
var identifierKeyedLayerTables = []string{"request_keys", "request_key_steps", "message_send_request_keys"}

// identifierMayChange is the one decision of which tables one request's window may change, for a
// window judged on its own (identifierOwnWriteProblems): an accepted request the tables the core
// declares for it (identifierDeclaredTables); a refused one nothing, save the keyed layer's record
// of its own Idempotency-Key where storesRefusal, the existing rule that a form refused before this
// release has its 4xx stored. A newly refused lone-CR form stores nothing: its no-row requirement
// takes in request_keys and its recovery rows.
func identifierMayChange(req identifierBuiltRequest, ans httpAnswer, storesRefusal bool) []string {
	switch {
	case ans.status >= 200 && ans.status <= 299:
		return identifierDeclaredTables(req)
	case storesRefusal && req.IdempotencyKey != "":
		return slices.Clone(identifierKeyedLayerTables)
	}
	return nil
}

// identifierOwnWriteProblems judges the rows one request changed in its window (delta) on a stack no
// other build's window is compared with. Rows change only in may, the tables its caller lets this
// request change (identifierMayChange), and each changed row is the request's own: it holds, at any
// depth, an identifier of the request (a value of its answer, a resource segment of its path or its
// Idempotency-Key). Each value the request wrote, every column of an added row and each changed
// column of an updated one, at any depth of a JSON column, is a value of the request's input (its
// body, query, path, headers and the identities its credential carries) or of its answer (status,
// body and headers), the request's or the answer's exact bytes, a time or UTC day inside the window
// (the clock rule), or, in a row the request added, exactly the column's constant default where
// defaulted answers one (identifierDefaulted): a column the build itself writes, even with a
// constant, is the handler's and not the default. A problem names its table and column and the row
// by a digest of its key, never a value. What the request's own credential wrote, whatever its
// answer (identifierOwnRequestTables: the proof it spent, its token's last use), is held to that
// credential at the window's end (identifierJudgeR4Window) and not judged again here.
func identifierOwnWriteProblems(req identifierBuiltRequest, credential []string, ans httpAnswer, delta *identifierRequestEffectDelta, may []string, defaulted func(table, column string) (string, bool)) []string {
	var problems []string
	target, err := url.Parse(req.Path)
	if err != nil {
		return []string{fmt.Sprintf("parse the request's path: %v", err)}
	}
	input, answered, identifiers := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, segment := range strings.Split(target.EscapedPath(), "/") {
		if unescaped, err := url.PathUnescape(segment); err == nil && unescaped != "" {
			input[unescaped] = true
			if !identifierRouteWordRe.MatchString(unescaped) {
				identifiers[unescaped] = true
			}
		}
	}
	for _, value := range credential {
		input[value] = true
	}
	for _, values := range target.Query() {
		for _, value := range values {
			input[value] = true
		}
	}
	for _, values := range req.Headers {
		for _, value := range values {
			input[value] = true
		}
	}
	if req.IdempotencyKey != "" {
		input[req.IdempotencyKey], identifiers[req.IdempotencyKey] = true, true
	}
	if body, err := decodeStrictJSON([]byte(req.Body)); err == nil {
		identifierLeaves("", body, func(_, leaf string) { input[leaf] = true })
	}
	answered[strconv.Itoa(ans.status)] = true
	for _, values := range ans.header {
		for _, value := range values {
			answered[value] = true
		}
	}
	if body, err := decodeStrictJSON(ans.body); err == nil {
		identifierLeaves("", body, func(member, leaf string) {
			answered[leaf] = true
			if identifierNamesResource(member, leaf) {
				identifiers[leaf] = true
			}
		})
	}
	exactBytes := func(b []byte) bool {
		return bytes.Equal(b, ans.body) || bytes.Equal(b, []byte(req.Body))
	}
	explained := func(def string, hasDef bool, leaf any) bool {
		if raw, ok := leaf.(identifierRawJSONBytes); ok {
			// A stored answer's bytes: equal to the answer's, or JSON whose every value the
			// payload's decoded sibling (identifierEffectPayload) has judged one by one.
			return exactBytes(raw) || json.Valid(raw)
		}
		text, ok := identifierLeafText(leaf)
		if !ok {
			return false
		}
		if input[text] || answered[text] || (hasDef && text == def) {
			return true
		}
		s, isString := leaf.(string)
		if !isString {
			return false
		}
		if s == req.Body || s == string(ans.body) {
			return true
		}
		if b, ok := identifierByteaHex(s); ok {
			return exactBytes(b)
		}
		if identifierUTCDay(s) {
			return s >= delta.Window.Start.UTC().Format(time.DateOnly) && s <= delta.Window.End.UTC().Format(time.DateOnly)
		}
		at, err := time.Parse(time.RFC3339Nano, s)
		return err == nil && delta.Window.contains(at)
	}
	allowed := map[string]bool{}
	for _, table := range may {
		allowed[table] = true
	}
	for _, table := range slices.Sorted(maps.Keys(delta.Tables)) {
		if identifierOwnRequestTables[table] {
			continue
		}
		if !allowed[table] {
			problems = append(problems, fmt.Sprintf("table %s: %d rows changed outside the tables this request may change (status %d)", table, len(delta.Tables[table]), ans.status))
			continue
		}
		for _, row := range delta.Tables[table] {
			rowName := fmt.Sprintf("table %s row #%s (%v)", table, sha256HexString(row.Key)[:12], row.Columns["operation"])
			before, _ := row.Columns["before"].(map[string]any)
			after, _ := row.Columns["after"].(map[string]any)
			own := false
			for _, image := range []map[string]any{before, after} {
				identifierLeaves("", image, func(_, leaf string) { own = own || identifiers[leaf] })
			}
			if !own {
				problems = append(problems, rowName+": holds no identifier of the request or its answer (an extra row, or a row on another resource)")
			}
			for _, column := range slices.Sorted(maps.Keys(after)) {
				if before != nil && jsonEqualExact(before[column], after[column]) {
					continue
				}
				var def string
				hasDef := false
				if before == nil && defaulted != nil {
					def, hasDef = defaulted(table, column)
				}
				identifierWrittenValues(column, after[column], func(path string, leaf any) {
					if !explained(def, hasDef && path == column, leaf) {
						problems = append(problems, fmt.Sprintf("%s column %s: a value (%T) the request did not set", rowName, path, leaf))
					}
				})
			}
		}
	}
	return problems
}

// identifierNamesResource reports whether an answer's value names a resource the request may have
// written: a string that is neither a route word nor a time, or a number under a member that holds
// an id or a sequence.
func identifierNamesResource(member, leaf string) bool {
	if _, err := strconv.ParseInt(leaf, 10, 64); err == nil {
		return member == "id" || member == "seq" || strings.HasSuffix(member, "_id") || strings.HasSuffix(member, "_seq")
	}
	if leaf == "true" || leaf == "false" || identifierRouteWordRe.MatchString(leaf) || identifierUTCDay(leaf) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, leaf)
	return err != nil
}

// identifierUTCDay reports whether s is a date as Postgres writes a date column: YYYY-MM-DD.
func identifierUTCDay(s string) bool {
	day, err := time.Parse(time.DateOnly, s)
	return err == nil && day.Format(time.DateOnly) == s
}

// identifierLeaves calls leaf with the text of each scalar of v at any depth (a string, a number as
// JSON writes it, a boolean) and the name of the member that holds it, or of the nearest member
// above an array.
func identifierLeaves(member string, v any, leaf func(member, text string)) {
	switch node := v.(type) {
	case map[string]any:
		for key, child := range node {
			identifierLeaves(key, child, leaf)
		}
	case []any:
		for _, child := range node {
			identifierLeaves(member, child, leaf)
		}
	default:
		if text, ok := identifierLeafText(node); ok {
			leaf(member, text)
		}
	}
}

func identifierLeafText(v any) (string, bool) {
	switch value := v.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	case bool:
		return strconv.FormatBool(value), true
	}
	return "", false
}

// identifierWrittenValues calls written with each value a column was given, at its path below the
// column: the column's own scalar, or each scalar and byte string inside it. A null is no value
// written.
func identifierWrittenValues(path string, v any, written func(path string, leaf any)) {
	switch node := v.(type) {
	case nil:
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(node)) {
			identifierWrittenValues(path+"."+key, node[key], written)
		}
	case []any:
		for i, child := range node {
			identifierWrittenValues(fmt.Sprintf("%s[%d]", path, i), child, written)
		}
	default:
		written(path, node)
	}
}

// TestIdentifierOwnWriteDefaultsHoldOnlyUnwrittenColumns holds main-control's oracle to the
// architect's rule for a column's default: a row the request added may hold, in a column the build
// never writes, exactly that column's constant default; the same constant in a column the build
// writes is the handler's and fails, a different constant in the defaulted column fails, and an
// updated row takes no default.
func TestIdentifierOwnWriteDefaultsHoldOnlyUnwrittenColumns(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	req := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v1/issues/IDRF-9/comments", Body: `{"body":"hi"}`}
	ans := httpAnswer{status: http.StatusCreated, header: http.Header{}, body: []byte(`{"id":"c-1"}`)}
	defaulted := func(table, column string) (string, bool) {
		if table == "comments" && column == "state" {
			return "open", true
		}
		return "", false
	}
	judge := func(columns map[string]any) []string {
		delta := &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"comments": {{Key: "id=c-1", Columns: columns}}},
			Window: identifierTimeWindow{Start: at, End: at.Add(time.Second)},
		}
		return identifierOwnWriteProblems(req, nil, ans, delta, []string{"comments"}, defaulted)
	}
	added := func(state, pinned any) map[string]any {
		return map[string]any{"operation": "added", "after": map[string]any{"id": "c-1", "body": "hi", "state": state, "pinned": pinned}}
	}
	if problems := judge(added("open", nil)); len(problems) != 0 {
		t.Fatalf("the default of an unwritten column in an added row must hold: %v", problems)
	}
	if problems := judge(added("closed", nil)); len(problems) != 1 || !strings.Contains(problems[0], "column state") {
		t.Fatalf("a constant other than the default in the defaulted column must fail: %v", problems)
	}
	if problems := judge(added("open", false)); len(problems) != 1 || !strings.Contains(problems[0], "column pinned") {
		t.Fatalf("the default's constant in a column the build writes must fail: %v", problems)
	}
	changed := map[string]any{"operation": "changed",
		"before": map[string]any{"id": "c-1", "body": "hi", "state": "draft"},
		"after":  map[string]any{"id": "c-1", "body": "hi", "state": "open"}}
	if problems := judge(changed); len(problems) != 1 || !strings.Contains(problems[0], "column state") {
		t.Fatalf("an updated row takes no default: %v", problems)
	}
}

// r4RequireOwnWrites holds an H-only request's window, which no other build's window is compared
// with, to the oracle main-control's forms take: only identifierMayChange's tables change, each
// changed row is the request's own and each value it wrote its own (identifierOwnWriteProblems),
// with the defaults of s's own build (identifierDefaulted).
func r4RequireOwnWrites(t *testing.T, label string, s *identifierRoleStack, req identifierBuiltRequest, ans httpAnswer, delta *identifierRequestEffectDelta, storesRefusal bool) {
	t.Helper()
	defaulted := identifierDefaulted(t, s.Pool, s.Input.DispatchCommit)
	for _, problem := range identifierOwnWriteProblems(req, r4CredentialIdentities(req.Credential), ans, delta, identifierMayChange(req, ans, storesRefusal), defaulted) {
		t.Errorf("%s: %s", label, problem)
	}
}
