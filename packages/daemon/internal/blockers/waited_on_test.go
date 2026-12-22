package blockers

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// WaitedOn judges the line over the project's own slots: a slot another project's issue holds in
// the same database is no holder of this project's, so the stored decision, which names no
// holder, stays current and orders the line.
func TestWaitedOnJudgesTheLineOverTheProjectsOwnSlots(t *testing.T) {
	pool := migratedPool(t)
	records := record.NewStore()
	ctx := context.Background()
	now := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	const first, second, other = "LEGION-1", "LEGION-2", "OTHER-1"
	issue := func(key, project, status string, at phase.Phase) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: project, Title: key, Phase: at, Generation: 1, Status: status,
			HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		for _, put := range []record.Issue{
			issue(first, testProject, "todo", phase.Admitted),
			issue(second, testProject, "todo", phase.Admitted),
			issue(other, "OTHER", "in_progress", phase.Implementing),
		} {
			if err := recordtest.WriteIssue(ctx, tx, records, put); err != nil {
				t.Fatalf("put %s: %v", put.Key, err)
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: other, Index: 0, AdmittedAt: now.Add(-time.Hour)}); err != nil {
			t.Fatalf("put the slot of %s: %v", other, err)
		}
		decision := record.RankDecision{Project: testProject, Setting: record.BoardRankAlone, ReadAt: now.Add(-time.Minute),
			Bands: []record.RankBand{{Band: record.BandAll, Starting: []string{second, first}}}, Holders: []record.RankHolder{},
			First: second, Waiting: []string{first, second}}
		if err := records.PutRankState(ctx, tx, testProject, record.RankState{Decision: &decision}); err != nil {
			t.Fatalf("put the rank state: %v", err)
		}
	})
	inTx(t, pool, func(tx pgx.Tx) {
		_, _, facts, line, err := waitedOnJudgement(ctx, tx, records, testProject, nil, ghrepo.Renames{}, now)
		if err != nil {
			t.Fatalf("judge what %s waits on: %v", testProject, err)
		}
		if !facts.RankCurrent {
			t.Errorf("the decision is not current (%q), want it current: %s's slot is no holder of %s", facts.RankReason, other, testProject)
		}
		waiting := make([]string, len(line))
		for i, entry := range line {
			waiting[i] = entry.Issue.Key
		}
		if want := []string{second, first}; !slices.Equal(waiting, want) {
			t.Errorf("the line = %v, want %v in the decision's order", waiting, want)
		}
	})
}

func TestWaitedOnRefreshesProvisionalLinksEvenWhileDone(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), migratedPool(t)
	now := time.Unix(100, 0).UTC()
	records := record.NewStoreWithBlockerMerges(testProject, time.Minute, func() time.Time { return now })
	const first, second, blocker, closed, final, open = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-6"
	inTx(t, pool, func(tx pgx.Tx) {
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		for i, key := range []string{second, first} {
			issue := record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Generation: 1,
				Status: "in_progress", HandedOver: true, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main"}
			_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
			check(err)
			check(records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: i, AdmittedAt: now}))
			check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject,
				Seq: 1, Status: record.Carry(issue.Status), Blockers: record.Carry([]string{blocker, closed, final, open})}))
			_, err = records.AcceptBlockerMerges(ctx, tx, key, 1, "done", []string{blocker})
			check(err)
			_, err = records.AcceptBlockerMerges(ctx, tx, key, 1, "merge", []string{final})
			check(err)
		}
		mirror := func(key string, seq int64, status string) {
			t.Helper()
			check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: key, Project: testProject,
				Seq: seq, Status: record.Carry(status)}))
		}
		mirror(blocker, 1, record.DoneStatus)
		mirror(closed, 1, record.DoneStatus)
		mirror(final, 1, "in_progress")
		mirror(open, 1, "in_progress")
		want := map[string][]string{blocker: {first, second}, open: {first, second}}
		assertReads := func(readMerges bool, label string) {
			t.Helper()
			reads, err := WaitedOn(ctx, tx, records, testProject, nil, ghrepo.Renames{}, now, readMerges)
			check(err)
			if !readMerges {
				if len(reads.MergeReads) != 0 {
					t.Errorf("%s: switch off requested %v", label, reads.MergeReads)
				}
				return
			}
			if !maps.EqualFunc(reads.MergeReads, want, slices.Equal[[]string]) {
				t.Errorf("%s: merge reads = %v, want %v", label, reads.MergeReads, want)
			}
		}
		assertReads(true, "done blocker")
		mirror(blocker, 2, "in_progress")
		assertReads(true, "reopened blocker")
		assertReads(false, "switch off")
	})
}
