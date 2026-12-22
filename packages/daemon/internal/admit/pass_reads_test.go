package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
)

// beginPass holds treelock.ProjectRead's guard over the admission pass that its caller,
// promoteHolds, then runs: a pass reads the whole project. record's read fence test
// (TestEveryProjectReadOfTreeStateRefusesUnderATreeScope), which requires every function that holds
// the guard to show the trace the read it guards, cannot call it, since this package imports
// record. A tick applied here on a pool a sqlcheck.Tracer sees runs the pass, and the trace sees it
// read tree state across the project from promoteHolds. A pass that reads nothing, or reads only by
// a key, fails.
func TestThePassBehindBeginPassReadsTheProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config, err := pg.PoolConfig(testpg.Clone(t, "legion_admit_test"))
	if err != nil {
		t.Fatal(err)
	}
	trace := &sqlcheck.Tracer{All: true}
	config.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	t.Cleanup(pool.Close)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	for _, read := range trace.Since(0) {
		if read.Err == nil && slices.ContainsFunc(read.Callers, func(frame string) bool {
			return strings.HasPrefix(frame, "internal/admit.(*operation).promoteHolds")
		}) {
			return
		}
	}
	t.Fatalf("the trace saw the pass promoteHolds runs after beginPass send no read of tree state across the project, so no check sees the read beginPass's guard holds")
}
