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
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"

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

func TestResourceAttributionCut(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name          string
		hook, sampler bool
		reason        string
	}{
		{"drains callbacks and sampler", true, true, ""},
		{"callback deadline", false, true, "callbacks did not finish"},
		{"sampler deadline", true, false, "sampler did not stop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				stops, cancels := 0, 0
				cancelledWithHook := false
				r := &backendResources{t: t, done: make(chan struct{}), boundary: resourceBackendBoundary(nil)}
				r.stop = func() { stops++ }
				r.cancel = func() {
					r.mu.Lock()
					cancelledWithHook = cancelledWithHook || r.hooks != 0
					r.mu.Unlock()
					cancels++
					if c.sampler && cancels == 1 {
						close(r.done)
					}
				}
				if !r.enterHook(pgrelay.StatementStart{}, false) {
					t.Fatal("open window refused its callback")
				}
				hookDone := make(chan struct{})
				defer func() { <-hookDone }()
				go func() {
					defer close(hookDone)
					time.Sleep(time.Second)
					if c.hook {
						r.mu.Lock()
						r.hooks--
						r.mu.Unlock()
					}
				}()
				start := time.Now()
				r.Cut(start.Add(2 * time.Second))
				if r.enterHook(pgrelay.StatementStart{}, false) {
					t.Fatal("a hook copied before stop was admitted after the cut")
				}
				if stops != 1 || cancels != 1 || r.cutAt.IsZero() || !r.cut {
					t.Fatalf("cut did not stop observation: stops=%d cancels=%d cut=%t at=%v", stops, cancels, r.cut, r.cutAt)
				}
				if c.reason == "" {
					if r.err != "" || cancelledWithHook || time.Since(start) < time.Second {
						t.Fatalf("cut did not drain its admitted callback before cancellation: elapsed=%v cancelled_with_hook=%t error=%q", time.Since(start), cancelledWithHook, r.err)
					}
					r.Cut(start.Add(2 * time.Second))
					if stops != 1 {
						t.Fatalf("cut removed its hook more than once: %d", stops)
					}
				} else {
					if !strings.Contains(r.err, c.reason) {
						t.Fatalf("an incomplete cut lost its UNKNOWN reason: got %q, want %q", r.err, c.reason)
					}
					report, err := r.Report(context.Background(), resourceAttribution{})
					if err == nil || !strings.Contains(err.Error(), c.reason) || report["row_attribution"] != "UNKNOWN" || time.Since(start) != 2*time.Second {
						t.Fatalf("an incomplete cut did not record UNKNOWN at its deadline: %+v / %v, elapsed=%v", report, err, time.Since(start))
					}
				}
				finished, cutAt := time.Now(), r.cutAt
				r.Cut(finished.Add(time.Hour))
				r.Close()
				r.Close()
				if time.Now() != finished || stops != 1 || cancels != 1 || r.cutAt != cutAt {
					t.Fatalf("repeated Cut/Cleanup renewed observation: elapsed=%v stops=%d cancels=%d at=%v", time.Since(finished), stops, cancels, r.cutAt)
				}
			})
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

// backendSnapshotContainer answers only the observation commands, without starting a process.
type backendSnapshotContainer struct {
	testcontainers.Container
	t *testing.T
}

func (c backendSnapshotContainer) GetContainerID() string { return "backend-snapshot-fixture" }

func (c backendSnapshotContainer) Exec(_ context.Context, argv []string, _ ...tcexec.ProcessOption) (int, io.Reader, error) {
	switch {
	case len(argv) == 3 && argv[0] == "sh" && strings.Contains(argv[2], "clear_refs"):
		return 0, strings.NewReader("reset=0\n"), nil
	case slices.Equal(argv, []string{"cat", "/proc/103/status"}):
		return 0, strings.NewReader("VmRSS:\t10 kB\nVmHWM:\t40 kB\nRssAnon:\t20 kB\nRssShmem:\t5 kB\n"), nil
	default:
		c.t.Fatalf("unexpected backend observation command: %q", argv)
		return 0, nil, nil
	}
}

// backendSnapshotBlockedContainer holds observation I/O through the cut and releases its answer
// only after Cleanup, so the callback must not query the closed report connection.
type backendSnapshotBlockedContainer struct {
	backendSnapshotContainer
	entered, cancelled chan struct{}
	release            <-chan struct{}
}

func (c backendSnapshotBlockedContainer) Exec(ctx context.Context, argv []string, opts ...tcexec.ProcessOption) (int, io.Reader, error) {
	c.entered <- struct{}{}
	select {
	case <-ctx.Done():
		c.cancelled <- struct{}{}
		<-c.release
		return 0, nil, ctx.Err()
	case <-c.release:
		// The failure path also releases an Exec given a context that Cut cannot cancel.
		return c.backendSnapshotContainer.Exec(ctx, argv, opts...)
	}
}

// backendSnapshotHeldStatusContainer answers as backendSnapshotContainer does, but holds the one
// read that takes the token the test puts in hold, as a sampler read still in flight at the cut.
// That read answers what the test sends on fail, or its context's error once Cut cancels it.
type backendSnapshotHeldStatusContainer struct {
	backendSnapshotContainer
	hold, entered chan struct{}
	fail          chan error
}

func (c backendSnapshotHeldStatusContainer) Exec(ctx context.Context, argv []string, opts ...tcexec.ProcessOption) (int, io.Reader, error) {
	select {
	case <-c.hold:
	default:
		return c.backendSnapshotContainer.Exec(ctx, argv, opts...)
	}
	c.entered <- struct{}{}
	select {
	case <-ctx.Done():
		return 0, nil, ctx.Err()
	case err := <-c.fail:
		return 0, nil, err
	}
}

type backendSnapshotDB struct {
	backendResourceDB
	t             *testing.T
	reads, closes int
	order         *[]string
}

func (db *backendSnapshotDB) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	if db.closes != 0 || sql != "select pg_log_backend_memory_contexts($1)" || !reflect.DeepEqual(args, []any{int32(103)}) {
		db.t.Fatalf("unexpected completion query: closed=%d sql=%q args=%v", db.closes, sql, args)
	}
	db.reads++
	*db.order = append(*db.order, "completion query")
	return backendSnapshotRow{}
}

func (db *backendSnapshotDB) Close(ctx context.Context) error {
	if ctx.Err() == nil {
		db.t.Error("report connection close outlived the cancelled observation context")
	}
	db.closes++
	*db.order = append(*db.order, "connection close")
	return nil
}

type backendSnapshotRow struct{}

func (backendSnapshotRow) Scan(dest ...any) error {
	*dest[0].(*bool) = true
	return nil
}

func TestResourceAttributionOpenSourceCompletion(t *testing.T) {
	// Not parallel: the observation capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	for _, c := range []struct {
		name string
		// sql is the statement that completes the open source; empty, the source never completes.
		sql string
	}{
		{"close " + auditFillCursor, "close " + auditFillCursor},
		{"rollback", "rollback"},
		{"missing completion", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var order []string
				db := &backendSnapshotDB{t: t, order: &order}
				ctx, cancel := context.WithCancel(context.Background())
				r := &backendResources{
					t: t, ctx: ctx, service: backendSnapshotContainer{t: t}, db: db,
					current: map[uint32]int{}, done: make(chan struct{}), boundary: resourceBackendBoundary(nil),
				}
				r.stop = func() {
					r.mu.Lock()
					defer r.mu.Unlock()
					if c.sql != "" && (r.operations[0].End.IsZero() || r.operations[0].CloseOrdinal != 5 || len(r.current) != 0 || r.hooks != 0) {
						t.Error("hook detached before the admitted source completed")
					}
					order = append(order, "hook detach")
				}
				r.cancel = func() {
					order = append(order, "sampler stop")
					cancel()
					close(r.done)
				}
				declare := pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 2, SQL: "declare " + auditFillCursor + " scroll cursor"}
				r.steer(ctx, declare)
				if len(r.operations) != 1 || len(r.current) != 1 || r.hooks != 0 {
					t.Fatalf("DECLARE did not admit an open source: %+v / %v / hooks=%d", r.operations, r.current, r.hooks)
				}
				start := time.Now()
				go func() {
					time.Sleep(time.Second)
					r.mu.Lock()
					cutting, detached := r.cut, r.detached
					r.mu.Unlock()
					if !cutting || detached {
						t.Error("Cut detached instead of draining the already-open source")
					}
					// A copied DECLARE must not admit a second source while the first drains.
					late := declare
					late.Ordinal = 22
					r.steer(ctx, late)
					if c.sql != "" {
						r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: c.sql})
					}
				}()
				r.Cut(start.Add(2 * time.Second))
				if len(r.operations) != 1 || db.closes != 0 {
					t.Fatalf("Cut admitted a late source or closed the report connection: %+v / closes=%d", r.operations, db.closes)
				}
				op := r.operations[0]
				source := resourceSourceObservation{
					Native:   resourceNativeOperation{Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5},
					Selected: []resourceRowIdentity{resourceIdentity(attributionIdentity(7, 1))},
					Kind:     "fill", Joined: true, Closed: true, Begin: op.Begin, End: start.Add(time.Second + time.Millisecond),
				}
				r.boundary.finish([]pgrelay.Transaction{{Statements: []pgrelay.Statement{{Conn: 3, Ordinal: 2, Start: op.Begin}}}})
				logs := []auditPGLog{{PID: 103, At: start.Add(time.Second), Kind: "memory-contexts", Bytes: 100}}
				report, err := resourceBackendReport(r.operations, resourceAttribution{Sources: []resourceSourceObservation{source}}, r.boundary, logs)
				if c.sql == "" {
					if r.err == "" || !op.End.IsZero() || err == nil || report["row_attribution"] != "UNKNOWN" || time.Since(start) != 2*time.Second {
						t.Fatalf("missing source end did not remain UNKNOWN at the original deadline: %+v / %v / %q / elapsed=%v", report, err, r.err, time.Since(start))
					}
					if !slices.Equal(order, []string{"hook detach", "sampler stop"}) {
						t.Fatalf("missing completion invented observations: %v", order)
					}
				} else {
					if r.err != "" || err != nil || op.End.IsZero() || op.CloseOrdinal != 5 || db.reads != 1 || len(r.current) != 0 {
						t.Fatalf("Cut lost the admitted source completion: op=%+v report=%+v error=%v cut_error=%q reads=%d", op, report, err, r.err, db.reads)
					}
					if !slices.Equal(order, []string{"completion query", "hook detach", "sampler stop"}) {
						t.Fatalf("observation stopped before source completion: %v", order)
					}
				}
				finished, reads := time.Now(), db.reads
				r.Close()
				r.Close()
				r.Cut(finished.Add(time.Hour))
				r.steer(ctx, declare)
				r.steer(context.Background(), pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "rollback"})
				if time.Now() != finished || db.closes != 1 || len(r.operations) != 1 || db.reads != reads {
					t.Fatalf("Cleanup renewed the cut or a late callback touched closed observations: elapsed=%v closes=%d operations=%d reads=%d order=%v", time.Since(finished), db.closes, len(r.operations), db.reads, order)
				}
			})
		})
	}
}

func TestResourceAttributionContextBound(t *testing.T) {
	// Not parallel: the observation capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	synctest.Test(t, func(t *testing.T) {
		var order []string
		db := &backendSnapshotDB{t: t, order: &order}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		r := &backendResources{
			t: t, ctx: ctx, cancel: cancel, stop: func() {}, db: db,
			service: backendSnapshotContainer{t: t}, current: map[uint32]int{},
			done: make(chan struct{}), boundary: resourceBackendBoundary(nil),
		}
		defer r.Close()
		declare := pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 2, SQL: "declare " + auditFillCursor + " scroll cursor"}
		r.steer(ctx, declare)
		release, hookDone := make(chan struct{}), make(chan struct{})
		blocked := backendSnapshotBlockedContainer{
			backendSnapshotContainer: backendSnapshotContainer{t: t},
			entered:                  make(chan struct{}, 2),
			cancelled:                make(chan struct{}, 2),
			release:                  release,
		}
		r.service = blocked
		func() {
			defer close(release)
			go func() {
				defer close(hookDone)
				r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "rollback"})
			}()
			go func() {
				defer close(r.done)
				r.sample(ctx, 103)
			}()
			synctest.Wait()
			if len(blocked.entered) != 2 || r.hooks != 1 {
				t.Fatalf("callback and sampler did not block in container I/O: execs=%d hooks=%d", len(blocked.entered), r.hooks)
			}
			start := time.Now()
			deadline := start.Add(2 * time.Second)
			r.Cut(deadline)
			synctest.Wait()
			if ctx.Err() != context.Canceled || len(blocked.cancelled) != 2 {
				t.Errorf("cut deadline left observation Exec blocked: context=%v cancelled=%d, want 2", ctx.Err(), len(blocked.cancelled))
			}
			if time.Now() != deadline || r.cutDeadline != deadline || !strings.Contains(r.err, "callbacks did not finish") || db.closes != 0 {
				t.Errorf("blocked I/O changed the bounded cut or closed the report connection: elapsed=%v deadline=%v error=%q closes=%d", time.Since(start), r.cutDeadline, r.err, db.closes)
			}
			r.Close()
			r.Close()
			r.Cut(deadline.Add(time.Hour))
			if time.Now() != deadline || db.closes != 1 || r.db != nil {
				t.Errorf("Cleanup renewed observation or left the report connection open: elapsed=%v closes=%d db=%v", time.Since(start), db.closes, r.db)
			}
		}()
		synctest.Wait()
		select {
		case <-hookDone:
		default:
			t.Error("cancelled callback did not exit after Cleanup")
		}
		select {
		case <-r.done:
		default:
			t.Error("cancelled sampler did not exit after Cleanup")
		}
		r.steer(context.Background(), pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "rollback"})
		if r.hooks != 0 || db.reads != 0 || db.closes != 1 || len(r.operations) != 1 || !r.operations[0].End.IsZero() {
			t.Fatalf("callback touched closed observations or invented completion after Cleanup: hooks=%d reads=%d closes=%d operations=%+v", r.hooks, db.reads, db.closes, r.operations)
		}
	})
}

func TestResourceAttributionCutCancelsSamplerRead(t *testing.T) {
	// Not parallel: the observation capture path is a process-wide environment variable.
	t.Setenv(auditEvidenceFileEnv, filepath.Join(t.TempDir(), "evidence.json"))
	for _, c := range []struct {
		name string
		fail error
	}{
		{"clean drain cancels the read", nil},
		{"read fails while observing", errors.New("container daemon refused the status read")},
	} {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var order []string
				db := &backendSnapshotDB{t: t, order: &order}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				held := backendSnapshotHeldStatusContainer{
					backendSnapshotContainer: backendSnapshotContainer{t: t},
					hold:                     make(chan struct{}, 1),
					entered:                  make(chan struct{}, 1),
					fail:                     make(chan error, 1),
				}
				r := &backendResources{
					t: t, ctx: ctx, cancel: cancel, stop: func() {}, db: db, service: held,
					current: map[uint32]int{}, done: make(chan struct{}), boundary: resourceBackendBoundary(nil),
				}
				defer r.Close()
				r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 2, SQL: "declare " + auditFillCursor + " scroll cursor"})
				held.hold <- struct{}{}
				go func() {
					defer close(r.done)
					r.sample(ctx, 103)
				}()
				synctest.Wait()
				if len(held.entered) != 1 || len(r.current) != 1 {
					t.Fatalf("the sampler's status read of the open source is not in flight: execs=%d open=%d", len(held.entered), len(r.current))
				}
				if c.fail != nil {
					held.fail <- c.fail
					synctest.Wait()
				}
				r.steer(ctx, pgrelay.StatementStart{Conn: 3, PID: 103, Ordinal: 5, SQL: "close " + auditFillCursor})
				start := time.Now()
				deadline := start.Add(2 * time.Second)
				r.Cut(deadline)
				if ctx.Err() != context.Canceled || !time.Now().Before(deadline) {
					t.Fatalf("Cut did not cancel observation and join the sampler after its drain: context=%v elapsed=%v", ctx.Err(), time.Since(start))
				}
				op := r.operations[0]
				if op.End.IsZero() || op.CloseOrdinal != 5 || len(r.current) != 0 || db.reads != 1 || op.BaselineRSS != 10 || op.VmHWM != 40 || op.AnonPeak != 20 || op.SharedPeak != 5 {
					t.Fatalf("the admitted source lost its completion or raw observations before the cut: %+v reads=%d", op, db.reads)
				}
				source := resourceSourceObservation{
					Native:   resourceNativeOperation{Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5},
					Selected: []resourceRowIdentity{resourceIdentity(attributionIdentity(7, 1))},
					Kind:     "fill", Joined: true, Closed: true, Begin: op.Begin, End: op.End,
				}
				attribution := resourceAttribution{Sources: []resourceSourceObservation{source}}
				r.boundary.finish([]pgrelay.Transaction{{Statements: []pgrelay.Statement{{Conn: 3, Ordinal: 2, Start: op.Begin}}}})
				if c.fail == nil {
					logs := []auditPGLog{{PID: 103, At: op.Begin, Kind: "memory-contexts", Bytes: 100}}
					report, err := resourceBackendReport(r.operations, attribution, r.boundary, logs)
					if r.err != "" || err != nil {
						t.Fatalf("the clean cut's cancellation of the sampler's read made a complete measurement UNKNOWN: cut_error=%q report=%+v error=%v", r.err, report, err)
					}
					return
				}
				measured := slices.Clone(r.operations)
				report, err := r.Report(context.Background(), attribution)
				if err == nil || err.Error() != c.fail.Error() || report["row_attribution"] != "UNKNOWN" || !reflect.DeepEqual(report["operations"], measured) {
					t.Fatalf("a read that failed while observation was open did not keep UNKNOWN with the raw measurements: %+v / %v", report, err)
				}
			})
		})
	}
}

func TestResourceAttributionPostCutBackendLogs(t *testing.T) {
	t.Parallel()
	at := time.Unix(1800000000, 0)
	cut := at.Add(3 * time.Millisecond)
	for _, c := range []struct {
		name   string
		mutate func(*resourceAttribution, *[]backendOperation, *resourceMeasurementBoundary, *auditPGLog)
		known  bool
	}{
		{"completed source reuses PID", func(*resourceAttribution, *[]backendOperation, *resourceMeasurementBoundary, *auditPGLog) {}, true},
		{"precision overlaps measured operation", func(a *resourceAttribution, _ *[]backendOperation, _ *resourceMeasurementBoundary, log *auditPGLog) {
			a.Sources[0].End = at.Add(5500 * time.Microsecond)
			log.At = at.Add(5 * time.Millisecond)
		}, false},
		{"precision straddles outside source start", func(_ *resourceAttribution, _ *[]backendOperation, _ *resourceMeasurementBoundary, log *auditPGLog) {
			log.At = at.Add(4 * time.Millisecond)
		}, false},
		{"missing source membership", func(a *resourceAttribution, _ *[]backendOperation, _ *resourceMeasurementBoundary, _ *auditPGLog) {
			a.Sources = a.Sources[:1]
		}, false},
		{"unjoined source membership", func(a *resourceAttribution, _ *[]backendOperation, _ *resourceMeasurementBoundary, _ *auditPGLog) {
			a.Sources[1].Joined = false
		}, false},
		{"ambiguous source membership", func(a *resourceAttribution, _ *[]backendOperation, _ *resourceMeasurementBoundary, _ *auditPGLog) {
			a.Sources = append(a.Sources, a.Sources[1])
		}, false},
		{"source still open", func(a *resourceAttribution, _ *[]backendOperation, _ *resourceMeasurementBoundary, _ *auditPGLog) {
			a.Sources[1].End, a.Sources[1].Closed = time.Time{}, false
		}, false},
		{"source inside window lacks operation", func(_ *resourceAttribution, _ *[]backendOperation, b *resourceMeasurementBoundary, _ *auditPGLog) {
			b.Through[3] = 22
		}, false},
		{"cut gap lacks operation", func(a *resourceAttribution, _ *[]backendOperation, b *resourceMeasurementBoundary, _ *auditPGLog) {
			b.finish([]pgrelay.Transaction{{Statements: []pgrelay.Statement{
				{Conn: 3, Ordinal: 2, Start: at},
				{Conn: 3, Ordinal: a.Sources[1].Native.DeclareOrdinal, Start: cut.Add(-time.Nanosecond)},
			}}})
		}, false},
		{"operation outside window", func(a *resourceAttribution, ops *[]backendOperation, _ *resourceMeasurementBoundary, _ *auditPGLog) {
			s := a.Sources[1]
			*ops = append(*ops, backendOperation{Serial: 2, Conn: 3, PID: 103, DeclareOrdinal: 22, CloseOrdinal: 25, Begin: s.Begin, End: s.End, ResetOK: true, MemoryContexts: 200})
		}, false},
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
			ops := []backendOperation{{Serial: 1, Conn: 3, PID: 103, DeclareOrdinal: 2, CloseOrdinal: 5, Begin: at, End: first.End, ResetOK: true, BaselineRSS: 10, VmHWM: 40}}
			laterLog := auditPGLog{PID: 103, At: at.Add(6 * time.Millisecond), Kind: "temp", Bytes: 999}
			c.mutate(&a, &ops, &boundary, &laterLog)
			measured := slices.Clone(ops)
			logs := []auditPGLog{
				{PID: 103, At: at, Kind: "temp", Bytes: 11},
				{PID: 103, At: at.Add(time.Millisecond), Kind: "memory-contexts", Bytes: 100},
				laterLog,
			}
			report, err := resourceBackendReport(ops, a, boundary, logs)
			if c.known {
				if err != nil || report["cumulative_backend_temp_bytes"] != int64(11) {
					t.Fatalf("known post-cut cost corrupted the measured window: %+v / %v", report, err)
				}
				rows := report["rows"].([]resourceBackendRow)
				if len(rows) != 1 || rows[0].TemporaryBytes != 11 || rows[0].MemoryContexts != 100 || rows[0].Row != resourceIdentity(attributionIdentity(7, 1)) {
					t.Fatalf("post-cut source entered measured row costs: %+v", rows)
				}
			} else if err == nil || report["row_attribution"] != "UNKNOWN" || !reflect.DeepEqual(report["operations"], measured) {
				t.Fatalf("ambiguous or missing window evidence did not preserve UNKNOWN: %+v / %v", report, err)
			}
			if !reflect.DeepEqual(ops, measured) {
				t.Fatalf("log attribution changed the raw measurement: %+v, want %+v", ops, measured)
			}
		})
	}
}
