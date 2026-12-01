package workflow

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The issues of TestBaseMergedNotice: the root whose pull request merges (Y), a child of it (Z),
// the root of another tree (X), and a root of a third tree (W).
const (
	bmY = "LEGION-300"
	bmZ = "LEGION-301"
	bmX = "LEGION-410"
	bmW = "LEGION-420"
)

// bmBranch is the branch of Y's pull request, which the pull requests of X and Z are based on.
const bmBranch = "legion/" + bmY

// The merge of a pull request tells the architect of each open pull request the record holds on
// the merged pull request's branch, whose issue it records on that repository, that its base
// merged, once for that merge, in whatever phase the merged issue stands (merged, tellBaseMerged,
// ownPullRequest). Each case records a root Y with its open pull request #12 on branch
// legion/LEGION-300 (base main); X, the root of another tree, whose open pull request #34 is based
// on legion/LEGION-300; and W, the root of a third tree, whose open pull request #56 is based on
// main. The merge of #12 is applied twice, under two delivery ids, as GitHub's redelivery of a
// webhook does:
//
//   - Y in merging with no other issue of its tree in the workflow: the merge closes Y.
//   - Y in merging with its child Z still in the workflow, Z's architect claim working and Z's open
//     pull request #13 based on legion/LEGION-300: Y's close waits for Z and Y's architect is told
//     so (the pr-merged notice).
//   - the same tree with Y in reviewing: the merge leaves Y in reviewing with its pr-merged notice.
//
// After the first merge the outbox holds exactly one base-merged notice on X's issue, and in the
// two cases with Z exactly one on Z's issue, each a record of the kind on the list, whose reader is
// the architect, with the merged pull request #12 and its issue, the merge commit, the branch and
// the stacked pull request, and with no sentence in `reason`;
// W's pull request sits on another branch and Y's is the one that merged, so neither has one.
// The redelivery writes no base-merged notice anywhere, since the merge's guard finds the pull
// request recorded merged. The notice moves nothing: X, Z and W keep the phase, the hold and the
// admission slot they were seeded with. Y's own outcome is what merged gives it in each case: done,
// waiting in merging with its pr-merged notice, or in reviewing with its pr-merged notice.
//
// The notice goes to the architect the walk of every notice of its issue reaches: the walk of a
// base-merged notice starts at the issue itself, not at its parent
// (record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) is false). The walk
// read from the record (record.ReadOwnerWalk) over the tree the issue's stored record names gives
// X's notice to X, since every walk from a tree root ends at the root, and Z's to Z: with Z's own
// architect claim working, the walk from Z (not from its parent Y, the tree root, where it would
// end at Y) stops at Z (record.OwningIssue).
func TestBaseMergedNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// at is the phase Y stands in when its pull request merges.
		at phase.Phase
		// child seeds Z, Y's child, still in the workflow with its open pull request on Y's branch.
		child bool
	}{
		{name: "case 1: Y in merging alone closes", at: phase.Merging},
		{name: "case 2: Y in merging waits for its child Z", at: phase.Merging, child: true},
		{name: "case 3: Y in reviewing with its child Z", at: phase.Reviewing, child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, tc.at, tc.child)
			bystanders := []string{bmX, bmW}
			if tc.child {
				bystanders = append(bystanders, bmZ)
			}
			before := map[string]bystanderState{}
			for _, key := range bystanders {
				before[key] = bystanderOf(t, pool, key)
			}

			engine := testEngine(config.DesignGateRootIssues, nil)
			merge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 12, MergeSHA: "merge-12"}
			applyMerge := func(id string) {
				t.Helper()
				if result, err := intake.ApplyFact(context.Background(), pool, "github", id, merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}

			applyMerge("merged")
			if entry, ok := texts.Lookup(record.BaseMergedNotice); !ok || entry.Form != texts.Notice || !slices.Equal(entry.Readers, []claim.Role{claim.RoleArchitect}) {
				t.Fatalf("the list holds %+v for %s, want a notice whose reader is the architect", entry, record.BaseMergedNotice)
			}
			mergedRef := texts.PullRequestRef("sjawhar/legion", 12)
			// stacked is, for each issue told, the number of its open pull request on the merged branch.
			stacked := map[string]int{bmX: 34}
			if tc.child {
				stacked[bmZ] = 13
			}
			for key, number := range stacked {
				want := record.Notice{Kind: record.BaseMergedNotice, Issue: key, PullRequest: mergedRef, MergedIssue: bmY, MergeCommit: "merge-12",
					Branch: bmBranch, StackedPullRequest: texts.PullRequestRef("sjawhar/legion", number)}
				if told := noticesOf(t, pool, key, record.BaseMergedNotice); len(told) != 1 || !reflect.DeepEqual(told[0], want) {
					t.Fatalf("the base-merged notices of %s = %+v, want one holding %+v", key, told, want)
				}
			}
			for _, key := range []string{bmW, bmY} {
				if told := noticesOf(t, pool, key, record.BaseMergedNotice); len(told) != 0 {
					t.Fatalf("the base-merged notices of %s = %+v, want none", key, told)
				}
			}
			assertNoticeCount(t, pool, record.BaseMergedNotice, len(stacked))

			if record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) {
				t.Fatal("the walk of a base-merged notice starts at the issue's parent, want at the issue")
			}
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			// routes is, for each issue told, the issue whose architect owns its notice.
			type route struct{ issue, owner string }
			routes := []route{{issue: bmX, owner: bmX}}
			if tc.child {
				routes = append(routes, route{issue: bmZ, owner: bmZ})
			}
			told := make([]record.Issue, len(routes))
			for i, r := range routes {
				told[i] = storedIssue(t, pool, r.issue)
			}
			owners := make([]string, len(routes))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for i := range routes {
					walk, err := record.ReadOwnerWalk(t.Context(), record.NewStore(), tx, project, told[i].Tree)
					if err != nil {
						return err
					}
					owners[i] = walk.Owner(told[i], record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect))
				}
				return nil
			})
			for i, r := range routes {
				if owners[i] != r.owner {
					t.Fatalf("the base-merged notice of %s is owned by %s, want %s", r.issue, owners[i], r.owner)
				}
			}

			applyMerge("merged-again")
			assertNoticeCount(t, pool, record.BaseMergedNotice, len(stacked))

			for _, key := range bystanders {
				if after := bystanderOf(t, pool, key); !reflect.DeepEqual(after, before[key]) {
					t.Fatalf("%s after the merges = %+v, want it as seeded, %+v", key, after, before[key])
				}
			}

			merged := noticesOf(t, pool, bmY, "pr-merged")
			switch {
			case tc.at == phase.Reviewing:
				if got := issueAt(t, pool, bmY); got != phase.Reviewing {
					t.Fatalf("Y stands in %s after its merge, want reviewing", got)
				}
				if len(merged) != 1 || merged[0].PullRequest != mergedRef || merged[0].Phase != phase.Reviewing || len(merged[0].WaitingFor) != 0 || merged[0].Reason != "" {
					t.Fatalf("Y's pr-merged notices = %+v, want one naming %s and the phase reviewing that Y stood in", merged, mergedRef)
				}
			case tc.child:
				if got := issueAt(t, pool, bmY); got != phase.Merging {
					t.Fatalf("Y stands in %s after its merge, want merging while Z is in the workflow", got)
				}
				if len(merged) != 1 || merged[0].PullRequest != mergedRef || !slices.Equal(merged[0].WaitingFor, []string{bmZ}) || merged[0].Reason != "" ||
					merged[0].StatusNotTakenYet != record.StatusNotTakenYet || merged[0].EndChildRule != record.EndChildRule {
					t.Fatalf("Y's pr-merged notices = %+v, want one naming %s and waiting for %s, with the sentence on a status not taken yet and the rule that ends a child", merged, mergedRef, bmZ)
				}
			default:
				if got := issueAt(t, pool, bmY); got != phase.Done {
					t.Fatalf("Y stands in %s after its merge, want done", got)
				}
				if len(merged) != 0 {
					t.Fatalf("Y's pr-merged notices = %+v, want none: the merge closed it", merged)
				}
			}
		})
	}
}

// seedBaseMergedRecords records the issues and pull requests of TestBaseMergedNotice: Y, a running
// root in at, with its open pull request #12 on bmBranch, based on main; X and W, running roots of
// trees of their own in implementing, each holding an admission slot, X's open pull request #34
// based on bmBranch and W's #56 on main; and, where child is set, Z, a child of Y in implementing
// holding a slot, its architect claim working, its open pull request #13 based on bmBranch.
func seedBaseMergedRecords(t *testing.T, pool *pgxpool.Pool, at phase.Phase, child bool) {
	t.Helper()
	issue := func(key, tree string, parent *string, stands phase.Phase, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: tree, Parent: parent,
			Project: "LEGION", Title: key, Phase: stands, Generation: 3, Status: PhaseStatus(stands), Rank: rank, LastDispatchSeq: 1}
	}
	pullRequest := func(key string, number int, base string) record.PullRequest {
		return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number, Branch: "legion/" + key, Base: base,
			HeadSHA: key + "-head", Failing: []string{}}
	}
	seedIssue(t, pool, issue(bmY, bmY, nil, at, "U"))
	seedTreeLifecycle(t, pool, bmY)
	seedPR(t, pool, pullRequest(bmY, 12, "main"))
	seedIssue(t, pool, issue(bmX, bmX, nil, phase.Implementing, "W"))
	seedSlot(t, pool, record.Slot{Issue: bmX, Index: 0})
	seedPR(t, pool, pullRequest(bmX, 34, bmBranch))
	seedIssue(t, pool, issue(bmW, bmW, nil, phase.Implementing, "X"))
	seedSlot(t, pool, record.Slot{Issue: bmW, Index: 1})
	seedPR(t, pool, pullRequest(bmW, 56, "main"))
	if child {
		seedIssue(t, pool, issue(bmZ, bmY, new(bmY), phase.Implementing, "V"))
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutSlot(t.Context(), tx, record.Slot{Issue: bmZ, Index: 2})
		})
		seedArchitectClaimIn(t, pool, bmY, bmZ, 3, supervise.StateWorking, "")
		seedPR(t, pool, pullRequest(bmZ, 13, bmBranch))
	}
}

// bystanderState is what a base-merged notice must leave of an issue it is written on, or of one
// it passes over: its phase, its hold and how many admission slots it holds.
type bystanderState struct {
	Phase phase.Phase
	Hold  *record.Hold
	Slots int
}

// bystanderOf is key's bystanderState as the record holds it now.
func bystanderOf(t *testing.T, pool *pgxpool.Pool, key string) bystanderState {
	t.Helper()
	issue := storedIssue(t, pool, key)
	return bystanderState{Phase: issue.Phase, Hold: issue.Hold, Slots: slotCount(t, pool, key)}
}
