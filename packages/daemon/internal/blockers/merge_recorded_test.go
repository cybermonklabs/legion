package blockers

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A blocker the daemon records is judged from its own pull_requests rows, which GitHub's events
// keep, with no read: its merge into the issue's default branch ends the wait, an open pull request
// beside it holds the wait, and a reopen of the blocker from done after the merge, timed by its
// event, holds it again. The turn reads no merge of such a blocker once its history and
// attribution are known, and a started issue that accepted the merge as admission judged it keeps
// its slot when a pull request opens on the blocker's branch.
func TestARecordedBlockerIsJudgedFromItsPullRequestRecords(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, started, blocker = "LEGION-1", "LEGION-2", "LEGION-9"
	pull := func(number int, state record.PullRequestState) record.PullRequest {
		pr := record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: number, Branch: "legion/" + blocker, Base: "main", State: state, HeadSHA: "head"}
		if state == record.PullRequestMerged {
			pr.MergedAt = mergedAt
		}
		return pr
	}
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		seedMergeWaiter(t, tx, records, started, blocker, "verifying")
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
			t.Fatal(err)
		}
		recorded := record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying", Phase: phase.Merging, Generation: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
		if err := recordtest.WriteIssue(ctx, tx, records, recorded); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPullRequest(ctx, tx, pull(7, record.PullRequestMerged)); err != nil {
			t.Fatal(err)
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		rows, err := Load(ctx, tx, records, testProject, []string{waiting})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); len(got) != 0 {
			t.Fatalf("with its one pull request merged into main the blocker holds %s on %v, want nothing", waiting, got)
		}
		keys, _, merges, _, err := WaitedOn(ctx, tx, records, testProject, nil, now)
		if err != nil || len(merges) != 1 || merges[0].Issue != blocker || !merges[0].TrackOnly || slices.Contains(keys, blocker) {
			t.Fatalf("the turn reads keys %v and merges %+v (%v), want %s listed for its track alone and no read of it", keys, merges, err, blocker)
		}
		acceptAsAdmissionDoes(t, tx, records, now)
		if err := records.PutPullRequest(ctx, tx, pull(8, record.PullRequestOpen)); err != nil {
			t.Fatal(err)
		}
		rows, err = Load(ctx, tx, records, testProject, []string{waiting, started})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a pull request open beside the merged one the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{}); len(got) != 0 {
			t.Fatalf("the started issue waits on %v, want nothing: it accepted the merge before the pull request opened", got)
		}
	})
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "done")
		recorded := record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "done", Phase: phase.Done, Generation: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}
		if err := recordtest.WriteIssue(ctx, tx, records, recorded); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPullRequest(ctx, tx, pull(7, record.PullRequestMerged)); err != nil {
			t.Fatal(err)
		}
		knowTrack(t, tx, records, blocker, 1, "done")
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 2, Status: "in_progress", At: mergedAt.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{waiting})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("after the blocker was reopened from done its earlier merge holds %s on %v, want %s", waiting, got, blocker)
		}
	})
}

// A pull request a recorded blocker links, on another issue's branch, reopened after the blocker's
// merge takes no slot from an issue that started while the blocker had merged: the issue accepted
// the merge as admission judged it, whatever path then records the reopen, while an issue that has
// not started waits again.
func TestALinkedPullRequestReopenedTakesNoSlotFromAStartedIssue(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, started, blocker = "LEGION-1", "LEGION-2", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		seedMergeWaiter(t, tx, records, started, blocker, "verifying")
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
			Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
			t.Fatal(err)
		}
		linked := record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 9, Branch: "legion/LEGION-3", Base: "main", State: record.PullRequestClosed, HeadSHA: "head9"}
		for _, pr := range []record.PullRequest{
			{Issue: blocker, Repo: "acme/widgets", Number: 7, Branch: "legion/" + blocker, Base: "main", State: record.PullRequestMerged, HeadSHA: "head7", MergedAt: mergedAt},
			linked,
		} {
			if err := records.PutPullRequest(ctx, tx, pr); err != nil {
				t.Fatal(err)
			}
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		acceptAsAdmissionDoes(t, tx, records, now)
		linked.State = record.PullRequestOpen
		if err := records.PutPullRequest(ctx, tx, linked); err != nil {
			t.Fatal(err)
		}
		rows, err := Load(ctx, tx, records, testProject, []string{waiting, started})
		if err != nil {
			t.Fatal(err)
		}
		if got := Unfinished(rows, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the issue that has not started waits on %v, want %s: the reopened pull request holds it", got, blocker)
		}
		if got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{}); len(got) != 0 {
			t.Fatalf("the started issue waits on %v, want nothing: it accepted the merge before the linked pull request reopened", got)
		}
	})
}

// A recorded blocker's linked pull request in another repository counts once the read of the link
// kept that repository's default branch: until then the merge is unread and holds the wait.
func TestARecordedBlockersLinkedMergeCountsOnceItsDefaultBranchIsKept(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
			Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
			t.Fatal(err)
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: blocker, Repo: "other/repo", Number: 11, Branch: "work", Base: "trunk",
			State: record.PullRequestMerged, HeadSHA: "head11", MergedAt: mergedAt}); err != nil {
			t.Fatal(err)
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		judge := func() []string {
			rows, err := Load(ctx, tx, records, testProject, []string{waiting})
			if err != nil {
				t.Fatal(err)
			}
			return Unfinished(rows, waiting)
		}
		if got := judge(); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with the linked repository's default branch unread the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		if err := records.PutRepositoryDefaultBranch(ctx, tx, "Other/Repo", "trunk"); err != nil {
			t.Fatal(err)
		}
		if got := judge(); len(got) != 0 {
			t.Fatalf("with the linked repository's default branch kept the blocker holds %s on %v, want nothing", waiting, got)
		}
	})
}

// A recorded blocker's planned merge is a merge from its task's branch in the blocker's own
// repository, the issue's GitHub repository compared without case: a merged pull request of the
// blocker from a branch of the planned name in another repository, merged into that repository's
// default branch, ends no wait, and the same merge in the blocker's repository, spelt in another
// case, ends it.
func TestARecordedBlockersPlannedMergeIsInItsOwnRepository(t *testing.T) {
	for _, tc := range []struct {
		name, repo, base string
		ends             bool
	}{
		{name: "a merge from the planned branch name in another repository", repo: "other/repo", base: "trunk"},
		{name: "control: the merge in the blocker's repository, spelt in another case", repo: "Acme/Widgets", base: "main", ends: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			records := record.NewStore()
			const waiting, blocker = "LEGION-1", "LEGION-9"
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
				if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
					Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
					t.Fatal(err)
				}
				version := record.PlanVersion{Issue: blocker, Generation: 1, Version: 1, Source: record.PlanSourceDefault, GivenAt: mergedAt}
				task := record.PlanTask{Issue: blocker, Generation: 1, Task: "default", PlanVersion: 1, Merges: true, Branch: "legion/" + blocker,
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
				step := record.PlanStep{Issue: blocker, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation"}
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
					t.Fatal(err)
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: blocker, Repo: tc.repo, Number: 11, Branch: "legion/" + blocker, Base: tc.base,
					State: record.PullRequestMerged, HeadSHA: "head11", MergedAt: mergedAt}); err != nil {
					t.Fatal(err)
				}
				if err := records.PutRepositoryDefaultBranch(ctx, tx, "other/repo", "trunk"); err != nil {
					t.Fatal(err)
				}
				knowTrack(t, tx, records, blocker, 1, "verifying")
				got := unfinishedOf(t, tx, records, waiting)
				if tc.ends && len(got) != 0 {
					t.Fatalf("with the planned merge in %s the blocker holds %s on %v, want nothing", tc.repo, waiting, got)
				}
				if !tc.ends && !slices.Equal(got, []string{blocker}) {
					t.Fatalf("with the planned branch's name merged in %s the blocker holds %s on %v, want %s", tc.repo, waiting, got, blocker)
				}
			})
		})
	}
}

// A recorded blocker whose record still names the repository a configured rename moved
// (repository_renames: acme/widgets-legacy to acme/widgets) has its planned merge in either name:
// read through the merge rule that holds the renames (WithMergeRule), its merge recorded under the
// new name ends the wait; its control, the same read with no rename configured, holds it.
func TestARecordedBlockersPlannedMergeCountsUnderAConfiguredRename(t *testing.T) {
	moved, err := ghrepo.NewRenames([]ghrepo.Rename{ghrepo.MustRename("acme/widgets-legacy", "acme/widgets")})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		renames ghrepo.Renames
		ends    bool
	}{
		{name: "the rename configured", renames: moved, ends: true},
		{name: "control: no rename configured"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			records := record.NewStore()
			const waiting, blocker = "LEGION-1", "LEGION-9"
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
				if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
					Phase: phase.Merging, Generation: 1, Repo: "acme/widgets-legacy", DefaultBranch: "main", GitHubRepo: "acme/widgets-legacy", HandedOver: true}); err != nil {
					t.Fatal(err)
				}
				version := record.PlanVersion{Issue: blocker, Generation: 1, Version: 1, Source: record.PlanSourceDefault, GivenAt: mergedAt}
				task := record.PlanTask{Issue: blocker, Generation: 1, Task: "default", PlanVersion: 1, Merges: true, Branch: "legion/" + blocker,
					State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
				step := record.PlanStep{Issue: blocker, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation"}
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
					t.Fatal(err)
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 11, Branch: "legion/" + blocker, Base: "main",
					State: record.PullRequestMerged, HeadSHA: "head11", MergedAt: mergedAt}); err != nil {
					t.Fatal(err)
				}
				if err := records.PutRepositoryDefaultBranch(ctx, tx, "acme/widgets", "main"); err != nil {
					t.Fatal(err)
				}
				knowTrack(t, tx, records, blocker, 1, "verifying")
				rows, err := Load(ctx, tx, WithMergeRule(records, true, tc.renames), testProject, []string{waiting})
				if err != nil {
					t.Fatal(err)
				}
				got := Unfinished(rows, waiting)
				if tc.ends && len(got) != 0 {
					t.Fatalf("with the rename configured the blocker holds %s on %v, want nothing", waiting, got)
				}
				if !tc.ends && !slices.Equal(got, []string{blocker}) {
					t.Fatalf("with no rename configured the blocker holds %s on %v, want %s", waiting, got, blocker)
				}
			})
		})
	}
}

// A newer read that changes nothing still moves the fence, so a read made between two equal reads
// and written after both changes nothing: here the late read would release the issue that waits,
// though the newest read shows the second pull request open again.
func TestAnUnchangedNewerReadMovesTheFence(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	open := record.BlockerPullRequest{Repo: "other/repo", Number: 2, State: record.PullRequestOpen}
	closed := open
	closed.State = record.PullRequestClosed
	first, late, last := *readMerge(mergedPull(1), open), *readMerge(mergedPull(1), closed), *readMerge(mergedPull(1), open)
	first.ReadAt, late.ReadAt, last.ReadAt = now, now.Add(time.Minute), now.Add(2*time.Minute)
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, "LEGION-1", "OTHER-9", "verifying")
		for _, read := range []record.BlockerMerge{first, last, late} {
			if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
				t.Fatal(err)
			}
		}
		rows, err := Load(ctx, tx, records, testProject, []string{"LEGION-1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := rows["OTHER-9"].Merge; got == nil || !got.ReadAt.Equal(last.ReadAt) {
			t.Fatalf("the stored read = %+v, want the newest read, at %s", got, last.ReadAt)
		}
		if got := Unfinished(rows, "LEGION-1"); !slices.Equal(got, []string{"OTHER-9"}) {
			t.Fatalf("the issue waits on %v, want OTHER-9: the newest read shows a pull request open", got)
		}
	})
}

// A link of a recorded blocker the record holds no pull request of — its read pending, or refused
// — names a pull request whose state is unread, and it holds the wait beside the merged one.
func TestALinkWithNoReadPullRequestHoldsARecordedBlockersWait(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	for _, refused := range []record.LinkRefusal{"", record.LinkRefusedUnreadable} {
		inTx(t, pool, func(tx pgx.Tx) {
			seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
			knowTrack(t, tx, records, blocker, 1, "verifying")
			if err := records.ReplacePullRequestLinks(ctx, tx, blocker, []record.PullRequestLink{{Issue: blocker, Repo: "acme/widgets", Number: 12, Refused: refused}}); err != nil {
				t.Fatal(err)
			}
			if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
				t.Fatalf("with a link refused %q and no pull request read of it, the blocker holds %s on %v, want %s", refused, waiting, got, blocker)
			}
		})
	}
}

// Dispatch's pull requests of a recorded blocker are part of what it must merge: one the record
// holds no row of has an unread state and holds the wait, and once Dispatch moves it off the issue
// it holds nothing. Until a read of the issue says which pull requests Dispatch attributes to it,
// the attribution is unknown and holds the wait, and the turn reads it.
func TestDispatchsPullRequestOfARecordedBlockerHoldsUntilTheRecordHoldsIt(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with Dispatch's pull requests of the blocker unknown it holds %s on %v, want %s", waiting, got, blocker)
		}
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: its attribution and history are unknown", got, blocker)
		}
		knowTrack(t, tx, records, blocker, 1, "verifying")
		if got := mergeReadsOf(t, tx, records, now); len(got) != 0 {
			t.Fatalf("with its history and attribution known the turn reads the merges of %v, want none", got)
		}
		attributed := intake.DispatchResultChanged{Key: blocker, Seq: 3, Attribution: &intake.PullRequestAttribution{Repo: "other/repo", Number: 20, Reached: true}}
		if _, err := mirror.Apply(ctx, tx, attributed); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a pull request Dispatch attributes and the record holds no row of, the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		left := intake.DispatchResultChanged{Key: blocker, Seq: 4, Attribution: &intake.PullRequestAttribution{Repo: "other/repo", Number: 20}}
		if _, err := mirror.Apply(ctx, tx, left); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("once Dispatch moved the pull request off the blocker, it holds %s on %v, want nothing", waiting, got)
		}
	})
}

// The reopen that voids a recorded blocker's earlier merge is timed by its Dispatch event, not by
// when the daemon applied it: a merge after the reopen counts though the event is applied later.
// A reopen the daemon saw only through a read, with no time, makes the history unknown, which
// holds the wait until a read of the event log times it.
func TestARecordedBlockersReopenIsTimedByItsEvent(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		knowTrack(t, tx, records, blocker, 1, "done")
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 2, Status: "in_progress", At: mergedAt.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("with the merge after the reopen's event the blocker holds %s on %v, want nothing", waiting, got)
		}
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 3, Status: "done", At: mergedAt.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 5, Status: "in_progress"}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a reopen seen only through a read the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
	})
}

// A blocker of this project the daemon does not record is judged from the turn's stored read of
// its merge, and the Dispatch events the mirror applies carry its moves from done: a merge the
// read found counts for nothing once an event has reopened the blocker after it, before the turn
// reads the blocker again.
func TestAnEventsReopenVoidsTheStoredMergeOfAnUnrecordedBlocker(t *testing.T) {
	ctx := context.Background()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	for _, tc := range []struct {
		name     string
		reopened time.Time
		held     bool
	}{
		{name: "a reopen after the merge", reopened: mergedAt.Add(time.Minute), held: true},
		{name: "a reopen before the merge", reopened: mergedAt.Add(-time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			records := record.NewStore()
			mirror := NewMirror(records, testProject)
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, waiting, blocker, "done")
				read := *readMerge(mergedPull(1))
				read.Issue, read.Seq = blocker, 2
				if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
					t.Fatal(err)
				}
				for _, event := range []intake.DispatchIssue{
					{Key: blocker, Seq: 2, Status: "done", At: tc.reopened.Add(-time.Hour)},
					{Key: blocker, Seq: 3, Status: "in_progress", At: tc.reopened},
				} {
					if _, err := mirror.Apply(ctx, tx, event); err != nil {
						t.Fatal(err)
					}
				}
				want := []string{}
				if tc.held {
					want = []string{blocker}
				}
				if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, want) {
					t.Fatalf("with %s the blocker holds %s on %v, want %v", tc.name, waiting, got, want)
				}
			})
		})
	}
}

func TestUnrecordedBlockerReopenedWithoutDoneEventHolds(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	mirror := NewMirror(records, testProject)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "done")
		read := *readMerge(mergedPull(1))
		read.Issue, read.Seq = blocker, 2
		if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
			t.Fatal(err)
		}
		if _, err := mirror.Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 3, Status: "in_progress", At: mergedAt.Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("reopened blocker waits = %v, want %s until its history is read", got, blocker)
		}
	})
}

func TestDoneRecordedBlockerWithoutTrackIsReadForStartedDependent(t *testing.T) {
	for _, merged := range []bool{true, false} {
		t.Run(fmt.Sprintf("merged=%t", merged), func(t *testing.T) {
			pool := migratedPool(t)
			ctx := context.Background()
			records := record.NewStore()
			now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
			const started, blocker = "LEGION-2", "LEGION-9"
			inTx(t, pool, func(tx pgx.Tx) {
				seedMergeWaiter(t, tx, records, started, blocker, "done")
				if err := records.PutSlot(ctx, tx, record.Slot{Issue: started, Index: 0, AdmittedAt: now}); err != nil {
					t.Fatal(err)
				}
				if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "done", Phase: phase.Done, Generation: 1, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", HandedOver: true}); err != nil {
					t.Fatal(err)
				}
				state := record.PullRequestClosed
				pr := record.PullRequest{Issue: blocker, Repo: "acme/widgets", Number: 7, Branch: "legion/" + blocker, Base: "main", HeadSHA: "head", State: state}
				if merged {
					pr.State, pr.MergedAt = record.PullRequestMerged, mergedAt
				}
				if err := records.PutPullRequest(ctx, tx, pr); err != nil {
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
				if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
					t.Fatalf("track reads = %v, want %s", got, blocker)
				}
				knowTrack(t, tx, records, blocker, 1, "done")
				history := record.BlockerPRHistory{Repo: pr.Repo, Number: pr.Number, CreatedAt: mergedAt.Add(-time.Hour),
					Base: "main", DefaultBranch: "main"}
				if merged {
					history.MergedAt = mergedAt
					history.Events = []record.BlockerPREvent{{Type: "merged", At: mergedAt}}
				} else {
					history.Events = []record.BlockerPREvent{{Type: "closed", At: mergedAt}}
				}
				read := record.BlockerWindowRead{Blocker: blocker, CurrentKnown: true, CurrentSeq: 2, Complete: true,
					Recorded: []record.BlockerPullRequest{{Repo: pr.Repo, Number: pr.Number}},
					Events: []json.RawMessage{
						json.RawMessage(`{"seq":1,"issue_key":"LEGION-9","type":"issue.created","created_at":"2026-12-13T10:00:00Z","payload":{"status":"done","external_links":[]}}`),
						json.RawMessage(`{"seq":2,"issue_key":"LEGION-9","type":"issue.updated","created_at":"2026-12-13T13:01:00Z","payload":{"status":"in_progress","external_links":[]}}`),
					},
					Pulls: []record.BlockerPRHistory{history}}
				if _, err := NewMirror(records, testProject).Apply(ctx, tx, intake.DispatchIssue{Key: blocker, Seq: 2, Status: "in_progress",
					At: now.Add(time.Minute), WindowReads: []record.BlockerWindowRead{read}}); err != nil {
					t.Fatal(err)
				}
				rows, err = Load(ctx, tx, records, testProject, []string{started})
				if err != nil {
					t.Fatal(err)
				}
				got := waitsOf(rows, record.Issue{Key: started, Tree: started, Phase: phase.Implementing, Generation: 1}, record.LineFacts{})
				if merged && len(got) != 0 || !merged && !slices.Equal(got, []string{blocker}) {
					t.Fatalf("reopened blocker waits = %v, merged=%t", got, merged)
				}
			})
		})
	}
}

func TestDoneBlockerEndsTheWaitEvenWhenPullRequestsAreUnknownOrOpen(t *testing.T) {
	merged := mergedPull(1)
	for _, tc := range []struct {
		name  string
		merge *record.BlockerMerge
	}{
		{"unread", nil},
		{"unknown set", &record.BlockerMerge{}},
		{"known empty", &record.BlockerMerge{Known: true}},
		{"open", &record.BlockerMerge{Known: true, PullRequests: []record.BlockerPullRequest{{State: record.PullRequestOpen}}}},
		{"merged beside open", &record.BlockerMerge{Known: true, HistoryKnown: true, PullRequests: []record.BlockerPullRequest{merged, {State: record.PullRequestOpen}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := map[string]Row{"blocker": {Status: doneStatus, Merge: tc.merge}}
			if !finished(rows, "blocker") {
				t.Fatal("done blocker holds the wait")
			}
		})
	}
}

// Dispatch attributes every pull request that names an issue to it, and the read of a recorded
// blocker takes them all: one of them still open holds the wait though the pull request on the
// blocker's own branch merged, and the daemon holds no row of it.
func TestAnOpenPullRequestDispatchAttributesHoldsARecordedBlockersWait(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		if err := records.PutBlockerTrack(ctx, tx, record.BlockerTrack{Issue: blocker, Seq: 1, Status: "verifying", HistoryKnown: true,
			AttributionKnown: true, Attributed: []record.BlockerPullRequest{
				{Repo: "acme/widgets", Number: 8, State: record.PullRequestOpen},
				{Repo: "acme/widgets", Number: 7, State: record.PullRequestMerged},
			}}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with a pull request Dispatch attributes still open the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
	})
}

// A pull request Dispatch attributes to a recorded blocker that the record holds no row of is
// judged by what Dispatch says of it until the turn reads it from GitHub: open it holds the wait,
// and merged it holds none, though the branch it merged into is unread. The turn reads such a
// merged pull request, and its read is what proves the merge into the default branch.
func TestAnAttributedPullRequestOutsideTheRecordIsJudgedByDispatchAndTheTurnsRead(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	attributes := func(tx pgx.Tx, seq int64, state record.PullRequestState) {
		t.Helper()
		if err := records.PutBlockerTrack(ctx, tx, record.BlockerTrack{Issue: blocker, Seq: seq, Status: "verifying", HistoryKnown: true,
			AttributionKnown: true, Attributed: []record.BlockerPullRequest{{Repo: "other/repo", Number: 20, State: state}}}); err != nil {
			t.Fatal(err)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		seedRecordedMergedBlocker(t, tx, records, waiting, blocker)
		attributes(tx, 1, record.PullRequestOpen)
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with the pull request Dispatch attributes open the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		attributes(tx, 2, record.PullRequestMerged)
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("with that pull request merged the blocker holds %s on %v, want nothing: its own merge into main stands", waiting, got)
		}
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: only a read keeps a pull request outside the record current", got, blocker)
		}
	})
}

// A recorded blocker whose only merge is a pull request Dispatch attributes that the record holds
// no row of waits for the turn's read of that pull request: until the read the branch it merged
// into is unknown, which holds the wait, and the read that finds it merged into the default branch
// of its repository ends it.
func TestTheTurnsReadProvesTheMergeOfAnAttributedPullRequestOutsideTheRecord(t *testing.T) {
	pool := migratedPool(t)
	ctx := context.Background()
	records := record.NewStore()
	now := time.Date(2026, 12, 13, 14, 0, 0, 0, time.UTC)
	const waiting, blocker = "LEGION-1", "LEGION-9"
	inTx(t, pool, func(tx pgx.Tx) {
		seedMergeWaiter(t, tx, records, waiting, blocker, "verifying")
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: blocker, Tree: blocker, Project: testProject, Title: blocker, Status: "verifying",
			Phase: phase.Merging, Generation: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}); err != nil {
			t.Fatal(err)
		}
		if err := records.PutBlockerTrack(ctx, tx, record.BlockerTrack{Issue: blocker, Seq: 1, Status: "verifying", HistoryKnown: true,
			AttributionKnown: true, Attributed: []record.BlockerPullRequest{{Repo: "other/repo", Number: 20, State: record.PullRequestMerged}}}); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("with the branch its only merge went into unread the blocker holds %s on %v, want %s", waiting, got, blocker)
		}
		if got := mergeReadsOf(t, tx, records, now); !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the turn reads the merges of %v, want %s: the pull request it must read is outside the record", got, blocker)
		}
		read := record.BlockerMerge{Issue: blocker, ReadAt: now, PullRequests: []record.BlockerPullRequest{mergedPull(20)}}
		if err := records.PutBlockerMerge(ctx, tx, read); err != nil {
			t.Fatal(err)
		}
		if got := unfinishedOf(t, tx, records, waiting); len(got) != 0 {
			t.Fatalf("with the turn's read of its merge into the default branch the blocker holds %s on %v, want nothing", waiting, got)
		}
	})
}
