package api

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		runMeaningVectorsFillOn(ctx, c, db, leases, MeaningVectorsPacing{Duty: 1, WALBytesPerSecond: math.MaxInt64})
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
