package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A next change starts its branch, which stands in the issue's own repository, from the newest
// merge of the run it leaves in that repository (record.Issue.NextChangeStart, branchStartOf), and
// never from the merge snapshot, which can be a linked merge of another repository: the branch row
// its first phase queues (record.IssueBranchOf) and the start of its working copy
// (nextChangeStartAt) name that merge's head, so the branch move finds the branch at it and moves
// it with nobody told (TestABranchAtTheMergedHeadMovesToTheBase). LEGION-208, in merging, links
// acme/deploy#6990 and, in the second and third rows, sjawhar/legion#43 of its own repository. Its
// own #42 and #43 merge at their own heads, at 09:00 and 10:00, their events heard in that order
// (the second row) or the other (the third), and #6990 merges at 11:00, the snapshot. The next
// change's branch starts from #42's head in the first row and from #43's, the later merged_at, in
// the second and third. In the fourth row #42 closes unmerged before #6990 merges, which leaves
// LEGION-208 in merging, since no merge of its own moves it out, so the test stands it in verifying
// at #6990's merge (verifiesAtTheLinkedMerge). Its run merged nothing in the issue's own repository
// and nothing on the branch merged: the branch row names no merge to start from, which makes the
// branch at the default branch only where GitHub holds none, the change has no start at the branch,
// and the start of a role that its first phase queues carries none, so the daemon's start neither
// waits for a merged head nor tells the architect of one (startMergedHead and noStartMergedHead run
// only for a start that carries it). In the fifth row a first next change starts from #42; that
// change's run merges only acme/deploy#7001, linked on the issue, and a second next change starts:
// it starts from no merge, and its record names none, so its branch row names no merge and it has
// no start at the branch.
//
// The faults it catches: a branch start that reads the snapshot, under which the branch is read
// against acme/deploy's head and left where it stands with a next-change-workspace notice (every
// row fails); one that takes the first own-repository merge the daemon heard (the second row
// fails); one that takes the own-repository merge the daemon applied last (the third row fails);
// a start at the default branch with no merged head where the run merged nothing in the issue's
// own repository, whose role starts wait for a head no event ever gives (the fourth row fails);
// and a start that keeps the earlier change's start merge where the run it leaves merged nothing
// in the issue's own repository, under which the second change's branch starts from #42 (the
// fifth row fails).
func TestANextChangeResetsItsBranchFromTheOwnMergeBesideALinkedSnapshot(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	own42 := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "head", MergedAt: nine}
	own43 := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, Base: "release", MergeSHA: "merge-43", HeadSHA: "head-43", MergedAt: nine.Add(time.Hour)}
	linked := deployMerged
	linked.MergedAt = nine.Add(2 * time.Hour)
	for _, tc := range []struct {
		name   string
		merges []intake.PullRequestMerged
		head   string
	}{
		{"the task's own merge, then a later linked merge", []intake.PullRequestMerged{own42}, own42.HeadSHA},
		{"two own-repository merges heard in merged_at order, then a later linked merge", []intake.PullRequestMerged{own42, own43}, own43.HeadSHA},
		{"two own-repository merges heard in the other order, then a later linked merge", []intake.PullRequestMerged{own43, own42}, own43.HeadSHA},
		{"the task's own pull request closed unmerged, then the linked merge", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := noCheckEngine()
			root := stepRoot(t, pool, phase.Merging)
			seedAt(t, pool, root, phase.Merging)
			apply := applyFacts(t, pool, engine)
			links := []intake.PullRequestLink{deployLink}
			if len(tc.merges) > 1 {
				links = append(links, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43})
			}
			mustSpend(t, "the links", apply("linked", linkEvent(t, pool, root.Key, "", 2, links...)))
			mustSpend(t, "the read of "+linkedPR, apply("read-6990", linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+root.Key)))
			if len(tc.merges) > 1 {
				read := linkRead(root.Key, own43.Repo, own43.Number, record.PullRequestOpen, "legion/"+root.Key)
				read.Base = own43.Base
				mustSpend(t, "the read of sjawhar/legion#43", apply("read-43", read))
			}
			for _, merged := range tc.merges {
				mustSpend(t, prName(merged.Repo, merged.Number)+"'s merge", apply("merged-"+prName(merged.Repo, merged.Number), merged))
			}
			if len(tc.merges) == 0 {
				mustSpend(t, "the close of #42 unmerged", apply("closed-42", ownClosed))
			}
			mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", linked))
			if len(tc.merges) == 0 {
				verifiesAtTheLinkedMerge(t, pool, root.Key, linked)
			}
			closedDone(t, pool, root.Key, "the merge of "+linkedPR)
			if got := storedIssue(t, pool, root.Key).Merge; got.Repo != deployLink.Repo || got.Number != deployLink.Number {
				t.Fatalf("premise: the merge snapshot of %s = %+v, want %s, made last", root.Key, got, linkedPR)
			}

			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				_, err := engine.StartNextChange(ctx, tx, storedIssue(t, pool, root.Key), nil, ChangePlace{})
				return err
			})
			change := storedIssue(t, pool, root.Key)
			if !record.OnNextChange(change) {
				t.Fatalf("premise: %s stands on no next change after its start: %+v", root.Key, change)
			}
			if len(tc.merges) == 0 {
				startsAtNoBranch(t, pool, engine, change)
				return
			}
			if from := record.IssueBranchOf(change).From; from == nil || from.MergedHead != tc.head {
				t.Fatalf("the branch row of %s's next change starts from %+v, want the own merge's head %s", root.Key, from, tc.head)
			}
			if at := nextChangeStartAt(change); at == nil || at.MergedHead != tc.head || at.Bookmark != claim.IssueBranch(root.Key) {
				t.Fatalf("the start of %s's working copy = %+v, want %s at the own merge's head %s", root.Key, at, claim.IssueBranch(root.Key), tc.head)
			}
		})
	}

	t.Run("a second change whose run merged only a linked pull request of another repository", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := noCheckEngine()
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, engine)
		mustSpend(t, "the link of "+linkedPR, apply("linked", linkEvent(t, pool, root.Key, "", 2, deployLink)))
		mustSpend(t, "the read of "+linkedPR, apply("read-6990", linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "legion/"+root.Key)))
		mustSpend(t, "#42's merge", apply("merged-42", own42))
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", linked))
		closedDone(t, pool, root.Key, "the merge of "+linkedPR)
		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.StartNextChange(ctx, tx, storedIssue(t, pool, root.Key), nil, ChangePlace{})
			return err
		})
		first := storedIssue(t, pool, root.Key)
		if at := nextChangeStartAt(first); !record.OnNextChange(first) || first.NextChangeStart.Number != own42.Number || at == nil || at.MergedHead != own42.HeadSHA {
			t.Fatalf("premise: the first next change of %s starts from %+v at %+v, want #42 at %s", root.Key, first.NextChangeStart, at, own42.HeadSHA)
		}

		// The first change's run merges acme/deploy#7001 alone. The facts leave the issue in
		// merging, since no merge of its own moves it out (closeAwaitingMerge), and no fact of this
		// rig ends the change there, so the test ends it (Issue.NextChange) and stands the issue in
		// verifying at that merge, as verifiesAtTheLinkedMerge does, where the judge of a close
		// starts the next change (startChangeIfDue).
		late := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7001}
		lateMerged := intake.PullRequestMerged{Repo: late.Repo, Number: late.Number, MergeSHA: "merge-7001", HeadSHA: "head-7001",
			MergedAt: nine.Add(3 * time.Hour)}
		first.Phase, first.Status = phase.Merging, "in_progress"
		seedAt(t, pool, first, phase.Merging)
		mustSpend(t, "the link of acme/deploy#7001", apply("linked-7001", linkEvent(t, pool, root.Key, "", 3, deployLink, late)))
		mustSpend(t, "the read of acme/deploy#7001", apply("read-7001", linkRead(root.Key, late.Repo, late.Number, record.PullRequestOpen, "legion/"+root.Key)))
		mustSpend(t, "the merge of acme/deploy#7001", apply("merged-7001", lateMerged))
		if pr := storedPullRequest(t, pool, late.Repo, late.Number); pr == nil || pr.State != record.PullRequestMerged || !pr.Linked {
			t.Fatalf("premise: after its merge acme/deploy#7001 is %+v, want it merged and linked by %s", pr, root.Key)
		}
		ended := storedIssue(t, pool, root.Key)
		if ended.Phase != phase.Merging || ended.Generation != first.Generation {
			t.Fatalf("premise: after the merge of acme/deploy#7001 %s stands in %s at generation %d, want merging at %d: no merge of its own moved it",
				root.Key, ended.Phase, ended.Generation, first.Generation)
		}
		ended.Phase, ended.Status, ended.NextChange = phase.Verifying, "testing", 0
		seedAt(t, pool, ended, phase.Verifying)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, root.Key, record.Merge{Number: lateMerged.Number, Head: lateMerged.HeadSHA,
				SHA: lateMerged.MergeSHA, Base: "main", Repo: lateMerged.Repo, MergedAt: lateMerged.MergedAt})
			return err
		})

		factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			_, err := engine.StartNextChange(ctx, tx, storedIssue(t, pool, root.Key), nil, ChangePlace{})
			return err
		})
		second := storedIssue(t, pool, root.Key)
		if !record.OnNextChange(second) || second.Generation != first.Generation+1 {
			t.Fatalf("premise: after the second start %s stands on generation %d with the next change %d, want the next change %d",
				root.Key, second.Generation, second.NextChange, first.Generation+1)
		}
		if second.NextChangeStart != (record.Merge{}) {
			t.Fatalf("the second next change of %s starts from %+v, want no merge: its run merged nothing in its own repository", root.Key, second.NextChangeStart)
		}
		if from := record.IssueBranchOf(second).From; from != nil {
			t.Fatalf("the branch row of %s's second next change starts from %+v, want no merge", root.Key, from)
		}
		if at := nextChangeStartAt(second); at != nil {
			t.Fatalf("the start of %s's working copy on its second next change = %+v, want no start at the branch", root.Key, at)
		}
	})
}

// verifiesAtTheLinkedMerge stands key, whose own pull request closed with no merge and whose linked
// merge stands in its run, in verifying at the status testing with that linked merge as its merge
// snapshot, where the judge of a close starts a next change (startChangeIfDue). The facts leave it
// in merging with its architect told, since no merge of its own moves it out (closeAwaitingMerge).
func verifiesAtTheLinkedMerge(t *testing.T, pool *pgxpool.Pool, key string, linked intake.PullRequestMerged) {
	t.Helper()
	issue := storedIssue(t, pool, key)
	if issue.Phase != phase.Merging {
		t.Fatalf("premise: after the close of #42 and the merge of %s %s stands in %s, want merging: no merge of its own moved it", linkedPR, key, issue.Phase)
	}
	issue.Phase, issue.Status = phase.Verifying, "testing"
	seedAt(t, pool, issue, phase.Verifying)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, key, record.Merge{Number: linked.Number, Head: linked.HeadSHA, SHA: linked.MergeSHA,
			Base: "main", Repo: linked.Repo, MergedAt: linked.MergedAt})
		return err
	})
}

// startsAtNoBranch fails the test unless change, a next change whose run merged nothing in the
// issue's own repository, starts at no branch: its branch row starts from no merge, it has no
// start at the branch, and its first phase, started through the engine with its approved design
// kept, queues the branch row with no merge and at least one start of a role of the change's
// generation, none carrying a start at the branch.
func startsAtNoBranch(t *testing.T, pool *pgxpool.Pool, engine *Engine, change record.Issue) {
	t.Helper()
	if from := record.IssueBranchOf(change).From; from != nil {
		t.Errorf("the branch row of %s's next change starts from %+v, want no merge: its run merged nothing in its own repository", change.Key, from)
	}
	if at := nextChangeStartAt(change); at != nil {
		t.Errorf("the start of %s's working copy = %+v, want no start at the branch: its run merged nothing in its own repository", change.Key, at)
	}
	seedGate(t, pool, record.DesignGate{Issue: change.Key, Step: record.DesignStepSpec, ArtifactID: "spec-" + change.Key, LatestVersion: 2, ApprovedVersion: new(2)})
	firstStep(t, pool, engine, change.Key)
	var branches []record.IssueBranch
	for _, row := range issueOutboxOf(t, pool, change.Key, string(record.OutboxKindIssueBranch)) {
		var branch record.IssueBranch
		if err := json.Unmarshal(row.payload, &branch); err != nil {
			t.Fatalf("decode the branch row %d of %s: %v", row.id, change.Key, err)
		}
		if branch.Generation == change.Generation {
			branches = append(branches, branch)
		}
	}
	if len(branches) != 1 || branches[0].From != nil {
		t.Fatalf("the branch rows of %s's next change = %+v, want one that starts from no merge", change.Key, branches)
	}
	var starts, others []record.SuperviseRequest
	for _, row := range issueOutboxOf(t, pool, change.Key, "supervise") {
		start := decodeSupervise(t, row)
		if start.Op == "start" && start.Task != "" && start.Phase != "" && start.Generation == change.Generation && start.CheckLook == 0 {
			starts = append(starts, start)
			continue
		}
		others = append(others, start)
	}
	if len(starts) == 0 {
		t.Fatalf("the first phase of %s's next change queued no start of a role; the supervise rows it holds: %+v", change.Key, others)
	}
	for _, start := range starts {
		if start.StartAt != nil {
			t.Errorf("the start of %s's %s on its next change carries the start at the branch %+v, want none: there is no merged head to move past",
				change.Key, start.Role, start.StartAt)
		}
	}
}
