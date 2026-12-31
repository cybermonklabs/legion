package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	bmY = "LEGION-300"
	bmZ = "LEGION-301"
	bmX = "LEGION-410"
	bmW = "LEGION-420"
)

const bmBranch = "legion/" + bmY

func TestPullRequestMergeLeavesOtherIssuesUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		child bool
	}{
		{name: "case 1: Y in merging alone waits in verifying", at: phase.Merging},
		{name: "case 2: Y in merging with its child Z waits in verifying", at: phase.Merging, child: true},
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
			takeMergeIssue(t, pool, engine, bmY, "sjawhar/legion", 12, "merge-12", bmY+"-head")
			settleOnce(t, pool, engine, bmY)

			for _, key := range bystanders {
				if after := bystanderOf(t, pool, key); !reflect.DeepEqual(after, before[key]) {
					t.Fatalf("%s after the merges = %+v, want it as seeded, %+v", key, after, before[key])
				}
			}

			if got := issueAt(t, pool, bmY); got != phase.Verifying {
				t.Fatalf("Y stands in %s after its recorded merge, want verifying", got)
			}
			if got := noticesOf(t, pool, bmY, "pr-merged"); len(got) != 0 {
				t.Fatalf("the recorded final merge queued premature notices: %+v", got)
			}
		})
	}
}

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
		seedArchitectClaimIn(t, pool, bmY, bmZ, 3, supervise.StateWorking)
		seedPR(t, pool, pullRequest(bmZ, 13, bmBranch))
	}
}

type bystanderState struct {
	Phase phase.Phase
	Hold  *record.Hold
	Slots int
}

func bystanderOf(t *testing.T, pool *pgxpool.Pool, key string) bystanderState {
	t.Helper()
	issue := storedIssue(t, pool, key)
	return bystanderState{Phase: issue.Phase, Hold: issue.Hold, Slots: slotCount(t, pool, key)}
}
