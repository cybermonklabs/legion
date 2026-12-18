package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// retroBound is the bound of a retro of no phase after its start, as the workflow sets it
// (RetroAfterCloseBound).
const retroBound = 24 * time.Hour

// Each task that merges by itself has a retro of its own (R13): the retro beside the merge of task a
// and that of task b of one run start, open, end and are read apart (record.TaskRetro). a's retro
// opens with its agent and bound while b's has only started; b's opens with another agent; a's end
// leaves b's open, so the issue's open retros are b's alone, and a second open of a's is refused.
// The run's own row keeps its start and its line, and holds its first retro start, a's
// (RunRetro.RetroHad), as the close reads it.
//
// The fault is the run's one retro of the release before, keyed by the issue and the run alone:
// under it b's retro cannot open while a's is opened, and a's end ends b's.
func TestEachTaskThatMergesHasARetroOfItsOwn(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	started := planGivenAt
	aStart, bStart := started.Add(time.Hour), started.Add(2*time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.MarkRunStarted(ctx, tx, planIssue, 1, planIssue, started, true))
		must(t, records.MarkRetroStarted(ctx, tx, planIssue, 1, "a", aStart))
		must(t, records.MarkRetroStarted(ctx, tx, planIssue, 1, "b", bStart))
		must(t, records.OpenRetroAfterClose(ctx, tx, planIssue, 1, "a", planIssue, aStart, aStart.Add(retroBound), "LEGION-208/impl-a", 0))
	})
	inTx(t, st, func(tx pgx.Tx) {
		a, err := records.TaskRetro(ctx, tx, planIssue, 1, "a")
		must(t, err)
		b, err := records.TaskRetro(ctx, tx, planIssue, 1, "b")
		must(t, err)
		if a == nil || !a.Open() || a.Agent != "LEGION-208/impl-a" || b == nil || b.AfterClose() || !b.RetroStartedAt.Equal(bStart) {
			t.Fatalf("after a's open, a's retro = %+v and b's = %+v, want a's open with its agent and b's started, not opened", a, b)
		}
		must(t, records.OpenRetroAfterClose(ctx, tx, planIssue, 1, "b", planIssue, bStart, bStart.Add(retroBound), "LEGION-208/impl-b", 0))
		run, err := records.RunRetro(ctx, tx, planIssue, 1)
		must(t, err)
		if run == nil || !run.StartedAt.Equal(started) || !run.RetroBesideMerge || !run.RetroHad() || !run.RetroStartedAt.Equal(aStart) {
			t.Fatalf("the run's row = %+v, want its start, its line beside the merge, and a's retro start as its first", run)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		ended, ok, err := records.EndRetroAfterClose(ctx, tx, planIssue, 1, "a", aStart.Add(time.Minute), RetroOutcomePassed, RetroEndReport)
		must(t, err)
		if !ok || ended.Task != "a" || ended.Open() {
			t.Fatalf("the end of a's retro = %+v, %t, want a's retro ended", ended, ok)
		}
		open, err := records.OpenRetrosOfIssue(ctx, tx, planIssue)
		must(t, err)
		if len(open) != 1 || open[0].Task != "b" || open[0].Agent != "LEGION-208/impl-b" {
			t.Fatalf("the open retros of %s after a's end = %+v, want b's alone", planIssue, open)
		}
		if err := records.OpenRetroAfterClose(ctx, tx, planIssue, 1, "a", planIssue, aStart, aStart.Add(retroBound), "LEGION-208/impl-a", 0); err == nil {
			t.Fatal("a second open of a's retro was taken, want it refused: a task has one retro")
		}
	})
}
