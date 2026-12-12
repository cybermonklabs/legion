package auditexport_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/auditexport"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/gcstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storeRows is the store's per-row source, as the broker wires it: one AuditProjection a row.
func storeRows(st *store.Store) auditexport.RowSource {
	return func(identity audit.ProjectionIdentity, version uint32) (auditexport.CountedWindow, error) {
		projection, err := store.NewAuditProjection(st, version, identity)
		if err != nil {
			return nil, err
		}
		return projection, nil
	}
}

// storeRuns is the store's run source, as the broker wires it.
func storeRuns(st *store.Store) auditexport.RunSource {
	return func(identities []audit.ProjectionIdentity, version uint32) (*store.AuditProjectionRun, error) {
		return store.NewAuditProjectionRun(st, version, identities)
	}
}

// storeRow is candidate's row as a batch takes it, its projection filled through the store's
// per-row source.
func storeRow(st *store.Store, candidate store.AuditExportCandidate) auditexport.Row {
	identity := audit.ProjectionIdentity{SourceGeneration: candidate.Cursor.Generation, AuditID: candidate.Cursor.AuditID, At: candidate.At}
	return auditexport.Row{Cursor: candidate.Cursor, Open: func(version uint32) (auditexport.Window, error) {
		return storeRows(st)(identity, version)
	}}
}

// batchLines is a slog.Handler that keeps the attributes of each "audit export batch confirmed"
// line its exporter logs.
type batchLines struct {
	mu    sync.Mutex
	lines []map[string]any
}

func (b *batchLines) Enabled(context.Context, slog.Level) bool { return true }

func (b *batchLines) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "audit export batch confirmed" {
		return nil
	}
	attrs := map[string]any{}
	record.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, attrs)
	return nil
}

func (b *batchLines) WithAttrs([]slog.Attr) slog.Handler { return b }
func (b *batchLines) WithGroup(string) slog.Handler      { return b }

// TestARunServedBatchPublishesThePerRowBytes exports one generation's rows twice from the same
// start, through the store's real sources: once as a batch whose rows are each filled through the
// per-row source, published to a bucket of its own, and once by an exporter that serves them
// through runs. The rows are 30 ordinary ones, one whose subject alone is above the run bound and
// five more. The run-served index holds the same bytes as the per-row one. While its upload is
// held, no transaction of the database is open: its runs were closed before Publish. Its batch
// line counts two runs, the 35 rows they served, the row that left them and its one per-row fill,
// and 36 caller fills; the archive then holds each row once, at the cursor's end.
func TestARunServedBatchPublishesThePerRowBytes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, pool := exportDB(t)
	generation := activeGeneration(t, st)
	var names []string
	for i := range 30 {
		names = append(names, fmt.Sprintf("run-%02d", i))
		release(t, st, names[i])
	}
	big := login("big")
	big.Subject = strings.Repeat("s", 300<<10)
	tx := begin(t, st)
	if err := store.AppendAudit(ctx, tx, nil, big); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	names = append(names, "big")
	for i := range 5 {
		names = append(names, fmt.Sprintf("tail-%02d", i))
		release(t, st, names[len(names)-1])
	}
	var candidates []store.AuditExportCandidate
	testwait.Eventually(t, "every row below the snapshot's xmin", func() bool {
		found, err := store.DiscoverAuditExport(ctx, pool, generation, 100, nil)
		candidates = found.Candidates
		return err == nil && len(found.Candidates) == len(names)
	})
	key := keyOf(audit.GenerationStart(generation))

	perRowBucket := gcstest.ServeGCS(t, testBucket)
	perRowBucket.Grant("storage.objects.create", "storage.objects.get")
	perRow := newBatch(t, auditexport.NewArchive(mustGCS(t, perRowBucket)), audit.GenerationStart(generation))
	for _, candidate := range candidates {
		if added, err := perRow.Add(ctx, storeRow(st, candidate)); err != nil || !added {
			t.Fatalf("add %s to the per-row batch: added=%v, error=%v", position(candidate.Cursor), added, err)
		}
	}
	mustPublish(t, perRow)
	perRowIndex, held := perRowBucket.Inspect(key)
	if !held {
		t.Fatal("the per-row batch stored no index")
	}

	archive, bucket := newArchive(t)
	lines := &batchLines{}
	runServed, err := auditexport.NewExporter(auditexport.ExporterConfig{Pool: pool, Archive: archive, Rows: storeRows(st), Runs: storeRuns(st), Log: slog.New(lines)})
	if err != nil {
		t.Fatal(err)
	}
	hold := bucket.HoldNextUpload()
	drained := make(chan error, 1)
	go func() { drained <- runServed.Drain(ctx) }()
	testwait.Receive(t, "the run-served batch's held upload", hold.Entered())
	if open := openTransactions(t, st); open != 0 {
		t.Fatalf("%d transactions are open while the run-served batch's index upload is held; want none, its runs closed before Publish", open)
	}
	hold.Release()
	if err := testwait.Receive(t, "the run-served round", drained); err != nil {
		t.Fatalf("the run-served round: %v", err)
	}
	runIndex, held := bucket.Inspect(key)
	if !held {
		t.Fatal("the run-served exporter stored no index")
	}
	if !bytes.Equal(runIndex.Body, perRowIndex.Body) {
		t.Fatalf("the run-served index is %d bytes, the per-row one %d; want the same bytes", len(runIndex.Body), len(perRowIndex.Body))
	}
	rows := make([]store.AuditExportCandidate, len(names))
	for i, name := range names {
		rows[i] = localRow(t, st, name)
	}
	requireArchivedOnce(t, st, archive, bucket, generation, rows...)

	lines.mu.Lock()
	defer lines.mu.Unlock()
	if len(lines.lines) != 1 {
		t.Fatalf("the run-served exporter logged %d batch lines; want one", len(lines.lines))
	}
	line := lines.lines[0]
	want := map[string]int64{"runs": 2, "run_rows": 35, "run_rows_left": 1, "per_row_selections": 1, "source_fills": 36}
	for name, value := range want {
		if got, ok := line[name].(int64); !ok || got != value {
			t.Errorf("the batch line's %s is %v; want %d", name, line[name], value)
		}
	}
	t.Logf("the run-served batch line: %v", line)
}
