package blockers

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// With the merge rule off, a done blocker of a started issue is finished at done, so the turn plans
// no merge read of it, no read of its reopen and no window read of a cut an earlier run of the rule
// left, and the start writes no cut of it. With the rule on, the turn reads it and the start cuts
// it, and a turn after the start plans the window read of that cut.
func TestTheMergeRuleOffPlansNoMergeReadAndWritesNoCut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const started, blocker = "LEGION-2", "OTHER-9"
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("rule=%t", enabled), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			records := record.NewStore()
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, started, blocker, "done")
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
					t.Fatal(err)
				}
				view := WithMergeRule(records, enabled, ghrepo.Renames{})
				_, _, merges, _, err := WaitedOn(ctx, tx, view, testProject, nil, now)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := Load(ctx, tx, view, testProject, []string{started})
				if err != nil {
					t.Fatal(err)
				}
				if err := AcceptMerges(ctx, tx, view, rows, nil, nil, record.LineFacts{},
					[]record.Issue{{Key: started, Tree: started, Generation: 1}}); err != nil {
					t.Fatal(err)
				}
				cuts, err := records.BlockerCutsOn(ctx, tx, []string{blocker})
				if err != nil {
					t.Fatal(err)
				}
				if enabled != (len(merges) == 1) || enabled != (len(cuts) == 1) {
					t.Fatalf("merge rule %t: the turn plans merge reads %+v and the start writes cuts %+v", enabled, merges, cuts)
				}
				if !enabled {
					// A cut an earlier run of the rule left, as one the rule on would write.
					if err := records.PutBlockerCut(ctx, tx, record.BlockerCut{Dependent: started, Blocker: blocker, Generation: 1, Seq: 1}); err != nil {
						t.Fatal(err)
					}
				}
				keys, _, _, windows, err := WaitedOn(ctx, tx, view, testProject, nil, now)
				if err != nil {
					t.Fatal(err)
				}
				if _, planned := windows[blocker]; planned != enabled || !enabled && slices.Contains(keys, blocker) {
					t.Fatalf("merge rule %t: the turn after the start plans the windows %v and reads the keys %v", enabled, windows, keys)
				}
			})
		})
	}
}

func TestDoneOnlyWaitsIgnoreRetainedMergesAndAcceptances(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	records := record.NewStore()
	const dependent, blocker = "LEGION-1", "OTHER-9"
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		for _, reading := range []record.DispatchReading{
			{Key: dependent, Project: testProject, Seq: 1, Status: record.Carry("todo"), Blockers: record.Carry([]string{blocker})},
			{Key: blocker, Project: "OTHER", Seq: 1, Status: record.Carry("verifying")},
		} {
			if err := records.PutDispatchIssue(ctx, tx, reading); err != nil {
				t.Fatal(err)
			}
		}
		merge := *readMerge(mergedPull(1))
		merge.Seq, merge.Status = 1, "verifying"
		if err := records.PutBlockerMerge(ctx, tx, merge); err != nil {
			t.Fatal(err)
		}
		if err := records.AcceptBlockers(ctx, tx, dependent, 1, []string{blocker}); err != nil {
			t.Fatal(err)
		}
		for _, enabled := range []bool{false, true, false} {
			rows, err := Load(ctx, tx, WithMergeRule(records, enabled, ghrepo.Renames{}), testProject, []string{dependent})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{blocker}
			if enabled {
				want = nil
			}
			if got := Unfinished(rows, dependent); !slices.Equal(got, want) {
				t.Fatalf("merge rule %t: unstarted issue waits on %v, want %v", enabled, got, want)
			}
			if got := UnfinishedStarted(rows, record.Issue{Key: dependent, Generation: 1}); !slices.Equal(got, want) {
				t.Fatalf("merge rule %t: started issue waits on %v, want %v", enabled, got, want)
			}
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER", Seq: 2, Status: record.Carry("done")}); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, WithMergeRule(records, false, ghrepo.Renames{}), testProject, []string{dependent})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, dependent); len(got) != 0 {
			t.Fatalf("done blocker holds %v with the merge rule off", got)
		}
	})
}
