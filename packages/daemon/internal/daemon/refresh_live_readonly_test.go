package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTheLiveRepositoryRefreshReadsUnderTheExclusiveBarrierReadOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := isolatedOutboxPool(t)
	sent := &sentStatements{}
	const project = "LEGION"
	st, err := store.OpenGated(ctx, base.Config().ConnString(), pg.Gate{Project: project}, sent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(project)
	w := &workflowRuntime{
		pool: st.Pool(), records: record.NewStore(), dispatchProject: project,
		repositories: newRepositories(project, ghrepo.Renames{}), log: quietLogger(),
	}
	// A read can run on the gated pool before it has taken its epoch.
	before := len(sent.statements())
	if err := w.refreshLive(ctx); err != nil {
		t.Fatal(err)
	}
	var begins, readOnly, ids, locks, reads int
	for _, sql := range sent.statements()[before:] {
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
		if strings.HasPrefix(lower, "select legion_take_exclusive(") {
			locks++
		}
		if strings.Contains(lower, "from issues") {
			if locks != 1 {
				t.Fatalf("live-issue read sent before taking the exclusive barrier: %s", sql)
			}
			reads++
		}
	}
	if begins != 1 || readOnly != 1 || ids != 0 || locks != 1 || reads != 1 {
		t.Fatalf("begins=%d read-only=%d ID reads=%d exclusive barriers=%d issue reads=%d; want 1,1,0,1,1", begins, readOnly, ids, locks, reads)
	}
}
