package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
//   - Y in merging with no Dispatch child: the merge queues Y's close, a status write, and Y stays
//     in merging until Dispatch shows it done.
//   - Y in merging with its Dispatch child Z in work, Z's architect claim working and Z's open
//     pull request #13 based on legion/LEGION-300: Y's close waits for Z and Y's architect is told
//     so (the pr-merged notice).
//   - the same issues with Y in reviewing: the merge leaves Y in reviewing with its pr-merged
//     notice.
//
// After the first merge the outbox holds exactly one base-merged notice on X's issue, and in the
// two cases with Z exactly one on Z's issue, each to the architect and naming both pull requests;
// W's pull request sits on another branch and Y's is the one that merged, so neither has one.
// The redelivery writes no base-merged notice anywhere, since the merge's guard finds the pull
// request recorded merged. The notice moves nothing: X, Z and W keep the phase, the hold and the
// admission slot they were seeded with. Y's own outcome is what merged gives it in each case: its
// close queued, waiting in merging with its pr-merged notice, or in reviewing with its pr-merged
// notice.
//
// The notice goes to the architect the walk of every notice of its issue reaches: the walk of a
// base-merged notice starts at the issue itself, not at its parent
// (record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) is false). The walk
// read from the record (record.ReadOwnerWalk) over each issue's Dispatch chain gives X's notice to
// X, since a root's walk ends at itself, and Z's to Z: with Z's own architect claim working, the
// walk from Z (not from its parent Y, where it would end at Y) stops at Z (record.OwningIssue).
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
			want := map[string]string{bmX: "pull request #34 of " + bmX}
			if tc.child {
				want[bmZ] = "pull request #13 of " + bmZ
			}
			for key, names := range want {
				told := noticesOf(t, pool, key, record.BaseMergedNotice)
				if len(told) != 1 || told[0].Role != claim.RoleArchitect ||
					!strings.Contains(told[0].Reason, "pull request #12 of "+bmY) || !strings.Contains(told[0].Reason, names) {
					t.Fatalf("the base-merged notices of %s = %+v, want one to the architect naming pull request #12 of %s and %s", key, told, bmY, names)
				}
			}
			for _, key := range []string{bmW, bmY} {
				if told := noticesOf(t, pool, key, record.BaseMergedNotice); len(told) != 0 {
					t.Fatalf("the base-merged notices of %s = %+v, want none", key, told)
				}
			}
			assertNoticeCount(t, pool, record.BaseMergedNotice, len(want))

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
					walk, err := record.ReadOwnerWalk(t.Context(), record.NewStore(), tx, project, []string{told[i].Key})
					if err != nil {
						return err
					}
					owners[i] = walk.Owner(told[i].Key, record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect))
				}
				return nil
			})
			for i, r := range routes {
				if owners[i] != r.owner {
					t.Fatalf("the base-merged notice of %s is owned by %s, want %s", r.issue, owners[i], r.owner)
				}
			}

			applyMerge("merged-again")
			assertNoticeCount(t, pool, record.BaseMergedNotice, len(want))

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
				reason := "pull request #12 merged while " + bmY + " was in reviewing, not merging"
				if len(merged) != 1 || merged[0].Reason != reason {
					t.Fatalf("Y's pr-merged notices = %+v, want one reading %q", merged, reason)
				}
			case tc.child:
				if got := issueAt(t, pool, bmY); got != phase.Merging {
					t.Fatalf("Y stands in %s after its merge, want merging while its Dispatch child Z is not done", got)
				}
				reason := waitingForTree(bmY, 12, []string{bmZ + " (in_progress)"})
				if len(merged) != 1 || merged[0].Reason != reason {
					t.Fatalf("Y's pr-merged notices = %+v, want one reading %q", merged, reason)
				}
			default:
				// The close is a status write: Y stays in merging until Dispatch shows it done
				// (closeMerged, writeClose, closeLanded).
				if got := storedIssue(t, pool, bmY); got.Phase != phase.Merging || got.PendingClose == nil {
					t.Fatalf("Y stands in %s with pending close %+v after its merge, want merging with its close queued", got.Phase, got.PendingClose)
				}
				if len(merged) != 0 {
					t.Fatalf("Y's pr-merged notices = %+v, want none: the merge queued its close", merged)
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
