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

// The merge of a pull request tells the architect of each open pull request of another issue the
// record holds on the merged pull request's branch that its base merged, once for that merge, in
// whatever phase the merged issue stands (merged, tellBaseMerged). Each case records a root Y with
// its open pull request #12 on branch legion/LEGION-300 (base main); X, the root of another tree,
// whose open pull request #34 is based on legion/LEGION-300; and W, the root of a third tree, whose
// open pull request #56 is based on main. The merge of #12 is applied twice, under two delivery
// ids, as GitHub's redelivery of a webhook does:
//
//   - Y in merging with no other issue of its tree in the workflow: the merge closes Y.
//   - Y in merging with its child Z still in the workflow, Z's open pull request #13 based on
//     legion/LEGION-300: Y's close waits for Z and its architect is told so (the pr-merged notice).
//   - the same tree with Y in reviewing: the merge leaves Y in reviewing with its pr-merged notice.
//
// After the first merge the outbox holds exactly one base-merged notice on X's issue, and in the
// two cases with Z exactly one on Z's issue, each to the architect and naming both pull requests;
// W's pull request sits on another branch and Y's is the one that merged, so neither has one.
// The redelivery writes no base-merged notice anywhere, since the merge's guard finds the pull
// request recorded merged. The notice moves nothing: X, Z and W keep the phase, the hold and the
// admission slot they were seeded with. Y's own outcome is what merged gives it in each case: done,
// waiting in merging with its pr-merged notice, or in reviewing with its pr-merged notice.
//
// The notice goes to the architect the walk of every notice of its issue reaches: the walk of a
// base-merged notice starts at the issue itself, not at its parent
// (record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) is false). Over the
// trees as the record holds them, with X's own architect claim holding its role and Z's own not
// holding it, the walk gives X's notice to X, a tree root whose notices its own architect owns, and
// Z's to Y, the root above Z, whose architect owns the notices of a child whose own architect does
// not run (record.OwningIssue).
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
			if got := baseMergedRows(t, pool); got != len(want) {
				t.Fatalf("the outbox holds %d base-merged notices after the merge, want %d", got, len(want))
			}

			if record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) {
				t.Fatal("the walk of a base-merged notice starts at the issue's parent, want at the issue")
			}
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			xArchitect, err := claim.NewToken(project, bmX, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			runs := func(token claim.Token) bool { return token == xArchitect }
			if owner := record.OwningIssue(project, treeRecords(t, pool, bmX), storedIssue(t, pool, bmX), false, runs); owner != bmX {
				t.Fatalf("X's base-merged notice is owned by %s, want %s", owner, bmX)
			}
			if tc.child {
				if owner := record.OwningIssue(project, treeRecords(t, pool, bmY), storedIssue(t, pool, bmZ), false, runs); owner != bmY {
					t.Fatalf("Z's base-merged notice is owned by %s, want %s", owner, bmY)
				}
			}

			applyMerge("merged-again")
			if got := baseMergedRows(t, pool); got != len(want) {
				t.Fatalf("the outbox holds %d base-merged notices after the redelivered merge, want the %d of the first", got, len(want))
			}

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
					t.Fatalf("Y stands in %s after its merge, want merging while Z is in the workflow", got)
				}
				reason := "pull request #12 merged, and " + bmY + "'s close is waiting for " + bmZ + ", still in the workflow. " +
					bmY + " closes once the last of them leaves the workflow. " + record.StatusNotTakenYet + " " + record.EndChildRule
				if len(merged) != 1 || merged[0].Reason != reason {
					t.Fatalf("Y's pr-merged notices = %+v, want one reading %q", merged, reason)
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
// holding a slot, its open pull request #13 based on bmBranch.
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

// baseMergedRows is how many base-merged notices the outbox holds, on any issue.
func baseMergedRows(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var got int
	if err := pool.QueryRow(t.Context(), "select count(*) from outbox where kind = $1 and payload->>'kind' = $2",
		string(record.OutboxKindNotice), string(record.BaseMergedNotice)).Scan(&got); err != nil {
		t.Fatalf("count the base-merged notices: %v", err)
	}
	return got
}

// treeRecords is the tree of root as the owner walk reads it: its issues as the record holds them,
// by key (record.TreeByKey).
func treeRecords(t *testing.T, pool *pgxpool.Pool, root string) map[string]record.Issue {
	t.Helper()
	var members []record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		members, err = record.NewStore().TreeIssues(t.Context(), tx, root)
		return err
	})
	return record.TreeByKey(members)
}
