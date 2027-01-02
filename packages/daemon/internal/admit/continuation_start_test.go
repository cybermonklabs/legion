package admit

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAContinuationsWorkerStartsAtTheMergedBaseAndHeadOfTheRunItFollows(t *testing.T) {
	t.Parallel()
	mergedAt := fixedNow.Add(-time.Hour)
	for _, row := range []struct {
		name, key      string
		merge          record.Merge
		pull, headless bool
		earlier        record.Merge
		why            string
	}{
		{name: "a merge that the snapshot names", key: "LEGION-1010",
			merge: record.Merge{Number: 41, Head: strings.Repeat("41", 20), SHA: strings.Repeat("a1", 20), Base: changeBase, Repo: "acme/widgets", MergedAt: mergedAt},
			why:   "the worker starts a missing branch at the base's current head, or merges that base into later commits, only from the base and the head that its start names"},
		{name: "a branch still at its last reviewed head", key: "LEGION-1020", pull: true,
			merge: record.Merge{Number: 42, Head: strings.Repeat("42", 20), HeadConfirmed: true, SHA: strings.Repeat("a2", 20), Base: changeBase, Repo: "acme/widgets", MergedAt: mergedAt},
			why:   "the final head of the run's merged pull request is the head that its review passed, and only a start that names it lets the worker see that the branch holds nothing after it and start it at the base's current head"},
		{name: "a change after the start of an earlier change", key: "LEGION-1030",
			earlier: record.Merge{Number: 40, Base: "main", Head: strings.Repeat("40", 20)},
			merge:   record.Merge{Number: 43, Head: strings.Repeat("43", 20), SHA: strings.Repeat("a3", 20), Base: changeBase, Repo: "acme/widgets", MergedAt: mergedAt},
			why:     "a change starts from the newest merge of the run that it follows, not from the merge that an earlier change started from"},
		{name: "a merge whose snapshot names no head", key: "LEGION-1040", pull: true, headless: true,
			merge: record.Merge{Number: 44, Head: strings.Repeat("44", 20), HeadConfirmed: true, SHA: strings.Repeat("a4", 20), Base: changeBase, Repo: "acme/widgets", MergedAt: mergedAt},
			why:   "the merged pull request's record names its final head where the merge snapshot names none, and a start without that head gives the worker no start at all"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			role := recordtest.LineRole(phase.Implementing)
			putIssue(t, pool, record.Issue{Key: row.key, Tree: row.key, Project: testProject, Title: "merged work", Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Done, Generation: changeGeneration - 1,
				Status: "done", DispatchStatus: "done", LastDispatchSeq: 15, ClosedOnChecksAt: new(fixedNow)})
			inTx(t, pool, func(tx pgx.Tx) {
				ctx, records := context.Background(), record.NewStore()
				if row.earlier.Merged() {
					if err := records.PutNextChangeStart(ctx, tx, row.key, row.earlier); err != nil {
						t.Fatalf("record the start of the earlier change of %s: %v", row.key, err)
					}
				}
				if row.pull {
					if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: row.key, Repo: row.merge.Repo, Number: row.merge.Number,
						Branch: claim.IssueBranch(row.key), Base: row.merge.Base, State: record.PullRequestMerged, HeadSHA: row.merge.Head,
						HeadConfirmed: true, MergeSHA: row.merge.SHA, MergedAt: row.merge.MergedAt}); err != nil {
						t.Fatalf("record the merged pull request #%d of %s: %v", row.merge.Number, row.key, err)
					}
				}
				snapshot := row.merge
				if row.headless {
					snapshot.Head, snapshot.HeadConfirmed = "", false
				}
				if written, err := records.PutMergeSnapshot(ctx, tx, row.key, snapshot); err != nil || !written {
					t.Fatalf("record the merge #%d of %s = %t, %v; want it written", row.merge.Number, row.key, written, err)
				}
			})
			if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				started, err := admission.engine.StartRequestedChange(ctx, tx, row.key, workflow.Request{
					Requester: record.RequesterPerson, Person: "alice", Text: "Carry the merged work on.",
				}, workflow.ChangePlace{Tree: row.key})
				if err == nil && (started == nil || started.Generation != changeGeneration || !record.OnNextChange(*started)) {
					t.Errorf("the requested change of %s started %+v, want its next change at generation %d", row.key, started, changeGeneration)
				}
				return err
			}); err != nil {
				t.Fatalf("start the requested change of %s: %v", row.key, err)
			}
			spSeedParent(t, pool, row.key, phase.Implementing, true, func(issue *record.Issue) {
				issue.Generation, issue.TreeGeneration, issue.NextChange, issue.NextChanges = changeGeneration, 1, changeGeneration, 1
			})
			spSeedPhase(t, pool, record.PhaseRow{Issue: row.key, Role: role})
			seedEntryRun(t, pool, row.key, role, record.RunEntry{Entry: seededEntry, Task: firstEntryTask(row.key), Given: firstEntryTask(row.key)}, fixedNow)
			token := putWorkerClaim(t, pool, row.key, row.key, role, changeGeneration, supervise.StateQueued)
			markGivenEntry(t, pool, token, seededEntry-1)
			pwApplied(t, pool, admission, "api", "retry-"+row.key, intake.RestartPhase{Issue: row.key, Role: role})
			settleOwedPasses(t, pool, admission)

			starts := taskedStarts(t, pool, row.key)
			if len(starts) != 1 || starts[0].Role != role || starts[0].Generation != changeGeneration {
				t.Fatalf("the worker starts of %s's next change = %+v, want one start of its %s in generation %d", row.key, starts, role, changeGeneration)
			}
			want := record.StartAt{Bookmark: claim.IssueBranch(row.key), Base: row.merge.Base, MergedHead: row.merge.Head}
			if got := starts[0].StartAt; got == nil || *got != want {
				t.Fatalf("the %s's start of %s's next change names the working-copy start %+v, want the merged base and head %+v: %s",
					role, row.key, got, want, row.why)
			}
		})
	}
}
