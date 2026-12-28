package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestTheLiveRepositoryRefreshReadsUnderTheProjectBarrierReadOnly(t *testing.T) {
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
	pool := store.NewPool(raw)
	pool.UseProject("LEGION")
	w := &workflowRuntime{
		pool: pool, records: record.NewStore(), dispatchProject: "LEGION",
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
		if strings.Contains(lower, "pg_current_xact_id") {
			ids++
		}
		if strings.Contains(lower, "legion_take_exclusive") {
			locks++
		}
		if strings.Contains(lower, "from issues") {
			reads++
		}
	}
	if begins != 1 || readOnly != 1 || ids != 0 || locks != 1 || reads != 1 {
		t.Fatalf("begins=%d read-only=%d ID reads=%d barrier takes=%d issue reads=%d; want 1,1,0,1,1", begins, readOnly, ids, locks, reads)
	}
}
