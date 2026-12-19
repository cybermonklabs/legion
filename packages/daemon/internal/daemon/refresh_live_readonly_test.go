package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTheLiveRepositoryRefreshReadsUnderTheFactLockReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := isolatedOutboxPool(t)
	sent := &sentStatements{}
	cfg := base.Config()
	cfg.ConnConfig.Tracer = sent
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	w := &workflowRuntime{
		pool: store.NewPool(raw), records: record.NewStore(), dispatchProject: "LEGION",
		repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger(),
	}
	if err := w.refreshLive(ctx); err != nil {
		t.Fatal(err)
	}
	var begins, readOnly, ids, locks, reads int
	for _, sql := range sent.statements() {
		lower := strings.ToLower(strings.TrimSpace(sql))
		if strings.HasPrefix(lower, "begin") {
			begins++
			if strings.Contains(lower, "read only") {
				readOnly++
			}
		}
		if strings.Contains(lower, "pg_current_xact_id_if_assigned") {
			ids++
		}
		if strings.Contains(lower, "pg_advisory_xact_lock") && strings.Contains(lower, "legion.apply_fact") {
			locks++
		}
		if strings.Contains(lower, "from issues") {
			reads++
		}
	}
	if begins != 1 || readOnly != 1 || ids != 0 || locks != 1 || reads != 1 {
		t.Fatalf("begins=%d read-only=%d ID reads=%d fact locks=%d issue reads=%d; want 1,1,0,1,1", begins, readOnly, ids, locks, reads)
	}
}
