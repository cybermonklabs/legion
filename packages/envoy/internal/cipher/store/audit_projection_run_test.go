package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runFetch is a run's one kind of read: FETCH FORWARD of a count from its own cursor.
var runFetch = regexp.MustCompile(`^fetch forward (\d+) from ` + auditProjectionRunCursor + `$`)

// runDeclare is the one DECLARE a run's transaction sends.
const runDeclare = "declare " + auditProjectionRunCursor + " no scroll cursor without hold for " + auditProjectionRunSourceSQL

// runConfig is one way to read rows through runs: FETCHes of at most fetchRows native rows, pure
// windows of at most pure bytes, caller fills of fill bytes, and the run's row and time limits,
// each 0 for its default (fill: 8 MiB, the archive's record budget).
type runConfig struct {
	fetchRows, pure, fill, maxRows int
	maxTime                        time.Duration
}

// runRead is what readRuns read: each row's projection, the rows that left their run with the
// per-row fills each of those took, and every run it opened, each closed.
type runRead struct {
	rows      [][]byte
	left      []int
	leftFills []int
	runs      []*AuditProjectionRun
}

// readRuns reads every row of identities, in order, through runs over them, as the exporter does:
// a row its run does not serve starts a new run from that row, and a row that left its run is
// read whole through the per-row fill (read). Once every run is closed the work pool holds no
// connection.
func (h *projectionHarness) readRuns(identities []audit.ProjectionIdentity, c runConfig) runRead {
	h.t.Helper()
	ctx := context.Background()
	fill := cmp.Or(c.fill, 8<<20)
	buf := make([]byte, fill)
	var out runRead
	var run *AuditProjectionRun
	closeRun := func() {
		if run == nil {
			return
		}
		if err := run.Close(ctx); err != nil {
			h.t.Fatalf("close a run: %v", err)
		}
		run = nil
	}
	for i, identity := range identities {
		var row *AuditProjectionRunRow
		for row == nil {
			fresh := run == nil
			if fresh {
				r, err := NewAuditProjectionRun(h.st, audit.ProjectionVersion1, identities[i:])
				if err != nil {
					h.t.Fatal(err)
				}
				r.fetchRows, r.pureWindow, r.maxRows, r.maxTime = c.fetchRows, c.pure, c.maxRows, c.maxTime
				run = r
				out.runs = append(out.runs, r)
			}
			got, err := run.Row(identity)
			switch {
			case errors.Is(err, ErrAuditProjectionRunEnded) && !fresh:
				closeRun()
			case err != nil:
				h.t.Fatalf("row %d (audit row %d) from a run (%+v): %v", i, identity.AuditID, c, err)
			default:
				row = got
			}
		}
		var b bytes.Buffer
		for {
			n, done, err := row.Window(ctx, buf)
			if errors.Is(err, ErrAuditProjectionRunLeft) {
				if b.Len() != 0 || n != 0 {
					h.t.Fatalf("row %d left its run after %d bytes of it", i, b.Len()+n)
				}
				got, fills, _ := h.read(identity, 0, 0, fill)
				out.left = append(out.left, i)
				out.leftFills = append(out.leftFills, len(fills))
				b.Write(got)
				break
			}
			if err != nil {
				h.t.Fatalf("row %d (audit row %d) through a run (%+v): %v", i, identity.AuditID, c, err)
			}
			if n == 0 && !done {
				h.t.Fatalf("row %d: a run's fill made no progress", i)
			}
			b.Write(buf[:n])
			if done {
				break
			}
		}
		out.rows = append(out.rows, b.Bytes())
	}
	closeRun()
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		h.t.Fatal(err)
	}
	if acquired := work.Stat().AcquiredConns(); acquired != 0 {
		h.t.Fatalf("every run is closed, but the work pool holds %d connections", acquired)
	}
	return out
}

// runBytes is a row's decoded source bytes as a run bounds them, read from the native helper by
// the admin store: a span record for each span row and every payload byte.
func (h *projectionHarness) runBytes(id int64) int64 {
	h.t.Helper()
	var spans, payload int64
	if err := h.admin.Pool.QueryRow(context.Background(), `select count(*), coalesce(sum(octet_length(p.data)), 0)::bigint
		from audit a cross join lateral audit_projection_spans_v1(a.xact_id, a.kind, a.enrollment_id, a.request_id, a.grant_id,
			a.actor, a.detail, a.facts) p
		where a.id = $1 and p.record_kind = 1`, id).Scan(&spans, &payload); err != nil {
		h.t.Fatal(err)
	}
	return spans*auditProjectionRunSpanBytes + payload
}

// natives is how many native rows the helper answers for audit row id: its header and its spans.
func (h *projectionHarness) natives(id int64) int64 {
	h.t.Helper()
	counts, _ := h.header(id)
	total := int64(1)
	for _, count := range counts {
		total += count
	}
	return total
}

// requireRunTransactions holds every source transaction the trace recorded to its kind's
// statement list: a run's BEGIN READ ONLY, the idle bound, its one DECLARE of the NO SCROLL
// cursor, FETCH FORWARD only, CLOSE and COMMIT; a per-row fill's as before. It answers how many of
// each there were.
func (h *projectionHarness) requireRunTransactions() (runs, fills int) {
	h.t.Helper()
	for i, tx := range h.trace.fills() {
		var lines []string
		for _, statement := range tx {
			lines = append(lines, statement.sql)
			if statement.pid != tx[0].pid || statement.err != nil {
				h.t.Fatalf("source transaction %d: %q ran on backend %d with %v", i+1, statement.sql, statement.pid, statement.err)
			}
		}
		n := len(tx)
		declare, labelled := "", false
		if n >= 3 {
			declare, labelled = projectionUnlabelledSQL(tx[2].sql)
		}
		if labelled && declare == runDeclare {
			valid := n >= 6 && tx[0].sql == fillBegin && tx[1].sql == boundIdleSource &&
				tx[n-2].sql == "close "+auditProjectionRunCursor && tx[n-1].sql == "commit"
			for _, statement := range tx[3 : n-2] {
				valid = valid && runFetch.MatchString(statement.sql)
			}
			if !valid {
				h.t.Fatalf("run transaction %d sent %q; want BEGIN READ ONLY, the idle bound, the one DECLARE of the run's NO SCROLL cursor, FETCH FORWARD only, CLOSE and COMMIT", i+1, lines)
			}
			runs++
			continue
		}
		valid := n >= 7 && labelled && tx[0].sql == fillBegin && tx[1].sql == boundIdleSource &&
			declare == "declare "+auditProjectionCursor+" scroll cursor without hold for "+auditProjectionSourceSQL
		if !valid {
			h.t.Fatalf("source transaction %d sent %q; want a run's or a per-row fill's", i+1, lines)
		}
		fills++
	}
	return runs, fills
}

// projectionUnlabelledSQL removes only the canonical numeric operation identity.
// A missing or malformed suffix fails its original closed-list assertion.
func projectionUnlabelledSQL(sql string) (string, bool) {
	base, tail, found := strings.Cut(sql, " /* audit_projection_read ")
	if !found || !strings.HasSuffix(tail, " */") {
		return sql, false
	}
	readWord, fillWord, found := strings.Cut(strings.TrimSuffix(tail, " */"), " ")
	read, readErr := strconv.ParseUint(readWord, 10, 64)
	fill, fillErr := strconv.Atoi(fillWord)
	if !found || readErr != nil || fillErr != nil || read == 0 || fill < 0 || projectionStatement(base, read, fill) != sql {
		return sql, false
	}
	return base, true
}

// runFetched is the native rows the FETCHes of runs answered among the relay's statements from
// mark on, and whether any statement moved a run's cursor (a per-row fill moves its own).
func (h *projectionHarness) runFetched(mark int) (rows int, moved bool) {
	for _, statement := range h.relay.Statements()[mark:] {
		if runFetch.MatchString(statement.SQL) {
			rows += statement.Rows
		}
		moved = moved || strings.HasPrefix(statement.SQL, "move ") && strings.HasSuffix(statement.SQL, " "+auditProjectionRunCursor)
	}
	return rows, moved
}

// TestAuditProjectionRunMatchesThePerRowFill projects one set of rows through runs and through
// the per-row fill, and every row's bytes are the same: small rows, nested ones, control and
// HTML escapes, multi-byte text, JSON null facts beside SQL NULL ones, empty objects and arrays,
// the redaction and number corpus, a row whose decoded source is exactly the run bound and one a
// byte over it, a compressible row small on disk and four times the bound decoded, and a row of
// many spans and no payload above the bound. Each of those three, and no other row, leaves its
// run and takes the per-row fill once. The runs read with their defaults, with FETCHes of one,
// three, five and 16 native rows, pure windows of 7 bytes, caller fills of 4 KiB (a run then ends
// before a fill returns short of its row's end), a run of two rows and a run whose time is up at
// once. Every transaction a run opens holds BEGIN READ ONLY, the idle bound, its DECLARE, FETCH
// FORWARD only, CLOSE and COMMIT, and none moves a cursor.
func TestAuditProjectionRunMatchesThePerRowFill(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	corpus := projectionCorpus(t)
	request, grant := uuid.NewString(), uuid.NewString()
	small := sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test", request: &request, grant: &grant,
		detail: `{"reason":"routine release","names":["alpha","beta"]}`, facts: new(`{"person":"ada@example.com","secrets":["ALPHA"]}`)}
	shapes := []sourceRow{
		small,
		{kind: "legacy.kind", actor: "broker:test", detail: `{"a":{"b":[{"c":[1,2.50,{"d":null,"e":[[],{}]}]}]},"z":[true,false]}`},
		{kind: "legacy.kind", actor: "broker:test", detail: `"\b\f\n\r\t\"\\<>&\u2028\u2029\u0001 end"`, facts: new(`{"reason":"tab\there <&>"}`)},
		{kind: "legacy.kind", actor: "broker:test", detail: `{"snow":"雪🙂 é ü","雪":"🙂"}`},
		{kind: "legacy.kind", actor: "broker:test", detail: `{"facts":"json null"}`, facts: new("null")},
		{kind: "legacy.kind", actor: "broker:test", detail: `{"facts":"sql null"}`},
		{kind: "legacy.kind", actor: "broker:test", detail: `{}`, facts: new(`{"empty":{},"list":[]}`)},
	}
	var identities []audit.ProjectionIdentity
	for _, row := range append(shapes, corpus...) {
		identities = append(identities, h.insert(row))
	}

	// A row whose facts hold one string of n bytes: one payload piece while n is at most 256 KiB,
	// so its decoded bytes grow by n and its span count stays.
	padded := func(n int64) sourceRow {
		return sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"reason":"padded"}`, facts: new(`{"pad":"` + strings.Repeat("u", int(n)) + `"}`)}
	}
	probe := h.insert(padded(1))
	exact := 1 + auditProjectionRunRowBytes - h.runBytes(probe.AuditID)
	atBound, over := h.insert(padded(exact)), h.insert(padded(exact+1))
	if got := h.runBytes(atBound.AuditID); got != auditProjectionRunRowBytes {
		t.Fatalf("the row at the bound decodes to %d run bytes; want %d", got, auditProjectionRunRowBytes)
	}
	if got := h.runBytes(over.AuditID); got != auditProjectionRunRowBytes+1 {
		t.Fatalf("the row over the bound decodes to %d run bytes; want %d", got, auditProjectionRunRowBytes+1)
	}
	compressible := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: `{"reason":"compressible"}`,
		facts: new(`{"note":"` + strings.Repeat("a", 4*auditProjectionRunRowBytes) + `"}`)})
	var stored int64
	if err := h.admin.Pool.QueryRow(context.Background(), `select pg_column_size(facts) from audit where id = $1`, compressible.AuditID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored >= auditProjectionRunRowBytes || h.runBytes(compressible.AuditID) <= auditProjectionRunRowBytes {
		t.Fatalf("the compressible row is stored in %d bytes and decodes to %d; want it below the bound on disk and above it decoded", stored, h.runBytes(compressible.AuditID))
	}
	wide := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: "[" + strings.Repeat("null,", 3999) + "null]"})
	if h.runBytes(wide.AuditID) <= auditProjectionRunRowBytes {
		t.Fatal("the row of many spans is not above the bound")
	}
	identities = append(identities, probe, atBound, over, h.insert(shapes[1]), compressible, h.insert(small), wide, h.insert(shapes[3]))
	leaves := []int64{over.AuditID, compressible.AuditID, wide.AuditID}

	want := make([][]byte, len(identities))
	for i, identity := range identities {
		want[i], _, _ = h.read(identity, 0, 0, 8<<20)
	}
	for _, c := range []runConfig{
		{},
		{fetchRows: 1, pure: 7},
		{fetchRows: 3, fill: 4 << 10},
		{fetchRows: 16, maxRows: 2},
		{fetchRows: 5, maxTime: time.Nanosecond},
	} {
		h.trace.reset()
		mark := len(h.relay.Statements())
		got := h.readRuns(identities, c)
		for i := range identities {
			if !bytes.Equal(got.rows[i], want[i]) {
				t.Fatalf("%+v: row %d (audit row %d) through runs is %d bytes\n%.300s\nwant the per-row fill's %d bytes\n%.300s",
					c, i, identities[i].AuditID, len(got.rows[i]), got.rows[i], len(want[i]), want[i])
			}
		}
		var left []int64
		for _, i := range got.left {
			left = append(left, identities[i].AuditID)
		}
		if !slices.Equal(left, leaves) {
			t.Fatalf("%+v: audit rows %v left their runs; want %v, the rows above the bound", c, left, leaves)
		}
		if c.fill == 0 {
			for i, fills := range got.leftFills {
				if fills != 1 {
					t.Fatalf("%+v: audit row %d took %d per-row fills after it left its run; want one", c, left[i], fills)
				}
			}
		}
		runs, fills := h.requireRunTransactions()
		if runs != len(got.runs) {
			t.Fatalf("%+v: %d runs, but the trace holds %d run transactions", c, len(got.runs), runs)
		}
		if _, moved := h.runFetched(mark); moved {
			t.Fatalf("%+v: a statement moved a cursor", c)
		}
		leftRows, ended := 0, map[string]int{}
		for _, run := range got.runs {
			leftRows += run.left
			ended[run.ended]++
		}
		if leftRows != len(leaves) || ended[runEndedLeft] < len(leaves) {
			t.Fatalf("%+v: the runs counted %d rows that left them and ended %v; want %d, each ending its run", c, leftRows, ended, len(leaves))
		}
		t.Logf("%+v: %d runs ended %v, %d run transactions, %d per-row fills", c, len(got.runs), ended, runs, fills)
	}
}

// TestAuditProjectionRunReadsEachRowOnceInOneReadOnlyTransaction reads the corpus and a row whose
// unfinished PEM header runs past the projection's lookahead, which ends a pure Window early and
// is replayed by the next, through one run with pure windows of 7 bytes. The run is one READ ONLY
// transaction on one backend: BEGIN, the idle bound, its DECLARE, FETCH FORWARD only, CLOSE and
// COMMIT, with no transaction ID and a 30-second idle bound at its DECLARE and its CLOSE, while
// the session's own stays the URL's 0. Its FETCHes answer each row's native rows once, the
// header and every span, and no more, though its pure Window calls replay; every row's bytes are
// the per-row fill's. Afterwards its backend is idle outside a transaction and the work pool
// holds no connection.
func TestAuditProjectionRunReadsEachRowOnceInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newProjectionHarness(t)
	corpus := projectionCorpus(t)
	encoded, err := json.Marshal("-----BEGIN " + strings.Repeat("A ", 12<<10) + "x")
	if err != nil {
		t.Fatal(err)
	}
	var identities []audit.ProjectionIdentity
	for _, row := range corpus {
		identities = append(identities, h.insert(row))
	}
	replayed := h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded)})
	identities = append(identities, replayed)
	for _, row := range corpus[:5] {
		identities = append(identities, h.insert(row))
	}
	want := make([][]byte, len(identities))
	natives := int64(0)
	for i, identity := range identities {
		var p *AuditProjection
		want[i], _, p = h.read(identity, 0, 0, 8<<20)
		if identity == replayed && p.windows <= p.fills {
			t.Fatalf("the per-row read of the replayed row made %d pure Window calls in %d fills: the fixture holds no replay", p.windows, p.fills)
		}
		natives += h.natives(identity.AuditID)
	}

	probes := h.probeFills(auditProjectionRunCursor)
	h.trace.reset()
	mark := len(h.relay.Statements())
	run, err := NewAuditProjectionRun(h.st, audit.ProjectionVersion1, identities)
	if err != nil {
		t.Fatal(err)
	}
	run.pureWindow = 7
	buf := make([]byte, 8<<20)
	windows := 0
	for i, identity := range identities {
		row, err := run.Row(identity)
		if err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
		n, done, err := row.Window(ctx, buf)
		if err != nil || !done || !bytes.Equal(buf[:n], want[i]) {
			t.Fatalf("row %d through the run: %d bytes, done %t, %v; want the per-row fill's %d bytes, done", i, n, done, err, len(want[i]))
		}
		windows += row.PureWindowCalls()
	}
	if err := run.Close(ctx); err != nil {
		t.Fatal(err)
	}
	h.trace.setStart(nil)

	runs, fills := h.requireRunTransactions()
	if runs != 1 || fills != 0 {
		t.Fatalf("the run took %d run transactions and %d per-row fills; want one transaction", runs, fills)
	}
	tx := h.trace.fills()[0]
	pid := tx[0].pid
	if run.rows != len(identities) || run.left != 0 || run.ended != runEndedRows || windows <= len(identities) {
		t.Fatalf("the run served %d rows, %d left, ended %q, in %d pure Window calls; want %d rows served, none left, ended %q, and replays", run.rows, run.left, run.ended, windows, len(identities), runEndedRows)
	}
	fetched, moved := h.runFetched(mark)
	if int64(fetched) != natives || moved {
		t.Fatalf("the run's FETCHes answered %d native rows (moved: %t); want each row's %d native rows once and no MOVE", fetched, moved, natives)
	}
	if len(*probes) != 1 {
		t.Fatalf("%d probes of the run; want one", len(*probes))
	}
	if probe := (*probes)[0]; probe.pid != pid || !probe.ended || probe.xidAtStart || probe.xidAtEnd || probe.idleAtStart != "30s" || probe.idleAtEnd != "30s" {
		t.Fatalf("the run's probe read %+v; want backend %d, no transaction ID and an idle timeout of 30s at its DECLARE and its CLOSE", probe, pid)
	}
	if state := h.backendState(pid); state != "idle" {
		t.Fatalf("after the run its backend %d is %q; want idle, outside any transaction", pid, state)
	}
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := work.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var session string
	if err := conn.QueryRow(context.WithValue(ctx, traceProbe{}, true), `select current_setting('idle_in_transaction_session_timeout')`).Scan(&session); err != nil || session != "0" {
		t.Fatalf("after the run its session's idle_in_transaction_session_timeout is %q, %v; want the URL's 0", session, err)
	}
	conn.Release()
	t.Logf("%d rows, %d native rows, in %d statements and %d pure Window calls", len(identities), natives, len(tx), windows)
}

// TestAuditProjectionRunEndsAtItsRowAndTimeLimits reads six rows of one shape through runs whose
// limits a test lowers. A run of two rows reads two and ends, its cursor through them, and the
// next row opens the next run. A run whose time is up at once, reading one native row per FETCH,
// ends after its first row. One whose time is up at once, reading a row and a half in its first
// FETCH, reads the rest of the second row with a FETCH of exactly what remains of it, ends at that
// row's boundary, and serves both rows. In each, the runs' FETCHes answer every row's native rows
// once, and every row's bytes are the per-row fill's.
func TestAuditProjectionRunEndsAtItsRowAndTimeLimits(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	var identities []audit.ProjectionIdentity
	for i := range 6 {
		identities = append(identities, h.insert(sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test",
			detail: fmt.Sprintf(`{"reason":"row %d","names":["alpha","beta"]}`, i), facts: new(`{"person":"ada@example.com"}`)}))
	}
	natives := h.natives(identities[0].AuditID)
	want := make([][]byte, len(identities))
	for i, identity := range identities {
		if h.natives(identity.AuditID) != natives {
			t.Fatal("the rows are not of one shape")
		}
		want[i], _, _ = h.read(identity, 0, 0, 8<<20)
	}
	half := natives / 2
	for _, limit := range []struct {
		name    string
		c       runConfig
		runs    int
		ended   string
		closing int64
	}{
		{"two rows", runConfig{maxRows: 2}, 3, runEndedRows, 0},
		{"time up, one native row a FETCH", runConfig{fetchRows: 1, maxTime: time.Nanosecond}, 6, runEndedTime, 0},
		{"time up, a row and a half a FETCH", runConfig{fetchRows: int(natives + half), maxTime: time.Nanosecond}, 3, runEndedTime, natives - half},
	} {
		h.trace.reset()
		mark := len(h.relay.Statements())
		got := h.readRuns(identities, limit.c)
		for i := range identities {
			if !bytes.Equal(got.rows[i], want[i]) {
				t.Fatalf("%s: row %d through runs differs from the per-row fill's", limit.name, i)
			}
		}
		if len(got.runs) != limit.runs || len(got.left) != 0 {
			t.Fatalf("%s: %d runs, %d rows left; want %d runs and none left", limit.name, len(got.runs), len(got.left), limit.runs)
		}
		for i, run := range got.runs {
			last := i == len(got.runs)-1
			if run.rows != len(identities)/limit.runs || run.ended != limit.ended && !(last && run.ended == runEndedRows) {
				t.Fatalf("%s: run %d served %d rows and ended %q; want %d rows, ended %q", limit.name, i, run.rows, run.ended, len(identities)/limit.runs, limit.ended)
			}
		}
		if runs, _ := h.requireRunTransactions(); runs != limit.runs {
			t.Fatalf("%s: %d run transactions; want %d", limit.name, runs, limit.runs)
		}
		fetched, moved := h.runFetched(mark)
		if int64(fetched) != natives*int64(len(identities)) || moved {
			t.Fatalf("%s: the runs' FETCHes answered %d native rows (moved: %t); want each row's %d once", limit.name, fetched, moved, natives)
		}
		if limit.closing > 0 {
			closings := 0
			for _, statement := range h.relay.Statements()[mark:] {
				if statement.SQL == "fetch forward "+strconv.FormatInt(limit.closing, 10)+" from "+auditProjectionRunCursor {
					closings++
				}
			}
			if closings == 0 {
				t.Fatalf("%s: no run read the rest of its last row with a FETCH of exactly the %d native rows left", limit.name, limit.closing)
			}
		}
	}
}

// TestAuditProjectionRunSourceErrorFailsTheRun fails a run's FETCH FORWARD after its first row was
// projected, while it reads its second, a row below the run bound: once with the relay's own
// error in place of the answer's end, once by losing the connection. The second row's fill
// answers an error, never the end of input nor a row that left, and no byte; its next call and the
// run's next row answer the error too. The first case's ROLLBACK is confirmed and its connection
// goes back to the pool idle outside a transaction; the second's connection is discarded and its
// backend leaves no transaction behind. A new run then reads the rest of the rows identical to the
// per-row fill.
func TestAuditProjectionRunSourceErrorFailsTheRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newProjectionHarness(t)
	var identities []audit.ProjectionIdentity
	for i := range 4 {
		identities = append(identities, h.insert(sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test",
			detail: fmt.Sprintf(`{"reason":"row %d","names":["alpha","beta","gamma"]}`, i), facts: new(`{"person":"ada@example.com"}`)}))
	}
	want := make([][]byte, len(identities))
	for i, identity := range identities {
		want[i], _, _ = h.read(identity, 0, 0, 8<<20)
	}
	work, err := h.st.WorkPool(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []struct {
		name  string
		steer pgrelay.Steering
		kept  bool
	}{
		{"a FETCH answered with an error", pgrelay.Steering{Fail: &pgrelay.Fault{Rows: 3}}, true},
		{"a FETCH whose connection is lost", pgrelay.Steering{Lose: pgrelay.LoseAfterSend}, false},
	} {
		t.Run(mode.name, func(t *testing.T) {
			h := h.in(t)
			h.trace.reset()
			run, err := NewAuditProjectionRun(h.st, audit.ProjectionVersion1, identities)
			if err != nil {
				t.Fatal(err)
			}
			run.fetchRows = 8
			buf := make([]byte, 8<<20)
			first, err := run.Row(identities[0])
			if err != nil {
				t.Fatal(err)
			}
			if n, done, err := first.Window(ctx, buf); err != nil || !done || !bytes.Equal(buf[:n], want[0]) {
				t.Fatalf("the run's first row: %d bytes, done %t, %v; want the per-row fill's", n, done, err)
			}
			var armed atomic.Bool
			armed.Store(true)
			stop := h.relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
				if runFetch.MatchString(s.SQL) && armed.CompareAndSwap(true, false) {
					return mode.steer
				}
				return pgrelay.Steering{}
			})
			defer stop()
			second, err := run.Row(identities[1])
			if err != nil {
				t.Fatal(err)
			}
			for i := range buf {
				buf[i] = 0xff
			}
			n, done, err := second.Window(ctx, buf)
			if armed.Load() {
				t.Fatal("the run sent no FETCH for its second row")
			}
			if err == nil || errors.Is(err, io.EOF) || errors.Is(err, ErrAuditProjectionRunLeft) || errors.Is(err, ErrAuditProjectionRunEnded) || n != 0 || done {
				t.Fatalf("the second row's fill answered %d bytes, done %t, %v; want an operational error and no byte", n, done, err)
			}
			if bytes.IndexFunc(buf, func(r rune) bool { return r != 0 }) >= 0 {
				t.Fatal("the failed fill left bytes in the caller's buffer")
			}
			var pgErr *pgconn.PgError
			if mode.kept && (!errors.As(err, &pgErr) || pgErr.Code != pgrelay.FaultCode) {
				t.Fatalf("the failed fill answered %v; want the relay's error, SQLSTATE %s", err, pgrelay.FaultCode)
			}
			if again, againDone, againErr := second.Window(ctx, buf); againErr == nil || again != 0 || againDone {
				t.Fatalf("the call after the failed fill answered %d bytes, done %t, %v; want the error again", again, againDone, againErr)
			}
			if _, err := run.Row(identities[2]); err == nil || errors.Is(err, ErrAuditProjectionRunEnded) {
				t.Fatalf("the failed run handed out its next row: %v; want the run's error", err)
			}
			if err := run.Close(ctx); err != nil {
				t.Fatalf("close the failed run: %v", err)
			}
			if run.ended != runEndedError {
				t.Fatalf("the failed run ended %q; want %q", run.ended, runEndedError)
			}
			tx := h.trace.fills()[0]
			pid := tx[0].pid
			last := tx[len(tx)-1]
			if mode.kept {
				if last.sql != "rollback" || last.err != nil {
					t.Fatalf("the failed run ended with %q (%v); want a confirmed ROLLBACK", last.sql, last.err)
				}
				if stat := work.Stat(); stat.TotalConns() != 1 || stat.IdleConns() != 1 {
					t.Fatalf("after the confirmed ROLLBACK the work pool holds %d connections, %d idle; want its one, idle", stat.TotalConns(), stat.IdleConns())
				}
				if state := h.backendState(pid); state != "idle" {
					t.Fatalf("after the failed run its backend %d is %q; want idle, outside any transaction", pid, state)
				}
			} else {
				if total := work.Stat().TotalConns(); total != 0 {
					t.Fatalf("the work pool still holds %d connections after the one the run lost", total)
				}
				testwait.Eventually(t, "the lost run's backend gone or idle outside a transaction", func() bool {
					state := h.backendState(pid)
					return state == "" || state == "idle"
				})
			}
			t.Logf("the failed fill answered: %v", err)
			got := h.readRuns(identities[1:], runConfig{})
			for i := range got.rows {
				if !bytes.Equal(got.rows[i], want[i+1]) {
					t.Fatalf("the retry's row %d differs from the per-row fill's", i+1)
				}
			}
		})
	}
}

// TestAuditProjectionRunCancelRollsBackAndKeepsAConfirmedConnection cancels the context of a
// run's fill of its second row, after its first row was projected, while the FETCH that reads
// that row's end is active: the server's incremental sort then runs the helper for the next row,
// an 8-MiB scalar beside a detail nested 10,001 deep. The run sends a native cancel request, rolls
// back within pgmigrate.LockTimeout of the cancellation and answers the context's error and no
// byte; the connection, its ROLLBACK confirmed, goes back to the work pool idle outside a
// transaction. A new run then reads the rows, the large one through its per-row fill, identical to
// the per-row fill.
func TestAuditProjectionRunCancelRollsBackAndKeepsAConfirmedConnection(t *testing.T) {
	t.Parallel()
	h := newProjectionHarness(t)
	scalar := rewindScalar()
	encoded, err := json.Marshal(scalar)
	if err != nil {
		t.Fatal(err)
	}
	deep := strings.Repeat("[", 10_001) + strings.Repeat("]", 10_001)
	// Each small row is over the 32 native rows an incremental sort gathers before it looks past
	// a group, so the server reaches the large row only while the run reads the second row's end.
	names := `["` + strings.Join(strings.Split(strings.Repeat("n", 24), ""), `","`) + `"]`
	identities := []audit.ProjectionIdentity{
		h.insert(sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test", detail: `{"reason":"first","names":` + names + `}`}),
		h.insert(sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test", detail: `{"reason":"second","names":` + names + `}`}),
		h.insert(sourceRow{kind: "legacy.kind", actor: "broker:test", detail: string(encoded), facts: &deep}),
	}
	for _, identity := range identities[:2] {
		if natives := h.natives(identity.AuditID); natives <= 40 {
			t.Fatalf("a small row has %d native rows; want more than 40", natives)
		}
	}
	want := make([][]byte, len(identities))
	for i, identity := range identities {
		want[i], _, _ = h.read(identity, 0, 0, 16<<20)
	}
	h.trace.reset()
	run, err := NewAuditProjectionRun(h.st, audit.ProjectionVersion1, identities)
	if err != nil {
		t.Fatal(err)
	}
	run.fetchRows = 4
	buf := make([]byte, 8<<20)
	first, err := run.Row(identities[0])
	if err != nil {
		t.Fatal(err)
	}
	if n, done, err := first.Window(context.Background(), buf); err != nil || !done || !bytes.Equal(buf[:n], want[0]) {
		t.Fatalf("the run's first row: %d bytes, done %t, %v; want the per-row fill's", n, done, err)
	}
	pid := h.trace.fills()[0][0].pid
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var cancelled time.Time
	observed := make(chan error, 1)
	go func() {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			var active bool
			if err := h.admin.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity
				where pid = $1 and state = 'active' and query like 'fetch forward %')`, int64(pid)).Scan(&active); err != nil {
				observed <- err
				return
			}
			if active {
				cancelled = time.Now()
				cancel()
				observed <- nil
				return
			}
			time.Sleep(time.Millisecond)
		}
		observed <- errors.New("no FETCH of the run was seen active")
	}()
	second, err := run.Row(identities[1])
	if err != nil {
		t.Fatal(err)
	}
	n, done, err := second.Window(ctx, buf)
	returned := time.Now()
	if watchErr := <-observed; watchErr != nil {
		t.Fatal(watchErr)
	}
	if !errors.Is(err, context.Canceled) || errors.Is(err, io.EOF) || n != 0 || done {
		t.Fatalf("the cancelled fill answered %d bytes, done %t, %v; want context.Canceled and no byte", n, done, err)
	}
	if took := returned.Sub(cancelled); took > pgmigrate.LockTimeout {
		t.Fatalf("the cancelled fill returned %s after the cancellation; want within pgmigrate.LockTimeout, %s", took, pgmigrate.LockTimeout)
	}
	if err := run.Close(context.Background()); err != nil {
		t.Fatalf("close the cancelled run: %v", err)
	}
	tx := h.trace.fills()[0]
	if last := tx[len(tx)-1]; last.sql != "rollback" || last.err != nil {
		t.Fatalf("the cancelled run ended with %q (%v); want a confirmed ROLLBACK", last.sql, last.err)
	}
	t.Logf("the fill returned %s after the cancellation with: %v", returned.Sub(cancelled), err)
	work, err := h.st.WorkPool(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stat := work.Stat(); stat.TotalConns() != 1 || stat.IdleConns() != 1 {
		t.Fatalf("after the cancelled run the work pool holds %d connections, %d idle; want its one connection kept, idle", stat.TotalConns(), stat.IdleConns())
	}
	if state := h.backendState(pid); state != "idle" {
		t.Fatalf("after the cancelled run its backend %d is %q; want idle, outside any transaction", pid, state)
	}
	got := h.readRuns(identities, runConfig{fill: 16 << 20})
	for i := range identities {
		if !bytes.Equal(got.rows[i], want[i]) {
			t.Fatalf("after the cancellation row %d through runs differs from the per-row fill's", i)
		}
	}
	if !slices.Equal(got.left, []int{2}) {
		t.Fatalf("rows %v left their runs; want the large row alone", got.left)
	}
}

// TestAuditProjectionRunAnswersAMissingRow runs over three identities, the middle one naming no
// audit row: the first and last are served, identical to the per-row fill, and the middle one's
// fill answers ErrAuditProjectionRowMissing and no byte, as the per-row fill does, and fails no
// other row.
func TestAuditProjectionRunAnswersAMissingRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newProjectionHarness(t)
	first := h.insert(sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test", detail: `{"reason":"first"}`})
	last := h.insert(sourceRow{kind: string(audit.KindGrantUsed), actor: "broker:test", detail: `{"reason":"last"}`})
	missing := first
	missing.AuditID = last.AuditID + 1000
	identities := []audit.ProjectionIdentity{first, missing, last}
	want := map[int64][]byte{}
	for _, identity := range []audit.ProjectionIdentity{first, last} {
		want[identity.AuditID], _, _ = h.read(identity, 0, 0, 4096)
	}
	run, err := NewAuditProjectionRun(h.st, audit.ProjectionVersion1, identities)
	if err != nil {
		t.Fatal(err)
	}
	buf := bytes.Repeat([]byte{0xff}, 4096)
	for i, identity := range identities {
		row, err := run.Row(identity)
		if err != nil {
			t.Fatalf("row %d: %v", i, err)
		}
		n, done, err := row.Window(ctx, buf)
		if identity == missing {
			if !errors.Is(err, ErrAuditProjectionRowMissing) || n != 0 || done || !bytes.Equal(buf, make([]byte, len(buf))) {
				t.Fatalf("the missing row answered %d bytes, done %t, %v; want ErrAuditProjectionRowMissing and a cleared buffer", n, done, err)
			}
			continue
		}
		if err != nil || !done || !bytes.Equal(buf[:n], want[identity.AuditID]) {
			t.Fatalf("row %d through the run: %d bytes, done %t, %v; want the per-row fill's", i, n, done, err)
		}
	}
	if err := run.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if run.rows != 2 || run.ended != runEndedRows {
		t.Fatalf("the run served %d rows and ended %q; want 2, %q", run.rows, run.ended, runEndedRows)
	}
}
