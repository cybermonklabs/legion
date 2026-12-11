package record

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type recencyModeTracer struct {
	mu    sync.Mutex
	modes map[string]string
	err   error
}

func (t *recencyModeTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	label := ""
	switch {
	case strings.Contains(data.SQL, "join claim_retired_writes r"):
		label = "recent"
	case strings.HasPrefix(strings.TrimSpace(data.SQL), "select state from claims where token"):
		label = "next"
	}
	if label != "" {
		var mode string
		err := conn.QueryRow(ctx, "show plan_cache_mode").Scan(&mode)
		t.mu.Lock()
		t.modes[label], t.err = mode, err
		t.mu.Unlock()
	}
	return ctx
}

func (*recencyModeTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestRecentClaimIssuesScopesItsCustomPlanToItsOwnRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ('mode-live', 'legion', 'LEGION-1', 'LEGION-1', 'tester', 0, '', '', 'idle', 0, 0, 0, 0),
		('mode-retired', 'legion', 'LEGION-2', 'LEGION-2', 'tester', 0, '', '', 'retired', 0, 0, 0, 0)`); err != nil {
		t.Fatal(err)
	}
	trace := &recencyModeTracer{modes: map[string]string{}}
	cfg := st.Pool().Config()
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatal(err)
	}
	issues, err := NewStore().RecentClaimIssues(ctx, tx, "LEGION", time.Now().Add(-time.Hour), time.Now())
	if err != nil || !slices.Equal(issues, []string{"LEGION-1", "LEGION-2"}) {
		t.Fatalf("recent issues = %v, err=%v; want both live and retired", issues, err)
	}
	var after, state string
	if err := tx.QueryRow(ctx, "show plan_cache_mode").Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow(ctx, "select state from claims where token = $1", "mode-live").Scan(&state); err != nil {
		t.Fatal(err)
	}
	trace.mu.Lock()
	recentMode, nextMode, traceErr := trace.modes["recent"], trace.modes["next"], trace.err
	trace.mu.Unlock()
	if traceErr != nil || recentMode != "force_custom_plan" || after != "force_generic_plan" || nextMode != "force_generic_plan" || state != "idle" {
		t.Errorf("recent=%q after=%q next=%q state=%q trace error=%v", recentMode, after, nextMode, state, traceErr)
	}
	if _, err := tx.Exec(ctx, "drop table claim_retired_writes"); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore().RecentClaimIssues(ctx, tx, "LEGION", time.Now().Add(-time.Hour), time.Now()); err == nil {
		t.Error("the read succeeded after its side table was dropped")
	}
	if err := tx.QueryRow(ctx, "show plan_cache_mode").Scan(&after); err != nil || after != "force_generic_plan" {
		t.Errorf("after a failed read: mode=%q err=%v; want a usable transaction at force_generic_plan", after, err)
	}
}
