package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// An issue of another project, a rank input of this daemon's line (intake.ForeignIssue), takes no
// tree (treelock.None()): it is no issue this daemon runs, so the mirror and the workflow pass it
// over, and admission only observes it for its rank (admit's observeRank, the rank journal and
// admission_rank, of record's open class), as a Dispatch issue fact of a tree does under its
// tree. Applied with the daemon's own handlers, it commits on its first, shared attempt with no
// tree key and no fallback. The control is ScopeOf's exclusive row: the fact then takes the
// exclusive barrier and the test fails on its takes.
func TestAForeignIssuesRankInputRunsWithNoTree(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	fact := intake.ForeignIssue{Key: "OTHER-7", Seq: 3, Status: "done", Blockers: []string{"OTHER-6"}}
	if _, err := intake.ApplyFact(markHold(context.Background(), "foreign"), w.pool, "dispatch", "foreign-1", fact, w.handlers...); err != nil {
		t.Fatalf("apply the foreign issue: %v", err)
	}
	if got := fallbacks(); len(got) != 0 {
		t.Fatalf("the foreign issue fell back %v, want it committed on its first, shared attempt", got)
	}
	if got := takes.of("foreign"); !slices.Equal(got, []string{"none []"}) {
		t.Fatalf("the foreign issue took %v, want the shared barrier and no tree key alone", got)
	}
}

// A kill of one of the controller's programs (intake.ControllerMemoryGuardKill) takes no tree
// (treelock.None()): its one write is the project's controller notice of that kill, an outbox row
// whose issue is the project's key, of no tree, which no fact folds into another (its handler
// writes it directly, and the one fold read, record's ControllerNoticePending, runs under the
// exclusive barrier alone), so the write fence passes it under a shared scope. The kill commits on
// its first, shared attempt with no tree key and no fallback, and the notice is written. The
// control removes the fence's pass for that row: the shared attempt is refused (LGT01), the kill
// runs again exclusive, and the test fails on its fallback.
func TestAControllersMemoryKillRunsWithNoTree(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	token, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	kill := intake.ControllerMemoryGuardKill{Token: claim.ControllerToken(token), PodUID: "pod-controller",
		Report: shimwire.LauncherMemoryKill{Guard: "guard-1", Sequence: 1, PID: 42, Executable: "bun", SizeBytes: 3 << 30,
			ReadingBytes: 3 << 30, CounterBytes: 3 << 30, LimitBytes: 4 << 30, At: time.Now().UTC()}}
	if _, err := intake.ApplyFact(markHold(context.Background(), "kill"), w.pool, "kubernetes", "memory-guard-kill:guard-1:1", kill, w.handlers...); err != nil {
		t.Fatalf("apply the controller's memory kill: %v", err)
	}
	if got := fallbacks(); len(got) != 0 {
		t.Fatalf("the controller's memory kill fell back %v, want it committed on its first, shared attempt", got)
	}
	if got := takes.of("kill"); !slices.Equal(got, []string{"none []"}) {
		t.Fatalf("the controller's memory kill took %v, want the shared barrier and no tree key alone", got)
	}
	var notices int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'controller_notice' and issue = 'CAPTURE'
		and payload->>'kind' = 'memory-guard-kill'`).Scan(&notices); err != nil {
		t.Fatalf("read the controller's notices: %v", err)
	}
	if notices != 1 {
		t.Fatalf("the project holds %d memory-guard-kill controller notices, want the kill's one", notices)
	}
}
