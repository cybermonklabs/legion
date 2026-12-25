package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var ownClosed = intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head", UpdatedAt: linkedAt.Add(2 * time.Minute)}

var foundOpen = intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head-43",
	URL: "https://github.com/sjawhar/legion/pull/43", UpdatedAt: linkedAt.Add(3 * time.Minute)}

func branchReadsOf(t *testing.T, pool *pgxpool.Pool, key string) []record.PullRequestBranchRead {
	t.Helper()
	var reads []record.PullRequestBranchRead
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindPullRequestBranchRead)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindPullRequestBranchRead, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the branch read row %d of %s: %v", row.id, key, err)
		}
		reads = append(reads, payload.(record.PullRequestBranchRead))
	}
	return reads
}

func readBranches(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, key string, open ...intake.PullRequestOpened) {
	t.Helper()
	rows := issueOutboxOf(t, pool, key, string(record.OutboxKindPullRequestBranchRead))
	reads := branchReadsOf(t, pool, key)
	if len(reads) != 1 {
		t.Fatalf("the outbox holds %d reads of the branches of %s (%+v), want the one the close of its last open pull request queued", len(reads), key, reads)
	}
	if _, err := pool.Exec(t.Context(), "delete from outbox where id = $1", rows[0].id); err != nil {
		t.Fatalf("end the branch read row %d of %s: %v", rows[0].id, key, err)
	}
	read := reads[0]
	mustSpend(t, "the read of the branches of "+key, apply(fmt.Sprintf("branch-read-%s-%d", key, rows[0].id),
		intake.PullRequestBranchReadDone{Issue: key, Generation: read.Generation, Repo: read.Repo, Number: read.Number, Open: open}))
}

func undecided(t *testing.T, pool *pgxpool.Pool, key, after string) {
	t.Helper()
	for _, kind := range []record.NoticeKind{"pr-closed-unmerged", "pr-closed-others-open"} {
		if told := noticesOf(t, pool, key, kind); len(told) != 0 {
			t.Fatalf("after %s %s's architect holds %s %+v, want none before the read of its branches", after, key, kind, told)
		}
	}
}

func readOf(repo string, number int) record.PullRequestBranchRead {
	return record.PullRequestBranchRead{Generation: 1, Repo: repo, Number: number, Branches: []string{"legion/LEGION-208"}}
}

func noneOpenAfter(key, repo string, number int) intake.PullRequestBranchReadDone {
	return intake.PullRequestBranchReadDone{Issue: key, Generation: 1, Repo: repo, Number: number}
}

func TestCloseNoticesNameTheClosedPullRequestsTaskPhase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		known  bool
		found  bool
		merged bool
	}{
		{name: "another pull request is already recorded open", known: true},
		{name: "the branch read finds another pull request open", found: true},
		{name: "the branch read finds no pull request open"},
		{name: "the pull request merges before its task reaches merging", merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := noCheckEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"b"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)})
			seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
			seedTaskBranch(t, pool, root.Key, "b", claim.IssueBranch(root.Key)+".b")
			stillOpen(t, pool, root.Key, phase.Implementing, "seeding the two task phases")
			peer := foundOpen
			peer.Branch = claim.IssueBranch(root.Key) + ".b"
			peer.HeadSHA = "head-b"
			if tc.known {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: peer.Repo, Number: peer.Number,
					Branch: peer.Branch, Base: peer.Base, HeadSHA: peer.HeadSHA, Failing: []string{}})
			}
			apply := applyFacts(t, pool, engine)
			if tc.merged {
				mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{
					Repo: ownClosed.Repo, Number: ownClosed.Number, HeadSHA: ownClosed.HeadSHA, MergeSHA: "merge-a", Base: "main",
					MergedAt: ownClosed.UpdatedAt}))
			} else {
				mustSpend(t, "the close of #42", apply("closed-42", ownClosed))
			}
			if tc.known {
				if reads := branchReadsOf(t, pool, root.Key); len(reads) != 0 {
					t.Fatalf("the close queued branch reads %+v, want none while #43 is recorded open", reads)
				}
			} else if !tc.merged {
				undecided(t, pool, root.Key, "the close of #42")
				if tc.found {
					readBranches(t, pool, apply, root.Key, peer)
				} else {
					readBranches(t, pool, apply, root.Key)
				}
			}
			kind, other := record.NoticeKind("pr-closed-unmerged"), record.NoticeKind("pr-closed-others-open")
			want := []string{"sjawhar/legion#42", root.Key, "task \"a\"", string(phase.Reviewing)}
			if tc.known || tc.found {
				kind, other = other, kind
				want = append(want, "sjawhar/legion#43")
			}
			if tc.merged {
				kind = "pr-merged"
			}
			told := noticesOf(t, pool, root.Key, kind)
			if len(told) != 1 {
				t.Fatalf("the close sent %s %+v, want one notice", kind, told)
			}
			for _, fragment := range want {
				if !strings.Contains(told[0].Reason, fragment) {
					t.Fatalf("the close notice = %q, want it to name %q", told[0].Reason, fragment)
				}
			}
			if strings.Contains(told[0].Reason, string(phase.Implementing)) {
				t.Fatalf("the close notice = %q, want task a's reviewing phase, not the issue's implementing phase", told[0].Reason)
			}
			if told := noticesOf(t, pool, root.Key, other); len(told) != 0 {
				t.Fatalf("the close also sent %s %+v, want none", other, told)
			}
			stillOpen(t, pool, root.Key, phase.Implementing, "the close notice")
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
			assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
		})
	}
}
