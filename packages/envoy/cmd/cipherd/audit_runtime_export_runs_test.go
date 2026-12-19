//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// exportRunRow is one ordinary row of the run differential: its kind, the request and grant it
// names (nil for none), and its detail and facts as JSON text (nil facts for SQL NULL).
type exportRunRow struct {
	kind           string
	request, grant *string
	detail         string
	facts          *string
}

// exportRunRows are the ordinary rows the tested broker exports through runs for
// run-bytes-identical: a release's ids beside its reason and facts, nested objects and arrays,
// control and HTML escapes, multi-byte text, JSON null facts beside SQL NULL ones, empty objects
// and arrays, and a caller text holding an AWS-shaped token the projection redacts.
func exportRunRows() []exportRunRow {
	request, grant := uuid.NewString(), uuid.NewString()
	return []exportRunRow{
		{kind: string(audit.KindGrantUsed), request: &request, grant: &grant, detail: `{"reason":"routine release","names":["alpha","beta"]}`, facts: new(`{"person":"ada@example.com","secrets":["ALPHA"]}`)},
		{kind: "legacy.kind", detail: `{"a":{"b":[{"c":[1,2.50,{"d":null,"e":[[],{}]}]}]},"z":[true,false]}`},
		{kind: "legacy.kind", detail: `"\b\f\n\r\t\"\\<>&\u2028\u2029\u0001 end"`, facts: new(`{"reason":"tab\there <&>"}`)},
		{kind: "legacy.kind", detail: `{"snow":"雪🙂 é ü","雪":"🙂"}`},
		{kind: "legacy.kind", detail: `{"facts":"json null"}`, facts: new("null")},
		{kind: "legacy.kind", detail: `{"facts":"sql null"}`},
		{kind: "legacy.kind", detail: `{}`, facts: new(`{"empty":{},"list":[]}`)},
		{kind: "legacy.kind", detail: `{"reason":"token ` + exportAWSShape + ` end"}`, facts: new(`{}`)},
	}
}

// exportRunBytesVerdict judges run-bytes-identical from one differential: every row archived
// inline, the rows served by the tested broker's runs and by none of its per-row fills, and how
// many archived records equal the per-row projection the driver computed for the same row. A
// differential whose rows were not all archived inline, or not all through runs, compared no run
// with the per-row path: UNKNOWN.
func exportRunBytesVerdict(rows, inline int, throughRuns bool, identical int) (auditStatus, string) {
	switch {
	case rows == 0 || inline != rows:
		return auditUnknown, "the tested broker did not archive every differential row inline"
	case !throughRuns:
		return auditUnknown, "the differential rows did not all come through the tested broker's runs"
	case identical == rows:
		return auditPass, ""
	}
	return auditFail, "an archived run record differs from the per-row projection of its row"
}

// exportRunBytes is run-bytes-identical's differential: the tested broker exports exportRunRows,
// committed at once, through its runs, and the driver, compiled from the head, projects each same
// row through the per-row path (store.NewAuditProjection) on the scenario database. Each archived
// record's bytes must equal that projection's; a control patches only the broker. The evidence
// keeps counts.
func exportRunBytes(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	tx, err := r.db.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var identities []audit.ProjectionIdentity
	var cursors []audit.Cursor
	for _, row := range exportRunRows() {
		var g, xid string
		var identity audit.ProjectionIdentity
		if err := tx.QueryRow(r.ctx, `insert into audit(kind,request_id,grant_id,actor,detail,facts) values($1,$2::text::uuid,$3::text::uuid,'audit-runtime',$4::text::jsonb,$5::text::jsonb)
			returning source_generation::text,xact_id::text,id,at`, row.kind, row.request, row.grant, row.detail, row.facts).Scan(&g, &xid, &identity.AuditID, &identity.At); err != nil {
			t.Fatal("insert a run differential row: ", err)
		}
		generation, err := audit.ParseSourceGeneration(g)
		if err != nil {
			t.Fatal(err)
		}
		xact, err := strconv.ParseUint(xid, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		identity.SourceGeneration, identity.At = [16]byte(generation), identity.At.UTC()
		identities = append(identities, identity)
		cursors = append(cursors, audit.Cursor{Generation: generation, Phase: audit.CursorXact, XactID: xact, AuditID: identity.AuditID})
	}
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.start(0, true, false)
	delivered := r.await(cursors[len(cursors)-1])
	records := exportRecords(t, r.storage)
	st, err := store.Open(r.ctx, r.dsn)
	if err != nil {
		t.Fatal("open the scenario database for the per-row projection: ", err)
	}
	defer st.Close()
	buf := make([]byte, 8<<20)
	inline, identical := 0, 0
	var projected int64
	ids := map[int64]bool{}
	for i, identity := range identities {
		ids[identity.AuditID] = true
		row, found := exportFind(records, cursors[i])
		if !found || row.Record.Form != "inline" {
			continue
		}
		inline++
		want := exportPerRowProjection(t, r.ctx, st, identity, buf)
		projected += int64(len(want))
		if bytes.Equal(row.Record.Row, want) {
			identical++
		}
	}
	// The rows came through runs: the tested broker's runs served at least as many rows, the relay
	// saw a run's DECLARE, and no per-row fill of the broker named one of these rows.
	log := r.brokers[0].p.Log()
	served, perRow, declares := 0, 0, 0
	for _, line := range recordsWith(log, "audit projection run", nil) {
		if n, _ := line["rows"].(float64); line["success"] == true {
			served += int(n)
		}
	}
	for _, line := range recordsWith(log, "audit projection fill", nil) {
		if id, _ := line["audit_id"].(float64); ids[int64(id)] {
			perRow++
		}
	}
	for _, s := range r.relays[0].Statements() {
		if strings.HasPrefix(sourceSQL(s.SQL), "declare "+auditRunCursor+" ") {
			declares++
		}
	}
	throughRuns := declares > 0 && served >= len(identities) && perRow == 0
	status, why := exportRunBytesVerdict(len(identities), inline, throughRuns, identical)
	observed := map[string]any{"rows": len(identities), "delivered": delivered, "inline_records": inline, "byte_identical": identical, "per_row_projected_bytes": projected,
		"run_declares": declares, "run_rows_served": served, "per_row_fills_of_these_rows": perRow, "failed_round_classes": r.failedRoundClasses()}
	if status == auditUnknown {
		x.unknown("run-bytes-identical", "ordinary-rows-run-versus-per-row", why)
		return
	}
	x.judge("run-bytes-identical", "ordinary-rows-run-versus-per-row", status == auditPass, "every ordinary row the tested broker archived through a run equals, byte for byte, the per-row projection of the same row", observed)
}

// exportPerRowProjection is identity's whole projection through the per-row path, each caller
// fill at most len(buf) bytes, as the exporter's per-row fills read it.
func exportPerRowProjection(t *testing.T, ctx context.Context, st *store.Store, identity audit.ProjectionIdentity, buf []byte) []byte {
	t.Helper()
	p, err := store.NewAuditProjection(st, audit.ProjectionVersion1, identity, audit.Redactor{})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for {
		n, done, err := p.Window(ctx, buf)
		if err != nil {
			t.Fatalf("the per-row projection of audit row %d: %v", identity.AuditID, err)
		}
		out.Write(buf[:n])
		if done {
			return out.Bytes()
		}
	}
}

// exportLongRunRows and exportLongRunFetchDelay make the run fixture long enough to pass ten
// seconds: 2,000 ordinary rows of 26 native rows each, about 200 FETCH FORWARD statements of 256
// native rows, each held this long at the relay, so one run over them all would stay open for
// about 30 seconds.
const (
	exportLongRunRows       = 2000
	exportLongRunFetchDelay = 150 * time.Millisecond
)

// exportLongRuns is the run premise fixture: exportLongRunRows ordinary rows committed at once
// and every run FETCH FORWARD held exportLongRunFetchDelay at the relay. The head's row and time
// limits end each run at a row boundary, so every run, discovery and sampler transaction is held
// to the ten-second premise as in the drain; a run with no limit stays open past it. A fixture
// whose runs did not span more than ten seconds proves nothing here: UNKNOWN.
func exportLongRuns(t *testing.T, x *exportRun) {
	r := newExportRig(t, x, "")
	expected := r.append(exportLongRunRows, 0, "long-run-")
	var slowed atomic.Int32
	stop := r.relays[0].Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		if _, ok := exportAbsolute(s.SQL, "fetch forward ", " from "+auditRunCursor); !ok {
			return pgrelay.Steering{}
		}
		slowed.Add(1)
		hold := make(chan struct{})
		time.AfterFunc(exportLongRunFetchDelay, func() { close(hold) })
		return pgrelay.Steering{Hold: hold}
	})
	start := time.Now()
	r.start(0, true, false)
	delivered := r.await(expected[len(expected)-1])
	stop()
	auditWait(10*time.Second, func() bool {
		for _, tx := range r.relays[0].Transactions() {
			if !tx.Begin.Before(start) && sourceKindOf(tx) != "" && tx.End.IsZero() {
				return false
			}
		}
		return true
	})
	span, runs, longest := exportRunSpan(r.relays[0].Transactions(), start, time.Now())
	observed := map[string]any{"rows": len(expected), "delivered": delivered, "failed_round_classes": r.failedRoundClasses(), "slowed_fetches": slowed.Load(),
		"fetch_delay_ms": exportLongRunFetchDelay.Milliseconds(), "run_transactions": runs, "run_span_seconds": span.Seconds(), "longest_run_seconds": longest.Seconds()}
	if !delivered || span <= 10*time.Second {
		for _, p := range []string{"source-xact-within-premise", "source-xact-no-xid"} {
			x.unknown(p, "slowed-run-fixture", "the slowed run fixture did not deliver, or its runs did not span more than ten seconds")
		}
		return
	}
	x.e.record("", "slowed-run-fixture", auditPass, "the slowed run fixture's runs span more than ten seconds", observed)
	r.assertPremise("slowed-run-fixture", start, nil, "run", "discovery")
}

// exportRunSpan is, over the run transactions of txs that began at or after since, the time from
// the first one's BEGIN to the last one's end (now for one not ended), how many there were, and
// the longest of them.
func exportRunSpan(txs []pgrelay.Transaction, since, now time.Time) (span time.Duration, runs int, longest time.Duration) {
	var first, last time.Time
	for _, tx := range txs {
		if tx.Begin.Before(since) || sourceKindOf(tx) != "run" {
			continue
		}
		runs++
		end := tx.End
		if end.IsZero() {
			end = now
		}
		if first.IsZero() || tx.Begin.Before(first) {
			first = tx.Begin
		}
		if end.After(last) {
			last = end
		}
		longest = max(longest, end.Sub(tx.Begin))
	}
	return last.Sub(first), runs, longest
}
