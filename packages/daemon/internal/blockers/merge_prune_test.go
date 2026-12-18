package blockers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestTickPrunesUnreferencedBlockerFactsAndOldAcceptances(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
		knowTrack(t, tx, records, "OTHER-9", 1, "verifying")
		knowTrack(t, tx, records, "OTHER-10", 1, "verifying")
		if _, err := tx.Exec(ctx, `insert into blocker_acceptances (dependent, blocker, generation) values
			('LEGION-1', 'OTHER-9', 1), ('LEGION-1', 'OTHER-10', 0), ('LEGION-1', 'OTHER-11', 1)`); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{}); err != nil {
			t.Fatal(err)
		}
		var tracked, old, current int
		if err := tx.QueryRow(ctx, `select
			(select count(*) from blocker_tracks where issue = 'OTHER-10'),
			(select count(*) from blocker_acceptances where dependent = 'LEGION-1' and generation = 0),
			(select count(*) from blocker_acceptances where dependent = 'LEGION-1' and generation = 1)`).Scan(&tracked, &old, &current); err != nil {
			t.Fatal(err)
		}
		if tracked != 0 || old != 0 || current != 2 {
			t.Fatalf("unreferenced tracks=%d, old acceptances=%d, current acceptances=%d", tracked, old, current)
		}
	})
}

func TestAReaddedBlockerKeepsItsAcceptedMergeForTheStartedGeneration(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const started, blocker = "LEGION-2", "OTHER-9"
	now := mergedAt.Add(time.Hour)
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, started, blocker, "verifying")
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
			t.Fatal(err)
		}
		merged := *readMerge(mergedPull(1))
		merged.Seq, merged.Status = 1, "verifying"
		if err := records.PutBlockerMerge(ctx, tx, merged); err != nil {
			t.Fatal(err)
		}
		acceptAsAdmissionDoes(t, tx, records, now)
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: started, Project: testProject,
			Seq: 2, Blockers: record.Carry([]string{})}); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.ControllerTick{}); err != nil {
			t.Fatal(err)
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: started, Project: testProject,
			Seq: 3, Blockers: record.Carry([]string{blocker})}); err != nil {
			t.Fatal(err)
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: "OTHER",
			Seq: 2, Status: record.Carry("in_progress")}); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{started})
		if err != nil {
			t.Fatal(err)
		}
		issue := record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}
		if got := waitsOf(rows, issue, record.LineFacts{}); len(got) != 0 {
			t.Fatalf("the started generation waits on %v after re-adding its accepted blocker", got)
		}
		issue.Generation = 2
		if got := waitsOf(rows, issue, record.LineFacts{}); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the next generation waits on %v, want %s", got, blocker)
		}
	})
}

func TestPruningAndCrossProjectDependencyUpdatesShareTheFactLock(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
		knowTrack(t, tx, records, "OTHER-9", 1, "verifying")
	})
	counted := pg.Wrap(pool)

	// The probe must first acquire the same lock when it is free.
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var acquired bool
	if err := probe.QueryRow(ctx, "select pg_try_advisory_xact_lock(hashtext('legion.apply_fact'))").Scan(&acquired); err != nil || !acquired {
		t.Fatalf("free fact lock acquired=%t, error=%v; want true", acquired, err)
	}
	if err := probe.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	update, err := counted.BeginRaw(pg.Worker(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer update.Rollback(ctx)
	if err := intake.SerializeFacts(ctx, update); err != nil {
		t.Fatal(err)
	}
	prune, err := counted.BeginRaw(pg.Worker(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer prune.Rollback(ctx)
	if err := prune.QueryRow(ctx, "select pg_try_advisory_xact_lock(hashtext('legion.apply_fact'))").Scan(&acquired); err != nil || acquired {
		t.Fatalf("concurrent prune acquired fact lock=%t, error=%v; want false", acquired, err)
	}
	if err := records.PutDispatchIssue(ctx, update, record.DispatchReading{Key: "LEGION-1", Project: testProject,
		Seq: 2, Blockers: record.Carry([]string{})}); err != nil {
		t.Fatal(err)
	}
	if err := records.PutDispatchIssue(ctx, update, record.DispatchReading{Key: "OTHER-20", Project: "OTHER",
		Seq: 1, Status: record.Carry("todo"), Blockers: record.Carry([]string{"OTHER-9"})}); err != nil {
		t.Fatal(err)
	}
	if err := update.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := intake.SerializeFacts(ctx, prune); err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.Apply(ctx, prune, intake.ControllerTick{}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := prune.QueryRow(ctx, "select count(*) from blocker_tracks where issue = 'OTHER-9'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("cross-project blocker tracks=%d, error=%v; want one", count, err)
	}
	if err := records.PutDispatchIssue(ctx, prune, record.DispatchReading{Key: "OTHER-20", Project: "OTHER",
		Seq: 2, Blockers: record.Carry([]string{})}); err != nil {
		t.Fatal(err)
	}
	if _, err := mirror.Apply(ctx, prune, intake.ControllerTick{}); err != nil {
		t.Fatal(err)
	}
	if err := prune.QueryRow(ctx, "select count(*) from blocker_tracks where issue = 'OTHER-9'").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unreferenced blocker tracks=%d, error=%v; want zero", count, err)
	}
}

func TestUnreferencedIssueEventsDoNotCreateBlockerTracks(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	mirror := NewMirror(record.NewStore(), testProject)
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: "LEGION-20", Seq: 1, Status: "in_progress", At: mergedAt}); err != nil {
			t.Fatal(err)
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from blocker_tracks where issue = 'LEGION-20'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("unreferenced issue has %d blocker tracks, want none", count)
		}
	})
}

// A cut is decided only by a read of its own sequence while its dependent is at its generation: a
// decision for another sequence or generation deletes nothing and accepts nothing, and the
// decision for the cut itself deletes it and accepts the merge.
func TestABlockerCutIsResolvedOnlyAtItsSequenceAndGeneration(t *testing.T) {
	t.Parallel()
	const started, blocker = "LEGION-2", "OTHER-9"
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		resolve func(cut record.BlockerCut) record.BlockerCut
		// before runs ahead of the decision.
		before  func(t *testing.T, tx pgx.Tx, records record.Store)
		decided bool
	}{
		{name: "another sequence", resolve: func(cut record.BlockerCut) record.BlockerCut { cut.Seq++; return cut }},
		{name: "another generation", resolve: func(cut record.BlockerCut) record.BlockerCut { cut.Generation++; return cut }},
		{name: "a dependent past the cut's generation", resolve: func(cut record.BlockerCut) record.BlockerCut { return cut },
			before: func(t *testing.T, tx pgx.Tx, records record.Store) {
				if err := recordtest.WriteIssue(context.Background(), tx, records, record.Issue{Key: started, Tree: started, Project: testProject,
					Title: started, Status: "todo", Phase: phase.Admitted, Generation: 2, Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "the cut itself", resolve: func(cut record.BlockerCut) record.BlockerCut { return cut }, decided: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			ctx := context.Background()
			records := record.NewStore()
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, started, blocker, "done")
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
					t.Fatal(err)
				}
				rows, err := Load(ctx, tx, records, testProject, []string{started})
				if err != nil {
					t.Fatal(err)
				}
				if err := AcceptMerges(ctx, tx, records, rows, nil, nil, record.LineFacts{},
					[]record.Issue{{Key: started, Tree: started, Generation: 1}}); err != nil {
					t.Fatal(err)
				}
				cuts, err := records.BlockerCutsOn(ctx, tx, []string{blocker})
				want := record.BlockerCut{Dependent: started, Blocker: blocker, Generation: 1, Seq: 1}
				if err != nil || len(cuts) != 1 || cuts[0] != want {
					t.Fatalf("the start past the done blocker left the cuts %+v (%v), want %+v", cuts, err, want)
				}
				if tc.before != nil {
					tc.before(t, tx, records)
				}
				if err := records.ResolveBlockerCut(ctx, tx, tc.resolve(want), true); err != nil {
					t.Fatal(err)
				}
				cuts, err = records.BlockerCutsOn(ctx, tx, []string{blocker})
				if err != nil {
					t.Fatal(err)
				}
				if left := len(cuts) == 1; left == tc.decided {
					t.Fatalf("after deciding %s the cuts are %+v, want the cut decided %t", tc.name, cuts, tc.decided)
				}
				var accepted int
				if err := tx.QueryRow(ctx, `select count(*) from blocker_acceptances where dependent = $1 and blocker = $2`, started, blocker).Scan(&accepted); err != nil {
					t.Fatal(err)
				}
				if want := map[bool]int{true: 1, false: 0}[tc.decided]; accepted != want {
					t.Fatalf("after deciding %s %s holds %d acceptances of %s, want %d", tc.name, started, accepted, blocker, want)
				}
			})
		})
	}
}
