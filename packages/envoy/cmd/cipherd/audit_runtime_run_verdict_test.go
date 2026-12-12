//go:build multiprocess

package main

import (
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

// The run verdict rules, apart from the runs that feed them: the fourth source transaction kind,
// a run's selections, drain-operations' paths, the run differential and the slowed run fixture.

// A run transaction's statements as the relay records them.
const (
	runSQLBegin   = "begin isolation level read committed read only"
	runSQLIdle    = "select set_config('idle_in_transaction_session_timeout', '30s', true)"
	runSQLDeclare = "declare audit_projection_run_v1 no scroll cursor without hold for WITH selected AS MATERIALIZED (\n  SELECT c.place FROM unnest($1::uuid[]) c\n)"
	runSQLFetch   = "fetch forward 256 from audit_projection_run_v1"
	runSQLClose   = "close audit_projection_run_v1"
)

// runStatement is one statement of a test transaction that answered rows native rows, whose kept
// heads are heads.
func runStatement(sql string, rows int, heads ...[]byte) pgrelay.Statement {
	return pgrelay.Statement{Conn: 3, PID: 33, SQL: sql, Status: 'T', Rows: rows, Heads: heads}
}

// runTransaction is a source transaction of statements that began at begin and lasted d.
func runTransaction(begin time.Time, d time.Duration, statements ...pgrelay.Statement) pgrelay.Transaction {
	return pgrelay.Transaction{Conn: 3, PID: 33, Begin: begin, End: begin.Add(d), Statements: statements}
}

// runHead is the kept head of a native row of audit row id, of the zero generation at
// PostgreSQL's epoch: its header when segment is -1, else a span at segment and ordinal.
func runHead(id int64, segment int16, ordinal int64) []byte {
	identity := audit.ProjectionIdentity{AuditID: id, At: time.UnixMicro(resourcePostgresEpochMicros)}
	if segment < 0 {
		return pgrelay.EncodeDataRow(attributionColumns(identity, resourceHeaderRecord))
	}
	cols := attributionColumns(identity, resourceSpanRecord)
	cols[resourceColumnSegment] = binary.BigEndian.AppendUint16(nil, uint16(segment))
	cols[resourceColumnOrdinal] = binary.BigEndian.AppendUint64(nil, uint64(ordinal))
	return pgrelay.EncodeDataRow(cols)
}

func TestAuditSourcePremiseHoldsARunToItsOwnStatementList(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0)
	run := func(d time.Duration, middle ...string) pgrelay.Transaction {
		statements := []pgrelay.Statement{runStatement(runSQLBegin, 0), runStatement(runSQLIdle, 0), runStatement(runSQLDeclare, 0)}
		for _, sql := range middle {
			statements = append(statements, runStatement(sql, 0))
		}
		return runTransaction(at, d, append(statements, runStatement(runSQLClose, 0), runStatement("commit", 0))...)
	}
	if kind := sourceKindOf(run(time.Second, runSQLFetch)); kind != "run" {
		t.Fatalf("a run's transaction is kind %q, want run", kind)
	}
	// Each case breaks at most one rule, perhaps more than once; "" breaks none.
	for _, c := range []struct {
		name string
		tx   pgrelay.Transaction
		rule string
	}{
		{"a run of FETCH FORWARD alone", run(2*time.Second, runSQLFetch, runSQLFetch), ""},
		{"a run that moves back on a replay", run(time.Second, runSQLFetch, "move backward 3 in audit_projection_run_v1", runSQLFetch), "statement-list"},
		{"a run that selects its row again", run(time.Second, runSQLFetch, "select id from audit where source_generation = $1 and at = $2 and id = $3"), "statement-list"},
		{"a run that declares a second portal", run(time.Second, runSQLFetch, runSQLDeclare, runSQLFetch), "statement-list"},
		{"a run past ten seconds", run(10*time.Second+time.Millisecond, runSQLFetch), "duration"},
		{"a run reading a per-row fill's portal", run(time.Second, "fetch forward 16 from audit_projection_v1"), "statement-list"},
		{"a run of a SCROLL portal", runTransaction(at, time.Second, runStatement(runSQLBegin, 0), runStatement(runSQLIdle, 0),
			runStatement(strings.Replace(runSQLDeclare, "no scroll", "scroll", 1), 0), runStatement(runSQLFetch, 0), runStatement("commit", 0)), "statement-list"},
		{"a run under REPEATABLE READ", runTransaction(at, time.Second, runStatement("begin isolation level repeatable read read only", 0), runStatement(runSQLIdle, 0),
			runStatement(runSQLDeclare, 0), runStatement(runSQLFetch, 0), runStatement("commit", 0)), "read-only"},
		{"a run without its idle bound", runTransaction(at, time.Second, runStatement(runSQLBegin, 0), runStatement(runSQLDeclare, 0), runStatement(runSQLFetch, 0), runStatement("commit", 0)), "statement-list"},
	} {
		checked, violations := checkSourcePremise([]pgrelay.Transaction{c.tx}, nil, nil)
		broke := len(violations) > 0
		for _, v := range violations {
			broke = broke && v.Kind == "run" && v.Rule == c.rule
		}
		if checked["run"] != 1 || broke != (c.rule != "") || c.rule == "" && len(violations) > 0 {
			t.Errorf("%s: checked %v with violations %+v, want one run breaking %q alone", c.name, checked, violations, c.rule)
		}
		duration, xid := premiseRules(violations)
		if c.rule == "duration" && (len(duration) == 0 || len(xid) != 0) || c.rule != "duration" && len(duration) != 0 {
			t.Errorf("%s: %d ten-second and %d transaction-ID violations, want only %q", c.name, len(duration), len(xid), c.rule)
		}
	}
	// A sampled backend_xid inside a run fails it like any source transaction.
	xid := "742"
	_, violations := checkSourcePremise([]pgrelay.Transaction{run(time.Second, runSQLFetch)}, []backendSample{{At: at.Add(time.Millisecond), PID: 33, BackendXID: &xid}}, nil)
	if len(violations) != 1 || violations[0].Rule != "xid" {
		t.Errorf("a run sampled with a transaction ID gave %+v, want one xid violation", violations)
	}
	// Every kind a case names must be present on the relay, or its observation is incomplete.
	if !premisePresent(map[string]int{"fill": 1, "run": 2, "discovery": 1, "sampler": 1}, []string{"fill", "run", "discovery", "sampler"}) ||
		premisePresent(map[string]int{"fill": 1, "discovery": 1, "sampler": 1}, []string{"fill", "run", "discovery", "sampler"}) || premisePresent(map[string]int{"run": 1}, nil) {
		t.Error("premisePresent must require each named kind, and some kind")
	}
	if !auditProjectionSQL(runSQLFetch) || !auditProjectionSQL("FETCH FORWARD 16 FROM audit_projection_v1") || auditProjectionSQL("select id from audit_generations order by id") {
		t.Error("export projection work is a statement naming a per-row fill's or a run's portal, and only that")
	}
}

func TestAuditResourceRunSelectsEachRowOnce(t *testing.T) {
	t.Parallel()
	at := time.Unix(1_800_000_000, 0)
	served := func(fetches ...pgrelay.Statement) pgrelay.Transaction {
		statements := append([]pgrelay.Statement{runStatement(runSQLBegin, 0), runStatement(runSQLIdle, 0), runStatement(runSQLDeclare, 0)}, fetches...)
		return runTransaction(at, time.Second, append(statements, runStatement(runSQLClose, 0), runStatement("commit", 0))...)
	}
	rowSeven := []pgrelay.Statement{
		runStatement(runSQLFetch, 3, runHead(7, -1, 0), runHead(7, 0, 0), runHead(7, 0, 1)),
		runStatement(runSQLFetch, 2, runHead(7, 1, 0), runHead(8, -1, 0)),
		runStatement(runSQLFetch, 1, runHead(8, 0, 0)),
	}
	good := resourceRunReads([]pgrelay.Transaction{served(rowSeven...)})
	if !good.ok() || good.Runs != 1 || good.Natives != 6 {
		t.Errorf("a run answering each native row once reads %+v, want one run of six native rows, ok", good)
	}
	for _, c := range []struct {
		name string
		tx   pgrelay.Transaction
	}{
		{"a replay answered again by a FETCH", served(rowSeven[0], runStatement(runSQLFetch, 1, runHead(7, 0, 1)))},
		{"a header answered twice", served(rowSeven[0], runStatement(runSQLFetch, 1, runHead(7, -1, 0)))},
		{"a MOVE back", served(rowSeven[0], runStatement("move backward 1 in audit_projection_run_v1", 0), rowSeven[1])},
		{"a reselection of the row", served(rowSeven[0], runStatement("select id from audit where source_generation = $1 and at = $2 and id = $3", 1), rowSeven[1])},
		{"a second DECLARE", served(rowSeven[0], runStatement(runSQLDeclare, 0), rowSeven[1])},
		{"a FETCH whose rows have no kept head", served(runStatement(runSQLFetch, 3, runHead(7, -1, 0)))},
	} {
		if reads := resourceRunReads([]pgrelay.Transaction{c.tx}); reads.ok() {
			t.Errorf("%s reads %+v, ok; want a violation", c.name, reads)
		}
	}
	if reads := resourceRunReads(nil); reads.ok() {
		t.Error("no run read at all is no pass")
	}
	// The same rows in two run transactions are no repeat: each is its own source operation.
	if reads := resourceRunReads([]pgrelay.Transaction{served(rowSeven...), served(rowSeven...)}); !reads.ok() || reads.Runs != 2 {
		t.Errorf("two runs of the same rows read %+v, want both ok", reads)
	}
	// Row 7 is served and its run's cursor read row 8 after it; row 8's run ended with it.
	identity := func(id int64) audit.ProjectionIdentity {
		return audit.ProjectionIdentity{AuditID: id, At: time.UnixMicro(resourcePostgresEpochMicros).UTC()}
	}
	if s, open := resourceRunServedOpen([]pgrelay.Transaction{served(rowSeven...)}, identity(7)); !s || !open {
		t.Errorf("row 7 served %t with its run open %t, want both", s, open)
	}
	if s, open := resourceRunServedOpen([]pgrelay.Transaction{served(rowSeven...)}, identity(8)); !s || open {
		t.Errorf("row 8 served %t with its run open %t, want served and no FETCH after it", s, open)
	}
	if s, _ := resourceRunServedOpen([]pgrelay.Transaction{served(rowSeven...)}, identity(9)); s {
		t.Error("a row whose header no run answered is not served")
	}
	// A per-row fill moves back below a native row it already answered only on a replay.
	fill := func(sql string, rows int) pgrelay.Statement { return pgrelay.Statement{Conn: 5, SQL: sql, Rows: rows} }
	moves, back := resourceFillMovesBack([]pgrelay.Statement{
		fill("declare audit_projection_v1 scroll cursor without hold for select 1", 0), fill("fetch absolute 1 from audit_projection_v1", 1),
		fill("fetch forward 16 from audit_projection_v1", 16), fill("move absolute 30 in audit_projection_v1", 0), fill("fetch forward 16 from audit_projection_v1", 16),
		fill("move absolute 20 in audit_projection_v1", 0), fill("fetch forward 16 from audit_projection_v1", 16),
		fill(runSQLFetch, 256),
	})
	if moves != 2 || back != 1 {
		t.Errorf("the fill moved %d times, %d back; want two moves, the second back", moves, back)
	}
}

func TestAuditExportDrainOperationsCountEachPath(t *testing.T) {
	t.Parallel()
	batch := func(rows, runs, runRows, left, perRow int) map[string]any {
		return map[string]any{"rows": float64(rows), "source_fills": float64(rows + perRow), "window_calls": float64(2*rows + perRow),
			"discovery_reads": float64(2), "runs": float64(runs), "run_rows": float64(runRows), "run_rows_left": float64(left), "per_row_selections": float64(perRow)}
	}
	run := func(rows, left int, last int64) map[string]any {
		return map[string]any{"generation": "g", "rows": float64(rows), "rows_left": float64(left), "last_audit_id": float64(last), "success": true}
	}
	fill := func(id int64) map[string]any { return map[string]any{"audit_id": float64(id), "success": true} }
	const perRowDeclare = "declare audit_projection_v1 scroll cursor without hold for select 1"
	statements := []string{runSQLDeclare, runSQLDeclare, perRowDeclare, perRowDeclare, runSQLFetch}
	decoded := map[int64]int64{100: 8 << 20, 7: 4 << 10}
	size := func(_ string, id int64) int64 { return decoded[id] }
	above := map[int64]bool{100: true}
	c := exportDrainOperations([]map[string]any{batch(10, 2, 9, 1, 2)}, []map[string]any{run(0, 1, 100), run(9, 0, 9)}, []map[string]any{fill(100), fill(100)}, statements, above, size)
	if !c.Observed || !c.operations() || !c.paths(9, 1) || c.RunDeclares != 2 || c.PerRowDeclares != 2 || c.LeftRows != 1 || c.AboveLeft != 1 || c.AbovePerRow != 1 {
		t.Fatalf("a drain whose ordinary rows came through runs and whose one large row left for the per-row fill counts %+v; want its operations and paths", c)
	}
	if c.paths(10, 1) {
		t.Error("runs that served nine rows do not cover ten ordinary rows")
	}
	// An ordinary row that left a run, though within the bound, fails the paths.
	leftSmall := exportDrainOperations([]map[string]any{batch(10, 3, 8, 2, 3)}, []map[string]any{run(0, 1, 100), run(0, 1, 7), run(8, 0, 9)}, []map[string]any{fill(100), fill(7)}, statements, above, size)
	if leftSmall.paths(8, 1) || leftSmall.LeftBelowBound != 1 {
		t.Errorf("a row within the bound that left its run counts %+v; want the paths refused", leftSmall)
	}
	// A row above the bound that never left a run, or took no per-row fill, fails the paths.
	if kept := exportDrainOperations([]map[string]any{batch(10, 1, 10, 0, 0)}, []map[string]any{run(10, 0, 9)}, nil, statements, above, size); kept.paths(9, 1) {
		t.Errorf("a large row a run kept counts %+v; want the paths refused", kept)
	}
	if unfilled := exportDrainOperations([]map[string]any{batch(10, 2, 9, 1, 0)}, []map[string]any{run(0, 1, 100), run(9, 0, 9)}, nil, statements, above, size); unfilled.paths(9, 1) {
		t.Errorf("a large row that left its run and took no per-row fill counts %+v; want the paths refused", unfilled)
	}
	// More runs or per-row fills counted than DECLAREs seen, or no runs at all, fail the operations.
	if c := exportDrainOperations([]map[string]any{batch(10, 3, 9, 1, 2)}, nil, nil, statements, above, size); c.operations() {
		t.Errorf("three runs counted beside two run DECLAREs count %+v; want the operations refused", c)
	}
	if c := exportDrainOperations([]map[string]any{batch(10, 2, 9, 1, 3)}, nil, nil, statements, above, size); c.operations() {
		t.Errorf("three per-row fills counted beside two per-row DECLAREs count %+v; want the operations refused", c)
	}
	if c := exportDrainOperations([]map[string]any{batch(10, 0, 0, 0, 10)}, nil, nil, []string{perRowDeclare}, above, size); c.operations() {
		t.Errorf("a drain of per-row fills alone counts %+v; want the operations refused", c)
	}
	// A batch line without its run counters is no observation.
	partial := batch(10, 2, 9, 1, 2)
	delete(partial, "run_rows")
	if c := exportDrainOperations([]map[string]any{partial}, nil, nil, statements, above, size); c.Observed {
		t.Error("a batch line without run_rows is observed")
	}
}

func TestAuditExportRunDifferentialAndSlowedFixture(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name                string
		rows, inline, equal int
		throughRuns         bool
		want                auditStatus
	}{
		{"every run record equal to its per-row projection", 8, 8, 8, true, auditPass},
		{"one run record differing", 8, 8, 7, true, auditFail},
		{"a row not archived inline", 8, 7, 7, true, auditUnknown},
		{"rows a per-row fill served", 8, 8, 8, false, auditUnknown},
		{"no row at all", 0, 0, 0, true, auditUnknown},
	} {
		if got, why := exportRunBytesVerdict(c.rows, c.inline, c.throughRuns, c.equal); got != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got, why, c.want)
		}
	}
	at := time.Unix(1_800_000_000, 0)
	run := func(begin time.Duration, d time.Duration) pgrelay.Transaction {
		return runTransaction(at.Add(begin), d, runStatement(runSQLBegin, 0), runStatement(runSQLIdle, 0), runStatement(runSQLDeclare, 0), runStatement(runSQLFetch, 0), runStatement("commit", 0))
	}
	discovery := pgrelay.Transaction{Begin: at, End: at.Add(30 * time.Second), Statements: []pgrelay.Statement{runStatement("select g.state, c.phase, x from audit_generations g join audit_export_cursor c", 0)}}
	open := run(20*time.Second, 0)
	open.End = time.Time{}
	span, runs, longest := exportRunSpan([]pgrelay.Transaction{run(-time.Second, time.Second), run(0, 2*time.Second), discovery, run(3*time.Second, 2100*time.Millisecond), open}, at, at.Add(21*time.Second))
	if span != 21*time.Second || runs != 3 || longest != 2100*time.Millisecond {
		t.Errorf("the slowed runs span %v in %d runs, the longest %v; want 21s from the start on in 3 runs, the open one ending now, and the 2.1-s one longest", span, runs, longest)
	}
}
