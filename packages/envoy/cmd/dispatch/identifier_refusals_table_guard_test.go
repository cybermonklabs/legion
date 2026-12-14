package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// defaultSnapshotTables are the tables every effect snapshot compares row by row, beside the
// case's own (identifierBuiltRequest.ExtraTables).
var defaultSnapshotTables = []string{
	"issues",
	"near_copy_checks",
	"events",
	"graph_tuples",
	"graph_nodes",
	"request_keys",
	"request_key_steps",
	"message_send_request_keys",
}

// compareBeforeAfter is the mode of the table guard's records in the difference inventory: each
// compares one stack's storage before a request with its storage after it, not two builds.
const compareBeforeAfter identifierComparisonMode = "before-after"

// identifierTableFingerprint is how a snapshot holds a table outside its compared set: the rows the
// table held, and the MD5 of every row version's ctid and xmin in ctid order. An insert, a delete
// and an update each change it, an update that writes every value as it was among them, since an
// update writes a row version of its own ctid and xmin. Nothing else a case runs moves a live row
// version: VACUUM keeps its ctid and freezing keeps the xmin it reads; only VACUUM FULL and CLUSTER
// rewrite a table.
type identifierTableFingerprint struct {
	Rows     int64
	Versions string
}

// captureEffectTables reads the storage of one effect snapshot from pool: every row of
// defaultSnapshotTables and of extraTables, the case's compared set, the render stamp witness of
// each artifact_versions row it reads (RenderStamps), and the fingerprint of every other table of
// schema public, which identifierTableGuard holds unchanged between two snapshots.
func captureEffectTables(ctx context.Context, pool *pgxpool.Pool, extraTables []string) (identifierEffectSnapshot, error) {
	tableSet := map[string]struct{}{}
	for _, tbl := range defaultSnapshotTables {
		tableSet[tbl] = struct{}{}
	}
	for _, tbl := range extraTables {
		if tbl != "" && isSafeSQLIdent(tbl) {
			tableSet[tbl] = struct{}{}
		}
	}
	tables := make([]string, 0, len(tableSet))
	for tbl := range tableSet {
		tables = append(tables, tbl)
	}
	slices.Sort(tables)

	snap := identifierEffectSnapshot{
		Tables: map[string]string{},
		Counts: map[string]int{},
		Probes: map[string]int64{},
		Rows:   map[string]identifierSnapshotTable{},
		At:     time.Now(),
	}

	for _, tbl := range tables {
		var exists bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = 'public' AND table_name = $1)`, tbl).Scan(&exists)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("check table %s existence: %w", tbl, err)
		}
		if !exists {
			continue
		}
		pkRows, err := pool.Query(ctx, `
			SELECT a.attname
			FROM pg_index i
			JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = ANY(i.indkey)
			WHERE i.indrelid = (quote_ident('public') || '.' || quote_ident($1))::regclass
			  AND i.indisprimary
			ORDER BY array_position(i.indkey, a.attnum)`, tbl)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("read primary key of %s: %w", tbl, err)
		}
		var pkCols []string
		for pkRows.Next() {
			var col string
			if err := pkRows.Scan(&col); err != nil {
				pkRows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("scan primary key column of %s: %w", tbl, err)
			}
			pkCols = append(pkCols, col)
		}
		pkRows.Close()
		if err := pkRows.Err(); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("iterate primary key columns of %s: %w", tbl, err)
		}

		query := fmt.Sprintf(`SELECT row_to_json(r)::text, NULL::text FROM %s r ORDER BY 1`, tbl)
		if tbl == "artifact_versions" {
			// A version's doc_update_row is the xmin of the doc_updates row standing at its
			// head_version (docs' RenderStampValues), a system column no row the snapshot reads
			// carries, so the snapshot reads it beside each version row. A build that stamps no
			// version has no head_version.
			var stamped bool
			if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'public' AND table_name = 'artifact_versions' AND column_name = 'head_version')`).Scan(&stamped); err != nil {
				return identifierEffectSnapshot{}, fmt.Errorf("check the render stamp of artifact_versions: %w", err)
			}
			if stamped {
				query = `SELECT row_to_json(r)::text,
					(SELECT u.xmin::text FROM doc_updates u WHERE u.artifact_id = r.artifact_id AND u.version = r.head_version)
					FROM artifact_versions r ORDER BY 1`
			}
		}
		rows, err := pool.Query(ctx, query)
		if err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("snapshot table %s: %w", tbl, err)
		}
		h := sha256.New()
		count := 0
		rowMap := map[string]map[string]json.RawMessage{}
		for rows.Next() {
			var line string
			var stamp *string
			if err := rows.Scan(&line, &stamp); err != nil {
				rows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("scan snapshot row of %s: %w", tbl, err)
			}
			_, _ = h.Write([]byte(line))
			_, _ = h.Write([]byte{'\n'})
			count++
			var cols map[string]json.RawMessage
			if err := json.Unmarshal([]byte(line), &cols); err != nil {
				rows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("decode snapshot row of %s: %w", tbl, err)
			}
			rowKey, err := identifierSnapshotRowKey(pkCols, cols)
			if err != nil {
				rows.Close()
				return identifierEffectSnapshot{}, fmt.Errorf("key snapshot row of %s: %w", tbl, err)
			}
			rowMap[rowKey] = cols
			if stamp != nil {
				if snap.RenderStamps == nil {
					snap.RenderStamps = map[string]string{}
				}
				snap.RenderStamps[rowKey] = *stamp
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return identifierEffectSnapshot{}, fmt.Errorf("iterate snapshot rows of %s: %w", tbl, err)
		}
		snap.Tables[tbl] = hex.EncodeToString(h.Sum(nil))
		snap.Counts[tbl] = count
		snap.Rows[tbl] = identifierSnapshotTable{PrimaryKey: pkCols, Rows: rowMap}
	}
	unlisted, err := readUnlistedTableFingerprints(ctx, pool, tableSet)
	if err != nil {
		return identifierEffectSnapshot{}, err
	}
	snap.Unlisted = unlisted
	return snap, nil
}

// readUnlistedTableFingerprints fingerprints every table of schema public that compared does not
// name in two statements: the catalog's list of the tables, and one statement that scans each of
// them once and reads only the ctid and xmin of its row versions. A partitioned table's rows are
// its partitions', each a table of its own.
func readUnlistedTableFingerprints(ctx context.Context, pool *pgxpool.Pool, compared map[string]struct{}) (map[string]identifierTableFingerprint, error) {
	listed, err := pool.Query(ctx, `
		SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind = 'r' ORDER BY c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list the tables of schema public: %w", err)
	}
	all, err := pgx.CollectRows(listed, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables of schema public: %w", err)
	}
	var names []string
	for _, name := range all {
		if _, ok := compared[name]; !ok {
			names = append(names, name)
		}
	}
	out := make(map[string]identifierTableFingerprint, len(names))
	if len(names) == 0 {
		return out, nil
	}
	var query strings.Builder
	for i, name := range names {
		if i > 0 {
			query.WriteString("\nUNION ALL ")
		}
		fmt.Fprintf(&query, `SELECT %d, count(*), coalesce(md5(string_agg(r.ctid::text || ' ' || r.xmin::text, ',' ORDER BY r.ctid)), '') FROM %s r`,
			i, pgx.Identifier{"public", name}.Sanitize())
	}
	fingerprints, err := pool.Query(ctx, query.String())
	if err != nil {
		return nil, fmt.Errorf("fingerprint the tables outside the compared set: %w", err)
	}
	defer fingerprints.Close()
	for fingerprints.Next() {
		var at int
		var fingerprint identifierTableFingerprint
		if err := fingerprints.Scan(&at, &fingerprint.Rows, &fingerprint.Versions); err != nil {
			return nil, fmt.Errorf("scan a table fingerprint: %w", err)
		}
		out[names[at]] = fingerprint
	}
	if err := fingerprints.Err(); err != nil {
		return nil, fmt.Errorf("read the table fingerprints: %w", err)
	}
	return out, nil
}

// identifierTableChange is a table outside a pair of snapshots' compared set that changed between
// them, with its fingerprint in each, nil where the table was absent.
type identifierTableChange struct {
	Table         string
	Before, After *identifierTableFingerprint
}

func (c identifierTableChange) detail() string {
	switch {
	case c.Before == nil:
		return "a table outside the case's compared set was created between its two snapshots"
	case c.After == nil:
		return "a table outside the case's compared set was dropped between its two snapshots"
	}
	return "a row of a table outside the case's compared set was inserted, updated or deleted between its two snapshots"
}

func (c identifierTableChange) message() string {
	rows := func(fingerprint *identifierTableFingerprint) string {
		if fingerprint == nil {
			return "absent"
		}
		return fmt.Sprint(fingerprint.Rows)
	}
	return fmt.Sprintf("table %s outside the compared set changed: %s (rows before=%s after=%s)", c.Table, c.detail(), rows(c.Before), rows(c.After))
}

// identifierUnlistedTableChanges is each table outside before's and after's compared set whose
// fingerprint differs between them, and each that one of them holds and the other holds nowhere,
// created or dropped between them. A table that one of them compares is left to the compared
// tables' diff, which names it (identifierSnapshotTableDiffs).
func identifierUnlistedTableChanges(before, after identifierEffectSnapshot) []identifierTableChange {
	if before.Unlisted == nil || after.Unlisted == nil {
		return nil
	}
	var changes []identifierTableChange
	for _, table := range sortedMapKeys(before.Unlisted, after.Unlisted) {
		old, had := before.Unlisted[table]
		next, has := after.Unlisted[table]
		_, comparedBefore := before.Tables[table]
		_, comparedAfter := after.Tables[table]
		switch {
		case had && has && old == next:
		case had && has:
			changes = append(changes, identifierTableChange{Table: table, Before: &old, After: &next})
		case comparedBefore || comparedAfter:
		case had:
			changes = append(changes, identifierTableChange{Table: table, Before: &old})
		default:
			changes = append(changes, identifierTableChange{Table: table, After: &next})
		}
	}
	return changes
}

// identifierTableGuard is the table guard of one pair of snapshots: a line naming each table
// outside their compared set that changed between them (identifierUnlistedTableChanges). Every
// assertion that diffs two snapshots reports these lines (identifierSnapshotTableDiffs), so a
// write in the window, by the request or by any background work, fails the case and names the
// table. With the difference inventory on, each finding is also recorded as an unexplained
// difference of the case whose test runs on this goroutine (recordTableGuard).
func identifierTableGuard(before, after identifierEffectSnapshot) []string {
	changes := identifierUnlistedTableChanges(before, after)
	if len(changes) == 0 {
		return nil
	}
	c := identifierInventoryCurrentCase()
	if c == nil {
		if inv, _ := identifierInventoryGlobal(); inv != nil {
			c = inv.unattributedCase(identifierInventoryGoroutineID())
		}
	}
	if c != nil {
		c.inv.recordTableGuard(c, changes)
	}
	out := make([]string, len(changes))
	for i, change := range changes {
		out[i] = change.message()
	}
	return out
}

// recordTableGuard records each change the table guard found as an unexplained difference of c, as
// recordComparison records a comparison's: located at the table (storage:<table>), with the
// table's rows before and after as its two sides, and numbered comparison 0, since it compares no
// two builds.
func (inv *identifierDifferenceInventory) recordTableGuard(c *identifierInventoryCase, changes []identifierTableChange) {
	side := func(fingerprint *identifierTableFingerprint) identifierFactSide {
		if fingerprint == nil {
			return identifierFactPresence(false, nil)
		}
		return identifierFactOf(fingerprint.Rows)
	}
	inv.mu.Lock()
	defer inv.mu.Unlock()
	for _, change := range changes {
		location := "storage:" + change.Table
		loc, group := inv.locationLocked(location)
		rec := identifierDifferenceRecord{
			Record:        "difference",
			Mode:          compareBeforeAfter,
			CaseID:        c.id,
			Comparator:    "table-guard",
			Area:          identifierInventoryArea(location),
			Kind:          "unlisted-table",
			Location:      loc,
			LocationGroup: group,
			Detail:        change.detail(),
			Left:          inv.sideLocked("before", side(change.Before), location),
			Right:         inv.sideLocked("after", side(change.After), location),
			MessageSHA256: sha256HexString(change.message())[:16],
		}
		inv.writeLineLocked(inv.diffs, rec)
		inv.groupLocked(rec)
		c.differences++
		inv.differences++
	}
}

// TestIdentifierTableGuardNamesEachUnlistedTableThatChanged holds the table guard to a real
// database, through the snapshot and the diff every case's assertion runs (captureEffectTables,
// identifierSnapshotTableDiffs). With a compared set naming one table, a write to that table alone
// leaves the guard silent and is the compared tables' diff to report; an insert into, an update of
// and a delete from a table outside the set each fail it naming that table and no other, the
// update one that writes every value as it was, and so does a table created in the window;
// VACUUM FREEZE in the window leaves it silent. With the difference inventory on, a finding is
// recorded as an unexplained difference of its case.
func TestIdentifierTableGuardNamesEachUnlistedTableThatChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the guard's database: %v", err)
	}
	t.Cleanup(pool.Close)
	exec := func(t *testing.T, statement string) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`create table guard_listed (id int primary key, v text)`,
		`create table guard_unlisted (id int primary key, v text)`,
		`create table guard_quiet (id int primary key)`,
		`insert into guard_listed values (1, 'a')`,
		`insert into guard_unlisted values (1, 'a'), (2, 'b')`,
		`insert into guard_quiet values (1)`,
	} {
		exec(t, statement)
	}
	compared := []string{"guard_listed"}
	window := func(t *testing.T, writes ...string) (identifierEffectSnapshot, identifierEffectSnapshot) {
		t.Helper()
		before, err := captureEffectTables(ctx, pool, compared)
		if err != nil {
			t.Fatalf("before snapshot: %v", err)
		}
		for _, write := range writes {
			exec(t, write)
		}
		after, err := captureEffectTables(ctx, pool, compared)
		if err != nil {
			t.Fatalf("after snapshot: %v", err)
		}
		return before, after
	}
	naming := func(diffs []string, table string) []string {
		var out []string
		for _, diff := range diffs {
			if strings.HasPrefix(diff, "table "+table+" ") {
				out = append(out, diff)
			}
		}
		return out
	}

	t.Run("a-window-with-no-write-is-silent", func(t *testing.T) {
		before, after := window(t)
		if _, fingerprinted := before.Unlisted["guard_listed"]; fingerprinted {
			t.Fatal("the compared table must not be fingerprinted as outside the set")
		}
		if len(before.Unlisted) != 2 {
			t.Fatalf("fingerprinted %d tables outside the set, want guard_unlisted and guard_quiet", len(before.Unlisted))
		}
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) != 0 {
			t.Fatalf("an unchanged database must diff empty: %v", diffs)
		}
	})

	t.Run("a-write-to-the-compared-table-alone-is-its-diff's-not-the-guard's", func(t *testing.T) {
		before, after := window(t, `insert into guard_listed values (2, 'b')`, `update guard_listed set v = 'c' where id = 1`)
		if guard := identifierTableGuard(before, after); len(guard) != 0 {
			t.Fatalf("a write to the compared table must leave the guard silent: %v", guard)
		}
		diffs := identifierSnapshotTableDiffs(before, after, nil)
		if len(naming(diffs, "guard_listed")) == 0 || len(naming(diffs, "guard_unlisted"))+len(naming(diffs, "guard_quiet")) != 0 {
			t.Fatalf("the diff must name the compared table and no other: %v", diffs)
		}
	})

	for _, tc := range []struct{ name, write string }{
		{"an-insert-outside-the-set-fails-naming-its-table", `insert into guard_unlisted values (3, 'c')`},
		{"an-update-writing-every-value-as-it-was-fails-naming-its-table", `update guard_unlisted set v = v where id = 1`},
		{"a-delete-outside-the-set-fails-naming-its-table", `delete from guard_unlisted where id = 2`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := window(t, tc.write)
			diffs := identifierSnapshotTableDiffs(before, after, nil)
			if len(naming(diffs, "guard_unlisted")) != 1 || len(diffs) != 1 {
				t.Fatalf("the diff must hold one line, naming guard_unlisted: %v", diffs)
			}
			if allowed := identifierSnapshotTableDiffs(before, after, map[string]bool{"guard_unlisted": true}); len(allowed) != 1 {
				t.Fatalf("allowing a table must not lift the guard: %v", allowed)
			}
		})
	}

	t.Run("vacuum-freeze-in-the-window-is-silent", func(t *testing.T) {
		before, after := window(t, `vacuum (freeze) guard_unlisted`, `vacuum (freeze) guard_quiet`)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) != 0 {
			t.Fatalf("VACUUM FREEZE writes no row and must diff empty: %v", diffs)
		}
	})

	t.Run("a-table-created-in-the-window-fails-naming-it", func(t *testing.T) {
		before, after := window(t, `create table guard_created (id int)`)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(naming(diffs, "guard_created")) != 1 || len(diffs) != 1 {
			t.Fatalf("the diff must hold one line, naming guard_created: %v", diffs)
		}
	})

	t.Run("collect-mode-records-each-finding-as-an-unexplained-difference", func(t *testing.T) {
		dir := t.TempDir()
		inv, err := newIdentifierDifferenceInventory(dir)
		if err != nil {
			t.Fatal(err)
		}
		const caseID = "TestIdentifierRefusalsLive/refusal-build/table-guard/ordinary"
		fake := &fakeInventoryT{name: caseID}
		inv.bind(fake, "request")
		before, after := window(t, `insert into guard_unlisted values (4, 'd')`)
		if diffs := identifierSnapshotTableDiffs(before, after, nil); len(diffs) != 1 {
			t.Fatalf("the finding must still fail its case: %v", diffs)
		}
		fake.end()
		if _, err := inv.writeSummary(nil); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, idRefInventoryDifferencesFile))
		if err != nil {
			t.Fatal(err)
		}
		var rec struct {
			CaseID     string                   `json:"case_id"`
			Mode       identifierComparisonMode `json:"mode"`
			Comparator string                   `json:"comparator"`
			Area       string                   `json:"area"`
			Kind       string                   `json:"kind"`
			Location   string                   `json:"location"`
			Left       identifierInventorySide  `json:"left"`
			Right      identifierInventorySide  `json:"right"`
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 1 {
			t.Fatalf("recorded %d differences, want the one finding: %s", len(lines), data)
		}
		if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
			t.Fatal(err)
		}
		if rec.CaseID != caseID || rec.Mode != compareBeforeAfter || rec.Comparator != "table-guard" || rec.Area != "storage" ||
			rec.Kind != "unlisted-table" || rec.Location != "storage:guard_unlisted" ||
			string(rec.Left.Literal) != fmt.Sprint(before.Unlisted["guard_unlisted"].Rows) || string(rec.Right.Literal) != fmt.Sprint(after.Unlisted["guard_unlisted"].Rows) {
			t.Fatalf("the finding must be recorded at its table with the rows before and after: %s", lines[0])
		}
	})
}

// TestIdentifierSnapshotWitnessesEachVersionsRenderStamp holds the snapshot's render stamp witness
// to a real database (captureEffectTables): an artifact_versions row is witnessed by the xmin of
// the doc_updates row standing at its head_version, which its doc_update_row holds where the
// version was written beside that row; a version whose head row does not stand has no witness; a
// head row written again, as a compaction rewrites it, is witnessed anew, apart from the version's
// doc_update_row; and a database whose versions hold no render stamp reads none.
func TestIdentifierSnapshotWitnessesEachVersionsRenderStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, storetest.Empty(t))
	if err != nil {
		t.Fatalf("open the snapshot's database: %v", err)
	}
	t.Cleanup(pool.Close)
	exec := func(t *testing.T, statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const (
		artifact = "0195d1a0-0000-7000-8000-0000000000a1"
		stamped  = "0195d1a0-0000-7000-8000-0000000000f1"
		headless = "0195d1a0-0000-7000-8000-0000000000f2"
	)
	exec(t, `create table doc_updates (artifact_id uuid not null, version bigint not null, update bytea not null, primary key (artifact_id, version))`)
	exec(t, `create table artifact_versions (id uuid primary key, artifact_id uuid not null, head_version bigint, doc_update_row text)`)
	exec(t, `insert into doc_updates values ($1, 1, '\x00'), ($1, 2, '\x01')`, artifact)
	exec(t, `insert into artifact_versions values
		($1, $2, 2, (select u.xmin::text from doc_updates u where u.artifact_id = $2 and u.version = 2)),
		($3, $2, 3, null)`, stamped, artifact, headless)

	key := func(t *testing.T, id string) string {
		t.Helper()
		raw, err := json.Marshal(id)
		if err != nil {
			t.Fatal(err)
		}
		k, err := identifierSnapshotRowKey([]string{"id"}, map[string]json.RawMessage{"id": raw})
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	snapshot := func(t *testing.T) identifierEffectSnapshot {
		t.Helper()
		snap, err := captureEffectTables(ctx, pool, []string{"artifact_versions"})
		if err != nil {
			t.Fatalf("snapshot: %v", err)
		}
		return snap
	}
	headRow := func(t *testing.T) string {
		t.Helper()
		var xmin string
		if err := pool.QueryRow(ctx, `select xmin::text from doc_updates where artifact_id = $1 and version = 2`, artifact).Scan(&xmin); err != nil {
			t.Fatal(err)
		}
		return xmin
	}
	stored := func(t *testing.T, snap identifierEffectSnapshot) string {
		t.Helper()
		var row string
		if err := json.Unmarshal(snap.Rows["artifact_versions"].Rows[key(t, stamped)]["doc_update_row"], &row); err != nil {
			t.Fatal(err)
		}
		return row
	}

	snap := snapshot(t)
	if got := snap.RenderStamps[key(t, stamped)]; got == "" || got != headRow(t) || got != stored(t, snap) {
		t.Fatalf("witness %q, want the head row's xmin %q, which the version's doc_update_row %q holds", got, headRow(t), stored(t, snap))
	}
	if got, has := snap.RenderStamps[key(t, headless)]; has {
		t.Fatalf("a version whose head row does not stand is witnessed %q, want none", got)
	}
	exec(t, `update doc_updates set update = update where artifact_id = $1 and version = 2`, artifact)
	rewritten := snapshot(t)
	if got := rewritten.RenderStamps[key(t, stamped)]; got != headRow(t) || got == stored(t, rewritten) {
		t.Fatalf("witness %q of a head row written again, want its new xmin %q, apart from doc_update_row %q", got, headRow(t), stored(t, rewritten))
	}
	exec(t, `alter table artifact_versions drop column head_version`)
	if unstamped := snapshot(t); unstamped.RenderStamps != nil {
		t.Fatalf("versions with no render stamp are witnessed %v, want none", unstamped.RenderStamps)
	}
}

// The compaction schedule of Dispatch's documents (internal/dispatch/docs: compactMinRows,
// compactMaxTailAge and compactTail, the same in W's build), by which a settle reads when a
// document falls due a compaction.
const (
	identifierCompactMinRows    = 16
	identifierCompactMaxTailAge = 15 * time.Minute
	identifierCompactTail       = 2 * time.Minute
	// identifierCompactionGrace is how long past its due moment a document's compaction may still
	// wait on the compaction queue's worker, which retries a compaction that did not finish at a
	// backoff growing to a minute (docs' defaultCompactionTiming).
	identifierCompactionGrace = time.Minute
)

// identifierCompactionDueIn is how long until Dispatch's compaction queue is due to compact a
// document, read from the ages of its rows after its first, oldest first, of which it needs the
// identifierCompactMinRows oldest: due once the oldest has stood identifierCompactMaxTailAge, or
// the identifierCompactMinRows-th oldest identifierCompactTail (docs' checkCompaction). A document
// with no row after its first has nothing to fold, and ok is false.
func identifierCompactionDueIn(ages []time.Duration) (dueIn time.Duration, ok bool) {
	if len(ages) == 0 {
		return 0, false
	}
	dueIn = identifierCompactMaxTailAge - ages[0]
	if len(ages) >= identifierCompactMinRows {
		dueIn = min(dueIn, identifierCompactTail-ages[identifierCompactMinRows-1])
	}
	return dueIn, true
}

// identifierCompactionOwed reports whether a settle with lead waits for the compaction of a
// document due in dueIn. A compaction rewrites the document's doc_updates rows, outside every
// case's compared set, so one inside a capture window fails its case (identifierTableGuard): the
// settle waits out one due within the lead, and one due less than identifierCompactionGrace ago,
// which may still be on the queue's worker. One past due by more is taken for one the queue does
// not hold, as no process has noted the document since its rows were written, and is not waited for.
func identifierCompactionOwed(dueIn, lead time.Duration) bool {
	return dueIn <= lead && dueIn > -identifierCompactionGrace
}

// TestIdentifierCompactionSettleWaitsOutADueCompaction holds the settle's compaction decision to
// docs' due rule, with a 20s lead: a document whose oldest row after its first reaches the tail
// age, or whose identifierCompactMinRows-th oldest leaves the tail, within the lead is waited out,
// and so is one due less than the grace ago; one due later, one due longer ago and one with no
// row after its first are not.
func TestIdentifierCompactionSettleWaitsOutADueCompaction(t *testing.T) {
	t.Parallel()
	const lead = 20 * time.Second
	rows := func(n int, age time.Duration) []time.Duration { return slices.Repeat([]time.Duration{age}, n) }
	for _, c := range []struct {
		name string
		ages []time.Duration
		owed bool
	}{
		{"a row 14m50s old", rows(1, 14*time.Minute+50*time.Second), true},
		{"a row 10m old", rows(1, 10*time.Minute), false},
		{"16 rows 1m50s old", rows(16, time.Minute+50*time.Second), true},
		{"15 rows 1m50s old", rows(15, time.Minute+50*time.Second), false},
		{"a row due 30s ago", rows(1, 15*time.Minute+30*time.Second), true},
		{"a row due 5m ago", rows(1, 20*time.Minute), false},
		{"no row after the first", nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dueIn, ok := identifierCompactionDueIn(c.ages)
			if owed := ok && identifierCompactionOwed(dueIn, lead); owed != c.owed {
				t.Errorf("owed=%v (due in %s), want %v", owed, dueIn, c.owed)
			}
		})
	}
}

// identifierFixtureTokenRow is one row of a fixture token's name on one side: the table that keeps
// it, agent_tokens or for a read-only token agent_read_tokens, and its id.
type identifierFixtureTokenRow struct{ Table, ID string }

// identifierBindFixtureTokens binds the id of each fixture token on the left to its counterpart on
// the right (bindFixtureTokenRows): each side's rows map a token name to the rows of that name the
// fixture person holds there. Each stack's fixtures mint each name once, so a name binds only where
// each side holds exactly one row of it, in one table: one owner's token of one name, the identity
// identifierBindActTokenIDs binds a token id an answer carries by. A name either side holds twice,
// holds in another table or does not hold binds nothing, and so does a pair the binder refuses, one
// of whose ids it holds with another.
func identifierBindFixtureTokens(lRows, rRows map[string][]identifierFixtureTokenRow, binder *identifierIDBinder) {
	for _, name := range slices.Sorted(maps.Keys(lRows)) {
		l, r := lRows[name], rRows[name]
		if len(l) != 1 || len(r) != 1 || l[0].Table != r[0].Table {
			continue
		}
		_ = binder.BindPair(l[0].ID, r[0].ID, l[0].Table+".id")
	}
}

// TestIdentifierFixtureTokensBindToEachSidesOwnRow holds the fixture tokens' binding to each
// side's own minting row, through the W-to-B comparison of a message each side's request stored:
// the id of the token each side sent with, under the actor's act.token_id and as a bare token_id,
// binds, while the right side's other fixture token, two right rows of the name, the right row
// under another name and the right row in another table each leave it unbound.
func TestIdentifierFixtureTokensBindToEachSidesOwnRow(t *testing.T) {
	t.Parallel()
	const (
		lPerson  = "0195d1a0-0000-7000-8000-00000000a001"
		lApprove = "0195d1a0-0000-7000-8000-00000000a002"
		rPerson  = "0195d1a0-0000-7000-8000-00000000b001"
		rApprove = "0195d1a0-0000-7000-8000-00000000b002"
		rOther   = "0195d1a0-0000-7000-8000-00000000b003"
	)
	tokens := func(table string, ids ...string) []identifierFixtureTokenRow {
		out := make([]identifierFixtureTokenRow, 0, len(ids))
		for _, id := range ids {
			out = append(out, identifierFixtureTokenRow{Table: table, ID: id})
		}
		return out
	}
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	answer := func(win identifierTimeWindow, head int64, token string) identifierObservedAnswer {
		data := fmt.Sprintf(`{"actor":{"act":{"token_id":%q}},"token_id":%q}`, token, token)
		return identifierObservedAnswer{
			Method: http.MethodPost, Status: http.StatusOK, Header: http.Header{}, Body: []byte("{}"), Window: win,
			RequestEffects: &identifierRequestEffectDelta{
				Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Window: win, StreamHead: head,
				Calls: map[string][]map[string]any{"nats": {{
					"stream": "S", "sequence": json.Number(fmt.Sprint(head + 1)), "subject": "notifications.dispatch.issue.K-1.comment.created",
					"headers": map[string]any{}, "data": identifierEffectPayload([]byte(data)),
				}}},
			},
		}
	}
	lRows := map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_tokens", lPerson), "actrow-approve": tokens("agent_tokens", lApprove)}
	bound := func(rRows map[string][]identifierFixtureTokenRow, rToken string) bool {
		binder := newIdentifierIDBinder()
		identifierBindFixtureTokens(lRows, rRows, binder)
		return compareIdentifierAnswersUnrecorded(answer(lWin, 10, lPerson), answer(rWin, 40, rToken), identifierComparisonConfig{Mode: compareWToB, IDBinder: binder}).Equal
	}
	own := map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_tokens", rPerson), "actrow-approve": tokens("agent_tokens", rApprove)}
	if !bound(own, rPerson) {
		t.Fatal("the token each side's request was sent with must bind to its own side's row")
	}
	for _, c := range []struct {
		name   string
		rRows  map[string][]identifierFixtureTokenRow
		rToken string
	}{
		{"the right side's other fixture token", own, rApprove},
		{"two right rows of the name", map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_tokens", rPerson, rOther)}, rPerson},
		{"the right row under another name", map[string][]identifierFixtureTokenRow{"idref-read": tokens("agent_tokens", rPerson)}, rPerson},
		{"the right row in another table", map[string][]identifierFixtureTokenRow{"idref-person": tokens("agent_read_tokens", rPerson)}, rPerson},
	} {
		t.Run(c.name, func(t *testing.T) {
			if bound(c.rRows, c.rToken) {
				t.Errorf("the right side's %s bound to the left's %s", c.rToken, lPerson)
			}
		})
	}
}
