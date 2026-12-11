package intake

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestApplyFactRecordsApplyLatency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool := store.NewPool(migratedPool(t))
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	ctx = metrics.With(ctx, r)
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil { t.Fatal(err) }
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock(hashtext('legion.apply_fact'))"); err != nil { t.Fatal(err) }
	done := make(chan error, 1)
	go func() { _, err := ApplyFact(withDelivered(ctx, time.Now()), pool, "dispatch", "metrics-fact", DispatchIssue{Key: "LEGION-208"}); done <- err }()
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_locks where locktype='advisory' and not granted)`).Scan(&waiting); err != nil { t.Fatal(err) }
		if waiting { break }
		select { case err := <-done: t.Fatalf("apply ended before lock wait: %v", err); case <-ctx.Done(): t.Fatal(ctx.Err()); case <-time.After(10*time.Millisecond): }
	}
	time.Sleep(400*time.Millisecond)
	if err := holder.Commit(ctx); err != nil { t.Fatal(err) }
	if err := <-done; err != nil { t.Fatal(err) }
	if _, err := ApplyFact(ctx, pool, "dispatch", "metrics-fact", DispatchIssue{Key: "LEGION-208"}); err != nil { t.Fatal(err) }
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	body := w.Body.String()
	for _, expected := range []string{`legion_facts_applied_total{project="TEST"} 1`, `legion_fact_apply_seconds_count{project="TEST"} 1`} {
		if !strings.Contains(body, expected) { t.Errorf("missing %q", expected) }
	}
	for line := range strings.SplitSeq(body, "\n") {
		if strings.HasPrefix(line, `legion_fact_apply_seconds_sum{project="TEST"} `) {
			var sum float64
			if _, err := fmt.Sscanf(line, `legion_fact_apply_seconds_sum{project="TEST"} %f`, &sum); err != nil || sum < .4 { t.Fatalf("apply time %s", line) }
			return
		}
	}
	t.Fatal("missing apply duration")
}
