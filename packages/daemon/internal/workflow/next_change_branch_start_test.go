package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
// the second and third.
//
// The faults it catches: a branch start that reads the snapshot, under which the branch is read
// against acme/deploy's head and left where it stands with a next-change-workspace notice (every
// row fails); one that takes the first own-repository merge the daemon heard (the second row
// fails); and one that takes the own-repository merge the daemon applied last (the third row
// fails).
func TestANextChangeResetsItsBranchFromTheOwnMergeBesideALinkedSnapshot(t *testing.T) {
	t.Parallel()
	nine := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	own42 := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: "head", MergedAt: nine}
	own43 := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43", HeadSHA: "head-43", MergedAt: nine.Add(time.Hour)}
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := noCheckEngine()
			root := stepRoot(t, pool, phase.Merging)
			apply := applyFacts(t, pool, engine)
			links := []intake.PullRequestLink{deployLink}
			if len(tc.merges) > 1 {
				links = append(links, intake.PullRequestLink{Repo: "sjawhar/legion", Number: 43})
			}
			mustSpend(t, "the links", apply("linked", linkEvent(t, pool, root.Key, "", 2, links...)))
			mustSpend(t, "the read of "+linkedPR, apply("read-6990", linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")))
			if len(tc.merges) > 1 {
				mustSpend(t, "the read of sjawhar/legion#43", apply("read-43", linkRead(root.Key, "sjawhar/legion", 43, record.PullRequestOpen, "fix/other")))
			}
			for _, merged := range tc.merges {
				mustSpend(t, prName(merged.Repo, merged.Number)+"'s merge", apply("merged-"+prName(merged.Repo, merged.Number), merged))
			}
			mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", linked))
			closedDone(t, pool, root.Key, "the merge of "+linkedPR)
			if got := storedIssue(t, pool, root.Key).Merge; got.Repo != deployLink.Repo || got.Number != deployLink.Number {
				t.Fatalf("premise: the merge snapshot of %s = %+v, want %s, made last", root.Key, got, linkedPR)
			}

			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.StartNextChange(ctx, tx, storedIssue(t, pool, root.Key), nil, ChangePlace{})
			})
			change := storedIssue(t, pool, root.Key)
			if !record.OnNextChange(change) {
				t.Fatalf("premise: %s stands on no next change after its start: %+v", root.Key, change)
			}
			if from := record.IssueBranchOf(change).From; from == nil || from.MergedHead != tc.head {
				t.Fatalf("the branch row of %s's next change starts from %+v, want the own merge's head %s", root.Key, from, tc.head)
			}
			if at := nextChangeStartAt(change); at == nil || at.MergedHead != tc.head || at.Bookmark != claim.IssueBranch(root.Key) {
				t.Fatalf("the start of %s's working copy = %+v, want %s at the own merge's head %s", root.Key, at, claim.IssueBranch(root.Key), tc.head)
			}
		})
	}
}
