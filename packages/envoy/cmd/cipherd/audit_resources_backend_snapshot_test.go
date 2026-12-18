//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

func TestResourceAttributionUnknownPreservesMeasurements(t *testing.T) {
	t.Parallel()
	// refusal names the step of resourceBackendReport that refuses a case's mutation. The log
	// costing and the row attribution are also run alone; the operation check has no function of
	// its own.
	type refusal int
	const (
		refusedByOperationCheck refusal = iota
		refusedByLogCosts
		refusedByAttribution
	)
	for _, c := range []struct {
		name    string
		mutate  func([]backendOperation, *resourceAttribution, *[]auditPGLog)
		refused refusal
		reason  string
	}{
		{"later log", func(_ []backendOperation, _ *resourceAttribution, logs *[]auditPGLog) {
			*logs = append(*logs, auditPGLog{PID: 103, At: (*logs)[0].At.Add(4 * time.Millisecond), Kind: "temp", Bytes: 31})
		}, refusedByLogCosts, "0 operation candidates"},
		{"later join", func(ops []backendOperation, _ *resourceAttribution, _ *[]auditPGLog) {
			ops[1].CloseOrdinal++
		}, refusedByAttribution, "no unique native row membership"},
		{"missing coverage", func(_ []backendOperation, a *resourceAttribution, _ *[]auditPGLog) {
			source := a.Sources[1]
			source.Native.DeclareOrdinal += 20
			source.Selected = []resourceRowIdentity{resourceIdentity(attributionIdentity(8, 1))}
			a.Sources = append(a.Sources, source)
		}, refusedByAttribution, "has no backend operation"},
		{"incomplete operation", func(ops []backendOperation, _ *resourceAttribution, _ *[]auditPGLog) {
			ops[1].End = time.Time{}
		}, refusedByOperationCheck, "lacks reset, end or memory-context observation"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			id := attributionIdentity(7, 1)
			first, last := attributionSingle(id, 111, 1, 0), attributionSingle(id, 112, 1, 20)
			at := first.Begin
			first.End, last.End = at.Add(3*time.Millisecond), at.Add(9*time.Millisecond)
			a := resourceFillObservations(attributionLog(
				attributionFill(id, 111, 1, first, 0, 1, true, true),
				attributionFill(id, 112, 1, last, 0, 1, true, true)), attributionTxs(first, last))
			measured := []backendOperation{
				{Serial: 1, Conn: first.Conn, PID: first.PID, DeclareOrdinal: 2, CloseOrdinal: 5, Begin: at.Add(100 * time.Microsecond), End: first.End, ResetOK: true, BaselineRSS: 10, VmHWM: 40},
				{Serial: 2, Conn: last.Conn, PID: last.PID, DeclareOrdinal: 22, CloseOrdinal: 25, Begin: at.Add(5 * time.Millisecond), End: last.End, ResetOK: true, BaselineRSS: 11, VmHWM: 41},
			}
			logs := []auditPGLog{
				{PID: first.PID, At: at, Kind: "temp", Bytes: 11},
				{PID: first.PID, At: at.Add(time.Millisecond), Kind: "memory-contexts", Bytes: 100},
				{PID: last.PID, At: at.Add(5 * time.Millisecond), Kind: "temp", Bytes: 17},
				{PID: last.PID, At: at.Add(6 * time.Millisecond), Kind: "memory-contexts", Bytes: 200},
			}
			boundary := resourceBackendBoundary(nil)
			pass, err := resourceBackendReport(measured, a, boundary, logs)
			if err != nil || pass["cumulative_backend_temp_bytes"] != int64(28) {
				t.Fatalf("complete measurement failed: %+v / %v", pass, err)
			}
			c.mutate(measured, &a, &logs)
			want := slices.Clone(measured)
			switch c.refused {
			case refusedByLogCosts:
				costed := slices.Clone(measured)
				if err := resourceBackendLogCosts(costed, a.Sources, boundary, logs); err == nil || !reflect.DeepEqual(costed, want) {
					t.Errorf("failed log attribution changed measured operations: %+v / %v", costed, err)
				}
			case refusedByAttribution:
				joined, rows, err := resourceBackendAttribution(measured, a, boundary)
				if err == nil || joined != nil || rows != nil {
					t.Errorf("failed row attribution returned a joined view: %+v / %+v / %v", joined, rows, err)
				}
			}
			got, err := resourceBackendReport(measured, a, boundary, logs)
			if err == nil || !strings.Contains(err.Error(), c.reason) || got["row_attribution"] != "UNKNOWN" {
				t.Fatalf("want UNKNOWN for %q, got %+v / %v", c.reason, got, err)
			}
			if !reflect.DeepEqual(measured, want) || !reflect.DeepEqual(got["operations"], want) {
				t.Fatalf("UNKNOWN published enriched measurements: got %+v, measured %+v, want %+v", got["operations"], measured, want)
			}
		})
	}
}

func TestResourceAttributionMeasurementEnd(t *testing.T) {
	t.Parallel()
	at := time.Unix(1800000000, 0)
	cut := at.Add(time.Second)
	type windowCase struct {
		sources []resourceSourceObservation
		txs     []pgrelay.Transaction
		ops     []backendOperation
	}
	for _, c := range []struct {
		name   string
		mutate func(*windowCase)
		reason string
	}{
		{"source after end", func(*windowCase) {}, ""},
		{"new connection after end", func(f *windowCase) {
			f.sources[1].Native.Conn = 9
			f.txs[1].Statements[0].Conn = 9
		}, ""},
		{"declaration at end", func(f *windowCase) {
			f.txs[1].Statements[0].Start = cut
		}, "has no backend operation"},
		{"cut gap remains covered", func(f *windowCase) {
			// The snapshot gains this statement only after the hook was removed.
			f.txs[1].Statements[0].Start = cut.Add(-time.Nanosecond)
		}, "has no backend operation"},
		{"new connection in cut gap", func(f *windowCase) {
			f.sources[1].Native.Conn = 9
			f.txs[1].Statements[0].Conn = 9
			f.txs[1].Statements[0].Start = cut.Add(-time.Nanosecond)
		}, "has no backend operation"},
		{"missing declaration in window", func(f *windowCase) {
			f.sources[1].Native.DeclareOrdinal = -1
			f.txs[1].Statements[0].Start = cut
		}, "DECLARE ordinal -1 has no backend operation"},
		{"operation outside window", func(f *windowCase) {
			s := f.sources[1].Native
			f.ops = append(f.ops, backendOperation{Serial: 2, Conn: s.Conn, PID: s.PID, DeclareOrdinal: s.DeclareOrdinal, CloseOrdinal: s.CloseOrdinal})
		}, "no unique native row membership"},
		{"row straddles end", func(f *windowCase) {
			f.sources[1].Selected = f.sources[0].Selected
		}, "both sides of the measurement boundary"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			first := resourceSourceObservation{
				resourceFillKey: resourceFillKey{Read: 121, Fill: 1}, Kind: "fill", Closed: true, Joined: true,
				Native:   resourceNativeOperation{Conn: 3, PID: 103, BeginOrdinal: 8, DeclareOrdinal: 10, CloseOrdinal: 15},
				Selected: []resourceRowIdentity{resourceIdentity(attributionIdentity(7, 1))},
			}
			last := first
			last.Read, last.Native.BeginOrdinal, last.Native.DeclareOrdinal, last.Native.CloseOrdinal = 122, 18, 20, 25
			last.Selected = []resourceRowIdentity{resourceIdentity(attributionIdentity(8, 1))}
			first.Begin, first.End = at, at.Add(500*time.Millisecond)
			last.Begin, last.End = cut.Add(time.Nanosecond), cut.Add(500*time.Millisecond)
			f := windowCase{
				sources: []resourceSourceObservation{first, last},
				txs: []pgrelay.Transaction{
					{Statements: []pgrelay.Statement{{Conn: 3, Ordinal: 10, Start: at}}},
					{Statements: []pgrelay.Statement{{Conn: 3, Ordinal: 20, Start: cut.Add(time.Nanosecond)}}},
				},
				ops: []backendOperation{{Serial: 1, Conn: 3, PID: 103, DeclareOrdinal: 10, CloseOrdinal: 15, Begin: first.Begin, End: first.End, ResetOK: true, MemoryContexts: 100, TemporaryBytes: 11}},
			}
			c.mutate(&f)
			boundary := resourceBackendBoundary([]pgrelay.Statement{{Conn: 3, Ordinal: 5}})
			boundary.CutAt = cut
			boundary.finish(f.txs)
			joined, rows, err := resourceBackendAttribution(f.ops, resourceAttribution{Sources: f.sources}, boundary)
			if c.reason == "" {
				if err != nil || len(rows) != 1 || len(joined) != 1 || rows[0].TemporaryBytes != 11 {
					t.Fatalf("post-cut source entered measurement: %+v / %+v / %v", joined, rows, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.reason) || joined != nil || rows != nil {
				t.Fatalf("want UNKNOWN for %q, got %+v / %+v / %v", c.reason, joined, rows, err)
			}
			report, reportErr := resourceBackendReport(f.ops, resourceAttribution{Sources: f.sources}, boundary, nil)
			if (reportErr == nil) != (c.reason == "") {
				t.Fatalf("window report lost its outcome: %+v / %v", report, reportErr)
			}
			if reportErr != nil && report["row_attribution"] != "UNKNOWN" {
				t.Fatalf("incomplete window lost its UNKNOWN evidence: %+v", report)
			}
			raw, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			var evidence struct {
				Before  map[int]int `json:"measurement_boundary"`
				Through map[int]int `json:"measurement_boundary_through"`
				CutAt   time.Time   `json:"measurement_cut_at"`
			}
			if err := json.Unmarshal(raw, &evidence); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(evidence.Before, boundary.Before) || !reflect.DeepEqual(evidence.Through, boundary.Through) || !evidence.CutAt.Equal(cut) {
				t.Fatalf("window provenance was not serialized: %s", raw)
			}
			reconstructed := resourceMeasurementBoundary{Before: evidence.Before, Through: evidence.Through, CutAt: evidence.CutAt}
			for _, source := range f.sources {
				if reconstructed.includes(source) != boundary.includes(source) {
					t.Fatalf("serialized boundary changed source membership: %s", raw)
				}
			}
		})
	}
}

func TestResourceAttributionSnapshot(t *testing.T) {
	t.Parallel()
	id := attributionIdentity(7, 1)
	for _, c := range []struct {
		name   string
		quiet  bool
		status auditStatus
	}{
		{"completed", true, auditPass},
		{"quiescence deadline", false, auditUnknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			fill := attributionSingle(id, 131, 1, 0)
			log := attributionLog(attributionFill(id, 131, 1, fill, 0, 1, true, true))
			a := resourceSnapshotAttribution(log, attributionTxs(fill), c.quiet)
			status, _ := a.selectionStatus()
			_, rewindKnown := resourceObservedRewind(resourceIdentity(id), a)
			if status != c.status || rewindKnown != c.quiet {
				t.Fatalf("snapshot quiescence lost its outcome: status=%s known=%t problems=%q", status, rewindKnown, a.Problems)
			}
			if !c.quiet && !slices.Contains(a.Problems, "source snapshot did not reach quiescence before the measurement deadline") {
				t.Fatalf("quiescence deadline lost its reason: %q", a.Problems)
			}
		})
	}
	for _, c := range []struct {
		name   string
		mutate func([]pgrelay.Transaction) []pgrelay.Transaction
		same   bool
	}{
		{"unchanged", func(txs []pgrelay.Transaction) []pgrelay.Transaction { return txs }, true},
		{"source added", func(txs []pgrelay.Transaction) []pgrelay.Transaction {
			return append(txs, attributionSingle(attributionIdentity(8, 1), 132, 1, 20).Transaction)
		}, false},
		{"source ended", func(txs []pgrelay.Transaction) []pgrelay.Transaction {
			txs[0].End = txs[0].End.Add(time.Millisecond)
			return txs
		}, false},
		{"source advanced", func(txs []pgrelay.Transaction) []pgrelay.Transaction {
			txs[0].Statements = append(txs[0].Statements, pgrelay.Statement{Ordinal: 99})
			return txs
		}, false},
		{"sampler added", func(txs []pgrelay.Transaction) []pgrelay.Transaction {
			return append(txs, pgrelay.Transaction{Statements: []pgrelay.Statement{{SQL: "select min(at) from (select at from audit"}}})
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			before := attributionTxs(attributionSingle(id, 131, 1, 0))
			after := c.mutate(attributionTxs(attributionSingle(id, 131, 1, 0)))
			if same := resourceSameSources(before, after); same != c.same {
				t.Fatalf("source snapshot coherence=%t, want %t", same, c.same)
			}
		})
	}
}

func TestResourceAttributionSnapshotReadiness(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		mutate func(*pgrelay.Transaction)
		ready  bool
	}{
		{"completed fill", func(*pgrelay.Transaction) {}, true},
		{"open fill", func(tx *pgrelay.Transaction) { tx.End = time.Time{} }, false},
		{"declaration inside copied hook", func(tx *pgrelay.Transaction) {
			tx.End, tx.Statements = time.Time{}, tx.Statements[:2]
		}, false},
		{"open sampler", func(tx *pgrelay.Transaction) {
			tx.End = time.Time{}
			tx.Statements = []pgrelay.Statement{{SQL: "select min(at) from (select at from audit"}}
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tx := attributionSingle(attributionIdentity(7, 1), 141, 1, 0).Transaction
			c.mutate(&tx)
			if ready := resourceSnapshotReady([]pgrelay.Transaction{tx}); ready != c.ready {
				t.Fatalf("source snapshot ready=%t, want %t for %s", ready, c.ready, c.name)
			}
		})
	}
}

func TestResourceAttributionPostCutBackendLogs(t *testing.T) {
	t.Parallel()
	at := time.Unix(1800000000, 0)
	cut := at.Add(3 * time.Millisecond)
	type logCase struct {
		attribution  resourceAttribution
		first, later *resourceSourceObservation
		sources      []*resourceSourceObservation
		ops          []backendOperation
		boundary     resourceMeasurementBoundary
		laterLog     *auditPGLog
	}
	for _, c := range []struct {
		name   string
		mutate func(*logCase)
		reason string
	}{
		{"completed source reuses PID", func(*logCase) {}, ""},
		{"precision overlaps measured operation", func(f *logCase) {
			f.first.End = at.Add(5500 * time.Microsecond)
			f.laterLog.At = at.Add(5 * time.Millisecond)
		}, "operation candidates at its timestamp precision"},
		{"precision straddles outside source start", func(f *logCase) {
			f.laterLog.At = at.Add(4 * time.Millisecond)
		}, "operation candidates at its timestamp precision"},
		{"missing source membership", func(f *logCase) {
			f.sources = []*resourceSourceObservation{f.first}
		}, "operation candidates at its timestamp precision"},
		{"unjoined source membership", func(f *logCase) {
			f.later.Joined = false
		}, "operation candidates at its timestamp precision"},
		{"ambiguous source membership", func(f *logCase) {
			f.sources = append(f.sources, f.later)
		}, "operation candidates at its timestamp precision"},
		{"source still open", func(f *logCase) {
			f.later.End, f.later.Closed = time.Time{}, false
		}, "lacks a unique bounded native operation"},
		{"source inside window lacks operation", func(f *logCase) {
			f.boundary.Through[3] = f.later.Native.DeclareOrdinal
			f.laterLog = nil
		}, "measured native source on connection 3 DECLARE ordinal 22 has no backend operation"},
		{"cut gap lacks operation", func(f *logCase) {
			f.boundary.finish([]pgrelay.Transaction{{Statements: []pgrelay.Statement{
				{Conn: 3, Ordinal: 2, Start: at},
				{Conn: 3, Ordinal: f.later.Native.DeclareOrdinal, Start: cut.Add(-time.Nanosecond)},
			}}})
			f.laterLog = nil
		}, "measured native source on connection 3 DECLARE ordinal 22 has no backend operation"},
		{"operation outside window", func(f *logCase) {
			f.ops = append(f.ops, backendOperation{Serial: 2, Conn: 3, PID: 103, DeclareOrdinal: 22, CloseOrdinal: 25, Begin: f.later.Begin, End: f.later.End, ResetOK: true, MemoryContexts: 200})
		}, "has no unique native row membership"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			first, later := attributionSingle(attributionIdentity(7, 1), 151, 1, 0), attributionSingle(attributionIdentity(8, 1), 152, 1, 20)
			first.Begin, first.End = at, at.Add(2*time.Millisecond)
			later.Begin, later.End = at.Add(4500*time.Microsecond), at.Add(9*time.Millisecond)
			for i := range later.Statements {
				later.Statements[i].Start = later.Begin
			}
			a := resourceFillObservations(attributionLog(
				attributionFill(attributionIdentity(7, 1), 151, 1, first, 0, 1, true, true),
				attributionFill(attributionIdentity(8, 1), 152, 1, later, 0, 1, true, true)), attributionTxs(first, later))
			if len(a.Problems) != 0 {
				t.Fatal(a.Problems)
			}
			boundary := resourceBackendBoundary(nil)
			boundary.CutAt = cut
			boundary.finish(attributionTxs(first, later))
			f := logCase{
				attribution: a,
				ops:         []backendOperation{{Serial: 1, Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5, Begin: at, End: first.End, ResetOK: true, BaselineRSS: 10, VmHWM: 40}},
				boundary:    boundary,
				laterLog:    &auditPGLog{PID: 103, At: at.Add(6 * time.Millisecond), Kind: "temp", Bytes: 999},
			}
			for _, source := range a.Sources {
				switch source.Read {
				case 151:
					f.first = &source
				case 152:
					f.later = &source
				}
			}
			if f.first == nil || f.later == nil {
				t.Fatal("missing named source observations")
			}
			f.sources = []*resourceSourceObservation{f.first, f.later}
			c.mutate(&f)
			f.attribution.Sources = f.attribution.Sources[:0]
			for _, source := range f.sources {
				f.attribution.Sources = append(f.attribution.Sources, *source)
			}
			measured := slices.Clone(f.ops)
			logs := []auditPGLog{
				{PID: 103, At: at, Kind: "temp", Bytes: 11},
				{PID: 103, At: at.Add(time.Millisecond), Kind: "memory-contexts", Bytes: 100},
			}
			if f.laterLog != nil {
				logs = append(logs, *f.laterLog)
			}
			report, err := resourceBackendReport(f.ops, f.attribution, f.boundary, logs)
			if c.reason == "" {
				if err != nil || report["cumulative_backend_temp_bytes"] != int64(11) {
					t.Fatalf("known post-cut cost corrupted the measured window: %+v / %v", report, err)
				}
				rows := report["rows"].([]resourceBackendRow)
				if len(rows) != 1 || rows[0].TemporaryBytes != 11 || rows[0].MemoryContexts != 100 || rows[0].Row != resourceIdentity(attributionIdentity(7, 1)) {
					t.Fatalf("post-cut source entered measured row costs: %+v", rows)
				}
			} else if err == nil || !strings.Contains(err.Error(), c.reason) || report["row_attribution"] != "UNKNOWN" || !reflect.DeepEqual(report["operations"], measured) {
				t.Fatalf("%s: want UNKNOWN for %q, got %+v / %v", c.name, c.reason, report, err)
			}
			if !reflect.DeepEqual(f.ops, measured) {
				t.Fatalf("log attribution changed the raw measurement: %+v, want %+v", f.ops, measured)
			}
		})
	}
}

// backendReportContainer is a PostgreSQL service whose log is log. It runs no command.
type backendReportContainer struct {
	testcontainers.Container
	log string
}

func (c backendReportContainer) GetContainerID() string { return "backend-report-fixture" }

func (c backendReportContainer) Logs(context.Context) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(c.log)), nil
}

// backendReportDB is a report connection whose every single-row read fails with err.
type backendReportDB struct {
	backendResourceDB
	err error
}

func (db backendReportDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return backendReportRow{db.err}
}

type backendReportRow struct{ err error }

func (row backendReportRow) Scan(...any) error { return row.err }

func TestResourceAttributionReportAfterAttribution(t *testing.T) {
	// Not parallel: the log capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	at := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	readErr := errors.New("report connection refused the temp_bytes read")
	r := newBackendResources(t, context.Background())
	defer r.cancel()
	r.service = backendReportContainer{log: at.Format("2006-01-02 15:04:05.000 MST") + " [103] LOG:  Grand total: 100 bytes in 5 blocks; 10 free (0 chunks); 90 used\n"}
	r.db = backendReportDB{err: readErr}
	r.operations = []backendOperation{{Serial: 1, Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5, Begin: at, End: at.Add(time.Second), ResetOK: true}}
	row := resourceIdentity(attributionIdentity(7, 1))
	source := resourceSourceObservation{
		Native:   resourceNativeOperation{Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5},
		Selected: []resourceRowIdentity{row},
		Kind:     "fill", Joined: true, Closed: true, Begin: at, End: at.Add(time.Second),
	}
	report, err := r.Report(context.Background(), resourceAttribution{Sources: []resourceSourceObservation{source}})
	if _, unknown := report["row_attribution"]; unknown || !errors.Is(err, readErr) {
		t.Fatalf("a failed read after attribution did not keep its error with the attributed report: %+v / %v", report, err)
	}
	rows, _ := report["rows"].([]resourceBackendRow)
	if len(rows) != 1 || rows[0].Row != row || rows[0].MemoryContexts != 100 {
		t.Fatalf("a failed read after attribution lost the attributed rows: %+v", report)
	}
}
