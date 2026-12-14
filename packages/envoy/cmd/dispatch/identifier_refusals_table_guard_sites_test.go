//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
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
	unlisted, err := readUnlistedTableFingerprints(context.Background(), w.pool, w.compared)
	if err != nil {
		t.Fatalf("table guard: %v", err)
	}
	return identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted}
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
// changed.
type identifierR4Window struct {
	pool   *pgxpool.Pool
	label  string
	before identifierEffectSnapshot
}

// beginR4Window opens a request's window on the database at pool just before the request, after
// the case's own seeding. Neither snapshot waits for the stack to settle as the core's quiesce
// does: an R4 case holds deliveries pending, cuts NATS or holds a listener read on purpose, which
// that settle would wait out until it fails, so each window reads the tables as they stand.
func beginR4Window(t *testing.T, pool *pgxpool.Pool, label string) *identifierR4Window {
	t.Helper()
	w := &identifierR4Window{pool: pool, label: label}
	w.before = w.snapshot(t)
	return w
}

// end closes the window just after the request and answers the request's delta: each table that
// holds a row the window inserted, updated or deleted, and no other, so a table one side's schema
// lacks is no difference unless a row of it changed.
func (w *identifierR4Window) end(t *testing.T) *identifierRequestEffectDelta {
	t.Helper()
	delta, err := identifierRequestEffectsDelta(w.before, w.snapshot(t))
	if err != nil {
		t.Fatalf("%s R4 window delta: %v", w.label, err)
	}
	for table, rows := range delta.Tables {
		if len(rows) == 0 {
			delete(delta.Tables, table)
		}
	}
	return delta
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

// identifierOwnWriteProblems judges the rows one request changed in its window (delta) on a stack no
// other build's window is compared with. Rows change only in may, the tables its caller lets this
// request change, and each changed row is the request's own: it holds, at any depth, an identifier
// of the request (a value of its answer, a resource segment of its path or its Idempotency-Key).
// Each value the request wrote, every column of an added row and each changed column of an updated
// one, at any depth of a JSON column, is a value of the request's input (its body, query, path,
// headers and the identities its credential carries) or of its answer (status, body and headers),
// the request's or the answer's exact bytes, a time or UTC day inside the window (the clock rule),
// or the column's constant default (defaults, readColumnDefaults), which the schema set and not the
// request. A problem names its table and column and the row by a digest of its key, never a value.
func identifierOwnWriteProblems(req identifierBuiltRequest, credential []string, ans httpAnswer, delta *identifierRequestEffectDelta, may []string, defaults map[string]map[string]string) []string {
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
				def, hasDef := defaults[table][column]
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
