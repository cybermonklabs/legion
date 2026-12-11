package daemon

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestOutboxSamplerReadsRowsOldestAndStateLag(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	_, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, next_at, lease_until, held_by_pause) values
		('notice','LEGION-1','{}',$1,null,null),
		('notice','LEGION-2','{}',$2,$3,null),
		('notice','OTHER-1','{}',$4,null,null)`, now.Add(-10*time.Second), now.Add(-20*time.Second), now.Add(time.Minute), now.Add(-time.Hour))
	if err != nil { t.Fatal(err) }
	r := metrics.New("LEGION", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{OutboxKinds: []string{"notice"}})
	if err := sampleOutbox(ctx, pool, "LEGION", r, now); err != nil { t.Fatal(err) }
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, text := range []string{`legion_outbox_rows{kind="notice",project="LEGION",state="due"} 1`, `legion_outbox_rows{kind="notice",project="LEGION",state="leased"} 1`, `legion_outbox_oldest_eligible_seconds{kind="notice",project="LEGION"} 10`, `legion_state_lag_seconds{project="LEGION"} 0`} {
		if !strings.Contains(w.Body.String(), text) { t.Errorf("missing %s in %s", text, w.Body.String()) }
	}
	var stateAt time.Time
	err = pool.QueryRow(ctx, `with inserted as (
		insert into outbox (kind, issue, payload, next_at) values ('state_boot','LEGION','{}',$1) returning id
	) select id from inserted`, now).Scan(new(int64))
	if err != nil { t.Fatal(err) }
	if err := pool.QueryRow(ctx, `select state_at from outbox where kind = 'state_boot' and issue = 'LEGION'`).Scan(&stateAt); err != nil { t.Fatal(err) }
	if err := sampleOutbox(ctx, pool, "LEGION", r, stateAt.Add(20*time.Second)); err != nil { t.Fatal(err) }
	w = httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `legion_state_lag_seconds{project="LEGION"} 20`) { t.Fatalf("state lag missing: %s", w.Body.String()) }
}

func TestOutboxSamplerUsesActivePausePolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	now := time.Now().UTC()
	_, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, next_at) values ('notice','LEGION-1','{}',$1)`, now.Add(-time.Minute))
	if err != nil { t.Fatal(err) }
	_, err = pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION',$1,'operator','test')`, now)
	if err != nil { t.Fatal(err) }
	var due []record.OutboxRow
	err = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		due, err = record.NewStore().DueRows(ctx, tx, "LEGION", "", nil, now)
		return err
	})
	if err != nil { t.Fatal(err) }
	if len(due) != 0 { t.Fatalf("paused notice is claimable: %+v", due) }
	r := metrics.New("LEGION", metrics.BuildInfo{Version: "test", Commit: "test"}, metrics.Sets{OutboxKinds: []string{"notice"}})
	if err := sampleOutbox(ctx, pool, "LEGION", r, now); err != nil { t.Fatal(err) }
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{`legion_outbox_rows{kind="notice",project="LEGION",state="held"} 1`, `legion_outbox_oldest_eligible_seconds{kind="notice",project="LEGION"} 0`} {
		if !strings.Contains(w.Body.String(), want) { t.Errorf("missing %s in %s", want, w.Body.String()) }
	}
}
