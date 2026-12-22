package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	bmY = "LEGION-300"
	bmZ = "LEGION-301"
	bmX = "LEGION-410"
	bmW = "LEGION-420"
)

// bmBranch is the branch of Y's pull request, which the pull requests of X and Z are based on.
const bmBranch = "legion/" + bmY

// A merge leaves the phase, hold, and admission slots of other issues unchanged, including
// issues whose pull requests target the merged branch. The merging issue still advances
// to verifying from merging, or gets its own pr-merged notice in reviewing.
func TestPullRequestMergeLeavesOtherIssuesUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// at is the phase Y stands in when its pull request merges.
		at phase.Phase
		// child seeds Z, Y's child, still in the workflow with its open pull request on Y's branch.
		child bool
	}{
		{name: "case 1: Y in merging alone waits in verifying", at: phase.Merging},
		{name: "case 2: Y in merging with its child Z waits in verifying", at: phase.Merging, child: true},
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
				if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", id, merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}

			applyMerge("merged")
			applyMerge("merged-again")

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
				if len(merged) != 1 || !strings.Contains(merged[0].Reason, "sjawhar/legion#12") {
					t.Fatalf("Y's pr-merged notices = %+v, want one naming sjawhar/legion#12", merged)
				}
			default:
				if got := issueAt(t, pool, bmY); got != phase.Verifying {
					t.Fatalf("Y stands in %s after its merge, want verifying", got)
				}
				if len(merged) != 0 {
					t.Fatalf("Y's pr-merged notices = %+v, want none: the merge takes the awaitsMerge path", merged)
				}
			}
		})
	}
}

// seedBaseMergedRecords records the issues and pull requests for the merge: Y, a running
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
	seedAt(t, pool, issue(bmY, bmY, nil, at, "U"), at)
	seedTreeLifecycle(t, pool, bmY)
	seedPR(t, pool, pullRequest(bmY, 12, "main"))
	seedAt(t, pool, issue(bmX, bmX, nil, phase.Implementing, "W"), phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: bmX, Index: 0})
	seedPR(t, pool, pullRequest(bmX, 34, bmBranch))
	seedAt(t, pool, issue(bmW, bmW, nil, phase.Implementing, "X"), phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: bmW, Index: 1})
	seedPR(t, pool, pullRequest(bmW, 56, "main"))
	if child {
		seedAt(t, pool, issue(bmZ, bmY, new(bmY), phase.Implementing, "V"), phase.Implementing)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutSlot(t.Context(), tx, record.Slot{Issue: bmZ, Index: 2})
		})
		seedArchitectClaimIn(t, pool, bmY, bmZ, 3, supervise.StateWorking, "")
		seedPR(t, pool, pullRequest(bmZ, 13, bmBranch))
	}
}

// bystanderState is the state the merge must leave unchanged on other issues.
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
