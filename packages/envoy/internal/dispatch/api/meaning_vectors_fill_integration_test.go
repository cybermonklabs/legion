package api

import (
	"context"
	"log/slog"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorFillWorkerPausesAndResumes(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('MFLT', 'Fill', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('MFLT-1', 'MFLT', 1, 'Fill', '{"kind":"user","id":"alice"}', 'A')`,
		`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, model = 'test', embedded_at = now() where kind = 'issue' and id = 'MFLT-1'`,
		`truncate meaning_vectors`,
		`update meaning_vectors_fill set kind = '', id = '', done = false, paused = true, requires_backup = true, backup_ref = null`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	c := clocktest.New(time.Now())
	leases := sweepLeases(t, db)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorsFillOn(ctx, c, db, leases, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64, Batch: 200})
	}()
	armed := c.AwaitArmed(t, "paused fill retry", 1)
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where id = 'MFLT-1'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("paused fill wrote %d rows: %v", count, err)
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set backup_ref = 'test backup', paused = false`); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	testwait.Receive(t, "unpaused fill to finish", done)
	var filled bool
	if err := db.Pool.QueryRow(ctx, `select done, (select count(*) from meaning_vectors where id = 'MFLT-1') from meaning_vectors_fill`).Scan(&filled, &count); err != nil || !filled || count != 1 {
		t.Fatalf("control after resume: done=%t rows=%d error=%v", filled, count, err)
	}
}

func TestMeaningVectorFillStopsWhenProgressIsMissing(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := db.Pool.Exec(ctx, `delete from meaning_vectors_fill`); err != nil {
		t.Fatal(err)
	}
	c := clocktest.New(time.Now())
	leases := sweepLeases(t, db)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorsFillOn(ctx, c, db, leases, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64, Batch: 200})
	}()
	testwait.Receive(t, "fill to stop without a progress row", done)
}

func TestMeaningVectorFillStopsWhenAnotherPassFinishes(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true`); err != nil {
		t.Fatal(err)
	}
	c := clocktest.New(time.Now())
	leases := sweepLeases(t, db)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorsFillOn(ctx, c, db, leases, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64, Batch: 200})
	}()
	armed := c.AwaitArmed(t, "paused fill retry", 1)
	inside, release := make(chan struct{}), make(chan struct{})
	holderDone := make(chan bool, 1)
	go func() {
		holderDone <- duty.Exclusive(ctx, nil, leases, "meaning-vectors-fill", time.Time{}, 0, func(context.Context) {
			close(inside)
			<-release
		})
	}()
	defer func() {
		close(release)
		if !testwait.Receive(t, "lease holder to finish", holderDone) {
			t.Error("control did not hold the meaning vector fill lease")
		}
	}()
	testwait.Receive(t, "another pass to hold the lease", inside)
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = true`); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	testwait.Receive(t, "fill to observe completion before taking its lease again", done)
}

func TestMeaningVectorFillYieldsAndRetriesAfterWriterUnlocks(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for _, sql := range []string{
		`insert into projects (key, name, default_assignee) values ('MFYL', 'Fill', 'alice@d.example')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('MFYL-1', 'MFYL', 1, 'Fill', '{"kind":"user","id":"alice"}', 'A')`,
		`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, model = 'test', embedded_at = now() where kind = 'issue' and id = 'MFYL-1'`,
		`truncate meaning_vectors`,
		`update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `update embeddings set model = 'held' where kind = 'issue' and id = 'MFYL-1'`); err != nil {
		t.Fatal(err)
	}
	c := clocktest.New(time.Now())
	leases := sweepLeases(t, db)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorsFillOn(ctx, c, db, leases, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64, Batch: 200})
	}()
	armed := c.AwaitArmed(t, "fill retry after writer lock", 1)
	var count int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where id = 'MFYL-1'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("fill while writer holds row: rows=%d error=%v", count, err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	testwait.Receive(t, "fill after writer unlock", done)
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where id = 'MFYL-1'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("control after writer unlock: rows=%d error=%v", count, err)
	}
}

// A paused pass is expected; a malformed cursor is a real failure and must still be logged.
func TestMeaningVectorFillLogsFailuresButNotExpectedRetries(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger to check the loop's error lines.
	db := storetest.Open(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set done = false, paused = true, requires_backup = false`); err != nil {
		t.Fatal(err)
	}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	c := clocktest.New(time.Now())
	leases := sweepLeases(t, db)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMeaningVectorsFillOn(ctx, c, db, leases, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64, Batch: 200})
	}()
	armed := c.AwaitArmed(t, "paused fill retry", 1)
	for _, record := range records.Records() {
		if record.Level >= slog.LevelError {
			t.Errorf("paused fill logged an error: %s", record.Message)
		}
	}
	if _, err := db.Pool.Exec(ctx, `update meaning_vectors_fill set kind = 'invalid', paused = false`); err != nil {
		t.Fatal(err)
	}
	c.Set(armed[0])
	c.AwaitArmed(t, "invalid cursor retry", 1)
	found := false
	for _, record := range records.Records() {
		if record.Level >= slog.LevelError && record.Message == "dispatch: meaning vector fill failed" {
			found = true
		}
	}
	if !found {
		t.Error("a fill with an invalid cursor did not log its failure")
	}
	cancel()
	testwait.Receive(t, "failed fill to stop", done)
}
