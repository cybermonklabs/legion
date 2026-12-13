package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A listener's ready report takes no tree (intake.ScopeOf gives it treelock.None()): its one write
// is the project's listener_reports row, whose one reader (store's ListenerReadyAt) takes no
// barrier, and which its greatest() upsert keeps whatever the order of two reports (record's open
// class). So it commits on its first attempt, shared and with no tree key, and falls back for no
// reason, and the daemon reads the time it reported. The control keeps listener_reports in the
// exclusive class (its fence trigger): the shared attempt is refused (LGT01), the report runs
// again exclusive, and the test fails on its takes and its fallback.
func TestAListenerReadyReportCommitsWithNoTree(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st := outboxTreeStore(t, pool, "LEGION-208")
	token, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	cfg := engineConfig(idleRigProjectConfig(), "legion-reviewer[bot]", nil)
	if cfg.Pods, err = st.PodRecordsOf(cfg.Project); err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(record.NewStore(), cfg, quietLogger())
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)

	at := time.Now().UTC().Truncate(time.Millisecond)
	if _, err := intake.ApplyFact(markHold(ctx, "ready"), pool, "wake", "listener-ready-1",
		intake.ListenerWake{Kind: intake.ListenerWakeReady, At: at, Report: "listener-ready-1"}, engine); err != nil {
		t.Fatalf("apply the listener's ready report: %v", err)
	}
	if got := fallbacks(); len(got) != 0 {
		t.Fatalf("the listener's ready report fell back %v, want it committed on its first, shared attempt", got)
	}
	if got := takes.of("ready"); !slices.Equal(got, []string{"none []"}) {
		t.Fatalf("the listener's ready report took %v, want the shared barrier and no tree key alone", got)
	}
	read, found, err := st.ListenerReadyAt(ctx, token)
	if err != nil {
		t.Fatalf("read the listener's report: %v", err)
	}
	if !found || !read.Equal(at) {
		t.Fatalf("the daemon read the listener's report at %s (found %t), want %s", read, found, at)
	}
}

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
