//go:build hotreadsprocess

package main

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type pageAccountingFailure struct{ Reason, Detail string }

func (f *pageAccountingFailure) Error() string { return f.Reason + ": " + f.Detail }
func pageAccountingRefuse(reason, format string, args ...any) error {
	return &pageAccountingFailure{reason, fmt.Sprintf(format, args...)}
}

type pageAccountingBatch struct {
	Selection  pgrelay.Execution   `json:"selection_execution"`
	Loading    []pgrelay.Execution `json:"loading_executions"`
	Unrelated  []pgrelay.Execution `json:"unrelated_executions"`
	Candidates []membershipListKey `json:"candidates"`
	Approvers  []string            `json:"approvers"`
}

// Inspect wire results, not a replay or the response's visible row count. Every
// execution of the page transaction must be accounted for, including retries.
func pageAccountingTrace(c pgrelay.Capture, limit int) (pageAccountingBatch, error) {
	var b pageAccountingBatch
	if c.Version != 1 || c.WindowStart == 0 || c.WindowEnd <= c.WindowStart || len(c.Issues) != 0 || len(c.Cancellations) != 0 {
		return b, pageAccountingRefuse("incomplete_trace", "capture window, protocol issue or cancellation")
	}
	var selections []pgrelay.Execution
	for _, x := range c.Executions {
		q := strings.ToLower(strings.TrimSpace(x.SQL))
		if strings.Contains(q, "with pending_generation as materialized") {
			selections = append(selections, x)
		}
	}
	if len(selections) != 1 {
		return b, pageAccountingRefuse("second_selection_batch", "selection executions=%d, want one", len(selections))
	}
	b.Selection = selections[0]
	x := b.Selection
	if x.Transaction == 0 || x.PID == 0 || x.Connection == 0 {
		return b, pageAccountingRefuse("snapshot", "missing transaction identity")
	}
	begins, commits := 0, 0
	for _, e := range c.Executions {
		if e.Connection != x.Connection || e.Transaction != x.Transaction {
			if strings.Contains(e.SQL, "where cr.id = any(") || strings.Contains(e.SQL, "pending_membership") {
				return b, pageAccountingRefuse("snapshot", "list SQL outside selection transaction")
			}
			b.Unrelated = append(b.Unrelated, e)
			continue
		}
		if e.Start <= c.WindowStart || e.Ready >= c.WindowEnd || e.End <= e.Start || e.Ready <= e.End || e.Skipped || e.ErrorCode != "" || e.Seal == "" || e.Seal != e.EvidenceSeal() {
			return b, pageAccountingRefuse("incomplete_trace", "unsealed, incomplete, failed or overlapping execution %d", e.ID)
		}
		q := strings.ToLower(strings.TrimSpace(e.SQL))
		switch {
		case q == "begin isolation level repeatable read read only":
			begins++
		case q == "commit":
			commits++
		case e.ID == x.ID:
		case strings.Contains(q, "where cr.id = any($1::text[])"):
			b.Loading = append(b.Loading, e)
		default:
			return b, pageAccountingRefuse("per_id_loading", "uncharged list-transaction SQL %q", e.SQL)
		}
	}
	if begins != 1 || commits != 1 {
		return b, pageAccountingRefuse("snapshot", "begin=%d commit=%d", begins, commits)
	}
	if len(x.Parameters) < 2 || len(x.OIDs) != len(x.Parameters) {
		return b, pageAccountingRefuse("bindings", "missing selector bindings")
	}
	types := pgtype.NewMap()
	format, ok := pgrelay.Format(x.ParameterFormats, 0, len(x.Parameters))
	if !ok || types.Scan(x.OIDs[0], format, x.Parameters[0], &b.Approvers) != nil {
		return b, pageAccountingRefuse("bindings", "cannot read approvers")
	}
	var size int64
	format, ok = pgrelay.Format(x.ParameterFormats, 1, len(x.Parameters))
	if !ok || types.Scan(x.OIDs[1], format, x.Parameters[1], &size) != nil || size != int64(limit+1) {
		return b, pageAccountingRefuse("candidate_row_trace", "internal candidate allowance=%d, want %d", size, limit+1)
	}
	if len(x.Results) != 1 || len(x.Results[0].Fields) != 5 {
		return b, pageAccountingRefuse("candidate_row_trace", "selector result shape")
	}
	seen := map[string]bool{}
	for _, row := range x.Results[0].Rows {
		if len(row) != 5 {
			return b, pageAccountingRefuse("candidate_row_trace", "selector row width")
		}
		var ready bool
		f := x.Results[0].Fields[1]
		if types.Scan(f.OID, f.Format, row[1], &ready) != nil || !ready {
			return b, pageAccountingRefuse("generation", "selector used an unready generation")
		}
		if row[2] == nil {
			continue
		}
		var key membershipListKey
		var family string
		for i, target := range map[int]any{2: &key.ID, 3: &key.CreatedAt, 4: &family} {
			f := x.Results[0].Fields[i]
			if types.Scan(f.OID, f.Format, row[i], target) != nil {
				return b, pageAccountingRefuse("candidate_row_trace", "cannot decode selector column %d", i)
			}
		}
		key.Expired = family == "expired"
		if key.ID == "" || seen[key.ID] {
			return b, pageAccountingRefuse("candidate_row_trace", "duplicate or empty candidate")
		}
		seen[key.ID] = true
		b.Candidates = append(b.Candidates, key)
	}
	if len(b.Candidates) > limit+1 || len(b.Candidates) > 101 {
		return b, pageAccountingRefuse("candidate_row_trace", "C=%d L=%d", len(b.Candidates), limit)
	}
	wantLoads := 0
	if len(b.Candidates) > 0 {
		wantLoads = 1
	}
	if len(b.Loading) != wantLoads {
		return b, pageAccountingRefuse("per_id_loading", "loading executions=%d, want %d", len(b.Loading), wantLoads)
	}
	if wantLoads == 1 {
		load := b.Loading[0]
		if len(load.OIDs) != 1 || len(load.Parameters) != 1 {
			return b, pageAccountingRefuse("bindings", "loader does not bind one candidate array")
		}
		var ids []string
		format, ok := pgrelay.Format(load.ParameterFormats, 0, 1)
		if !ok || types.Scan(load.OIDs[0], format, load.Parameters[0], &ids) != nil {
			return b, pageAccountingRefuse("bindings", "cannot read loader candidates")
		}
		want := pageAccountingIDs(b.Candidates)
		if !slices.Equal(ids, want) {
			return b, pageAccountingRefuse("candidate_row_trace", "loading ids do not equal distinct selected ids in order")
		}
		if x.End >= load.Start {
			return b, pageAccountingRefuse("snapshot", "loading began before selection rows closed")
		}
	}
	return b, nil
}

func pageAccountingIDs(keys []membershipListKey) []string {
	ids := make([]string, len(keys))
	for i, key := range keys {
		ids[i] = key.ID
	}
	return ids
}

// Decode with the captured OIDs, format vectors and NULL bytes. Prepare the
// unchanged SQL independently and require the server to infer those same OIDs.
// The shared envelope helper owns PREPARE/EXECUTE and the JSON envelope decoder.
func pageAccountingStatement(t testing.TB, tx pgx.Tx, x pgrelay.Execution) explaintest.Statement {
	t.Helper()
	if len(x.OIDs) != len(x.Parameters) {
		t.Fatal("incomplete parameter OIDs")
	}
	description, err := tx.Conn().Prepare(t.Context(), "", x.SQL)
	if err != nil || !slices.Equal(description.ParamOIDs, x.OIDs) {
		t.Fatal("captured SQL parameter types changed on replay")
	}
	statement := explaintest.Statement{SQL: x.SQL, Args: make([]any, len(x.Parameters))}
	types := tx.Conn().TypeMap()
	for i, value := range x.Parameters {
		format, ok := pgrelay.Format(x.ParameterFormats, i, len(x.Parameters))
		typ, exists := types.TypeForOID(x.OIDs[i])
		if !ok || !exists {
			t.Fatal("unknown captured parameter type/format")
		}
		if value == nil {
			continue
		}
		decoded, err := typ.Codec.DecodeValue(types, x.OIDs[i], format, value)
		if err != nil {
			t.Fatal("captured parameter cannot be decoded")
		}
		encoded, err := types.Encode(x.OIDs[i], format, decoded, make([]byte, 0))
		if err != nil || !pgrelay.EqualBytes(value, encoded) {
			t.Fatal("captured binding failed lossless OID/format/NULL roundtrip")
		}
		statement.Args[i] = decoded
	}
	return statement
}

type pageAccountingCount struct {
	C           int                    `json:"C"`
	Denominator int                    `json:"candidate_denominator"`
	S           float64                `json:"S"`
	H           float64                `json:"H"`
	T           float64                `json:"T"`
	Selection   explaintest.Envelope   `json:"selection"`
	Loading     []explaintest.Envelope `json:"loading"`
}

func pageAccountingValidate(a pageAccountingCount) error {
	for _, n := range []float64{a.S, a.H, a.T} {
		if math.IsNaN(n) || math.IsInf(n, 0) || n < 0 {
			return pageAccountingRefuse("evidence_counts", "invalid count")
		}
	}
	if a.C < 0 || a.C > 101 || a.Denominator != a.C {
		return pageAccountingRefuse("multiply_denominator", "C=%d denominator=%d", a.C, a.Denominator)
	}
	h := 0.0
	for _, envelope := range a.Loading {
		h += envelope.SharedBlocks()
	}
	if a.S != a.Selection.SharedBlocks() || a.H != h || a.T != a.S+a.H {
		return pageAccountingRefuse("drop_loading_from_total", "reported counts do not equal complete execution envelopes")
	}
	if a.C > 0 && (len(a.Loading) != 1 || a.Loading[0].SerializationFormat != "text") {
		return pageAccountingRefuse("drop_loading_from_total", "a nonempty batch requires one complete TEXT-serialized loading envelope")
	}
	if a.S >= 457 {
		return pageAccountingRefuse("selection_budget", "S=%.0f must be <457", a.S)
	}
	if a.H > 44*float64(a.C) || a.C == 0 && (a.H != 0 || len(a.Loading) != 0) {
		return pageAccountingRefuse("loading_budget", "C=%d H=%.0f must be <=44*C; C=0 executes no loading", a.C, a.H)
	}
	if a.T > 4900 {
		return pageAccountingRefuse("total_budget", "T=%.0f must be <=4900", a.T)
	}
	return nil
}
func pageAccountingReplay(t testing.TB, db *pgx.Conn, b pageAccountingBatch, mode string, warmups int) pageAccountingCount {
	t.Helper()
	tx, err := db.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	a := pageAccountingCount{C: len(b.Candidates), Denominator: len(b.Candidates)}
	a.Selection = explaintest.ExplainEnvelopeIn(t, t.Context(), tx, pageAccountingStatement(t, tx, b.Selection), mode, "text", warmups)
	for _, x := range b.Loading {
		a.Loading = append(a.Loading, explaintest.ExplainEnvelopeIn(t, t.Context(), tx, pageAccountingStatement(t, tx, x), mode, "text", warmups))
	}
	a.S = a.Selection.SharedBlocks()
	for _, envelope := range a.Loading {
		a.H += envelope.SharedBlocks()
	}
	a.T = a.S + a.H
	return a
}

func TestPageAccountingEvidenceControls(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		c      int
		s, h   float64
		reason string
	}{
		{"selection_456", 0, 456, 0, ""}, {"strict_selection_refuses_457", 0, 457, 0, "selection_budget"},
		{"loading_44C_C1", 1, 0, 44, ""}, {"strict_loading_refuses_44C_plus_1_C1", 1, 0, 45, "loading_budget"},
		{"loading_44C_C2", 2, 0, 88, ""}, {"strict_loading_refuses_44C_plus_1_C2", 2, 0, 89, "loading_budget"},
		{"maximum_4900", 101, 456, 4444, ""}, {"C_above_101", 102, 0, 0, "multiply_denominator"},
		{"zero_candidates_no_loading", 0, 2, 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			a := pageAccountingCount{C: row.c, Denominator: row.c, S: row.s, H: row.h, T: row.s + row.h, Selection: explaintest.Envelope{Root: explaintest.Buffers{SharedHitBlocks: row.s}}}
			if row.h > 0 {
				a.Loading = []explaintest.Envelope{{Root: explaintest.Buffers{SharedHitBlocks: row.h}, SerializationFormat: "text"}}
			}
			err := pageAccountingValidate(a)
			if row.reason == "" && err != nil || row.reason != "" && (err == nil || !strings.HasPrefix(err.Error(), row.reason+":")) {
				t.Fatalf("refusal=%v want %q", err, row.reason)
			}
			t.Logf("C=%d S=%.0f H=%.0f T=%.0f refusal=%v", a.C, a.S, a.H, a.T, err)
		})
	}
	for _, label := range []string{"drop_loading_from_total", "multiply_denominator", "zero_candidates_loading_sql", "missing_loading_phase", "unserialized_loading_phase"} {
		t.Run(label, func(t *testing.T) {
			a := pageAccountingCount{C: 1, Denominator: 1, S: 5, H: 44, T: 49, Selection: explaintest.Envelope{Root: explaintest.Buffers{SharedHitBlocks: 5}}, Loading: []explaintest.Envelope{{Root: explaintest.Buffers{SharedHitBlocks: 44}, SerializationFormat: "text"}}}
			switch label {
			case "drop_loading_from_total":
				a.T = a.S
			case "multiply_denominator":
				a.Denominator = 8
			case "missing_loading_phase":
				a.Loading = nil
				a.H = 0
				a.T = a.S
			case "unserialized_loading_phase":
				a.Loading[0].SerializationFormat = "none"
			case "zero_candidates_loading_sql":
				a.C = 0
				a.Denominator = 0
				a.H = 0
				a.T = a.S
				a.Loading = []explaintest.Envelope{{}}
			}
			if err := pageAccountingValidate(a); err == nil {
				t.Fatal("corrupt evidence accepted")
			} else {
				t.Log(err)
			}
		})
	}
}

// These are executed SQL mutations of the evidence validator's small protocol
// fixture, not a substitute for an actual-process or large-corpus result.
func TestPageAccountingTraceControls(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	relay, err := pgrelay.StartCapture(t, dsn, strings.TrimPrefix(u.Path, "/"))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := relay.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(t.Context(), raw)
	if err != nil {
		t.Fatal("connect owned trace fixture")
	}
	defer db.Close(context.WithoutCancel(t.Context()))
	const selection = `with pending_generation as materialized(select 1::bigint generation,true ready)
 select g.generation,g.ready,c.record_id,c.created_at,c.family from pending_generation g left join lateral(
 select repeat('a',64)record_id,now()created_at,'pending'::text family from unnest($1::text[])a(approver)limit $2)c on true`
	const loading = `select cr.id from unnest($1::text[])cr(id) where cr.id = any($1::text[])`
	for i, row := range []struct {
		name, reason            string
		selections, loads, size int
	}{
		{"ordinary", "", 1, 1, 2},
		{"second_selection_batch", "second_selection_batch", 2, 1, 2},
		{"per_id_loading", "per_id_loading", 1, 2, 2},
		{"missing_loading", "per_id_loading", 1, 0, 2},
		{"second_visible_lookahead", "candidate_row_trace", 1, 1, 3},
		{"artificial_small_batch", "candidate_row_trace", 1, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			begin, end := fmt.Sprintf("select 'trace-begin-%d'", i), fmt.Sprintf("select 'trace-end-%d'", i)
			if _, err := db.Exec(t.Context(), begin); err != nil {
				t.Fatal(err)
			}
			tx, err := db.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			for range row.selections {
				if _, err := tx.Exec(t.Context(), selection, []string{"trace@example.com"}, row.size); err != nil {
					t.Fatal(err)
				}
			}
			for range row.loads {
				if _, err := tx.Exec(t.Context(), loading, []string{strings.Repeat("a", 64)}); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(t.Context(), end); err != nil {
				t.Fatal(err)
			}
			window, err := relay.Snapshot().Window(begin, end)
			if err != nil {
				t.Fatal(err)
			}
			batch, err := pageAccountingTrace(window, 1)
			if row.reason == "" && err != nil || row.reason != "" && (err == nil || !strings.HasPrefix(err.Error(), row.reason+":")) {
				t.Fatalf("refusal=%v want %q", err, row.reason)
			}
			if row.reason == "" {
				for _, mode := range []string{"force_custom_plan", "force_generic_plan", "auto"} {
					counts := pageAccountingReplay(t, db, batch, mode, 0)
					if err := pageAccountingValidate(counts); err != nil {
						t.Fatal(err)
					}
					t.Logf("captured_binding_replay mode=%s C=%d S=%.0f H=%.0f T=%.0f", mode, counts.C, counts.S, counts.H, counts.T)
				}
			}
			t.Logf("executed_sql_control=%s distinct_candidates=%d refusal=%v", row.name, len(batch.Candidates), err)
		})
	}
}
