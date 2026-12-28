package workflow

import (
	"fmt"
	"reflect"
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

func todaysUnmerged(at phase.Phase) string {
	return "pull request sjawhar/legion#42 of LEGION-208 closed without merging while its task \"default\" was in " + string(at)
}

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

func TestTheLastOpenPullRequestClosedUnmergedAfterAnotherMergedJudgesTheCloseAgain(t *testing.T) {
	t.Parallel()
	merging := func(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result, record.Issue) {
		t.Helper()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Merging)
		seedAt(t, pool, root, phase.Merging)
		apply := applyFacts(t, pool, noCheckEngine())
		linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
		return pool, apply, root
	}
	lastClosed := func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, root record.Issue, what string, closed intake.PullRequestClosed) {
		t.Helper()
		mustSpend(t, what, apply(fmt.Sprintf("closed-%d", closed.Number), closed))
		stillOpen(t, pool, root.Key, phase.Merging, what)
		undecided(t, pool, root.Key, what)
		if reads, want := branchReadsOf(t, pool, root.Key), readOf(closed.Repo, closed.Number); len(reads) != 1 || !reflect.DeepEqual(reads[0], want) {
			t.Fatalf("%s queued the branch reads %+v, want one: %+v", what, reads, want)
		}
	}

	t.Run("own #42 merged, then the linked one closed", func(t *testing.T) {
		pool, apply, root := merging(t)
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		stillOpen(t, pool, root.Key, phase.Merging, "the merge of #42")
		lastClosed(t, pool, apply, root, "the close of "+linkedPR, deployClosed)
		readBranches(t, pool, apply, root.Key)
		closedDone(t, pool, root.Key, "the read of the branch")
		for _, kind := range []record.NoticeKind{"pr-closed-unmerged", "pr-closed-others-open"} {
			if told := noticesOf(t, pool, root.Key, kind); len(told) != 0 {
				t.Fatalf("the close of %s sent %s %+v, want none: it closed the issue", linkedPR, kind, told)
			}
		}
	})

	t.Run("the linked one merged, then own #42 closed", func(t *testing.T) {
		pool, apply, root := merging(t)
		mustSpend(t, "the merge of "+linkedPR, apply("merged-6990", deployMerged))
		lastClosed(t, pool, apply, root, "the close of #42", ownClosed)
		readBranches(t, pool, apply, root.Key)
		stillOpen(t, pool, root.Key, phase.Merging, "the read of the branch")
		if told := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(told) != 1 || told[0].Reason != todaysUnmerged(phase.Merging) {
			t.Fatalf("the close of #42 sent pr-closed-unmerged %+v, want one: %q", told, todaysUnmerged(phase.Merging))
		}
		if told := noticesOf(t, pool, root.Key, "pr-closed-others-open"); len(told) != 0 {
			t.Fatalf("the close of #42 sent pr-closed-others-open %+v, want none: no pull request of the set is open", told)
		}
	})

	t.Run("own #42 merged, unlinked #43 open onto another base, and linked #6990 closes", func(t *testing.T) {
		pool, apply, root := merging(t)
		mustSpend(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		drafted := foundOpen
		drafted.Base = "legion/LEGION-208-ci-base"
		mustSpend(t, "the open of sjawhar/legion#43", apply("opened-43", drafted))
		if pr := storedPullRequest(t, pool, drafted.Repo, drafted.Number); pr == nil || pr.State != record.PullRequestOpen || pr.Issue != root.Key || pr.Linked {
			t.Fatalf("premise: sjawhar/legion#43 is %+v, want it recorded open for %s, not linked", pr, root.Key)
		}
		lastClosed(t, pool, apply, root, "the close of "+linkedPR, deployClosed)
		readBranches(t, pool, apply, root.Key, drafted)
		closedDone(t, pool, root.Key, "the read of the branch")
		for _, kind := range []record.NoticeKind{"pr-closed-unmerged", "pr-closed-others-open"} {
			if told := noticesOf(t, pool, root.Key, kind); len(told) != 0 {
				t.Fatalf("the close of %s sent %s %+v, want none: it closed the issue", linkedPR, kind, told)
			}
		}
		if pr := storedPullRequest(t, pool, drafted.Repo, drafted.Number); pr == nil || pr.State != record.PullRequestOpen {
			t.Fatalf("after the close of %s, #43 is %+v, want it still open on main", root.Key, pr)
		}
	})
}

func TestTheLastOpenPullRequestClosedUnmergedWithNoneMergedTellsTheArchitectAsToday(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		linked bool
		found  []intake.PullRequestOpened
	}{
		{name: "#42 alone"},
		{name: "after the linked pull request closed", linked: true},
		{name: "#42 alone, and the read finds #43 open on the branch", found: []intake.PullRequestOpened{foundOpen}},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Reviewing)
			seedAt(t, pool, root, phase.Reviewing)
			apply := applyFacts(t, pool, noCheckEngine())
			if row.linked {
				linkDeploy(t, pool, apply, root.Key, "", 2, "fix/deploy")
				mustSpend(t, "the close of "+linkedPR, apply("closed-6990", deployClosed))
				if told := noticesOf(t, pool, root.Key, "pr-closed-others-open"); len(told) != 1 || !strings.Contains(told[0].Reason, "sjawhar/legion#42") {
					t.Fatalf("the close of %s sent pr-closed-others-open %+v, want one that names sjawhar/legion#42", linkedPR, told)
				}
				if reads := branchReadsOf(t, pool, root.Key); len(reads) != 0 {
					t.Fatalf("the close of %s queued the branch reads %+v, want none: #42 is still open", linkedPR, reads)
				}
			}
			mustSpend(t, "the close of #42", apply("closed-42", ownClosed))
			if told := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(told) != 0 {
				t.Fatalf("the close of #42 sent pr-closed-unmerged %+v, want none before the read of the branch", told)
			}
			if reads := branchReadsOf(t, pool, root.Key); len(reads) != 1 || !reflect.DeepEqual(reads[0], readOf(ownClosed.Repo, ownClosed.Number)) {
				t.Fatalf("the close of #42 queued the branch reads %+v, want one: %+v", reads, readOf(ownClosed.Repo, ownClosed.Number))
			}
			readBranches(t, pool, apply, root.Key, row.found...)
			stillOpen(t, pool, root.Key, phase.Reviewing, "the read of the branch")
			if len(row.found) == 0 {
				if told := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(told) != 1 || told[0].Reason != todaysUnmerged(phase.Reviewing) {
					t.Fatalf("the close of #42 sent pr-closed-unmerged %+v, want one: %q", told, todaysUnmerged(phase.Reviewing))
				}
				return
			}
			if pr := storedPullRequest(t, pool, foundOpen.Repo, foundOpen.Number); pr == nil || pr.State != record.PullRequestOpen || pr.Issue != root.Key {
				t.Fatalf("after the read sjawhar/legion#43 is %+v, want it recorded open for %s", pr, root.Key)
			}
			if told := noticesOf(t, pool, root.Key, "pr-closed-others-open"); len(told) != 1 || !strings.Contains(told[0].Reason, "sjawhar/legion#43") ||
				!strings.Contains(told[0].Reason, "sjawhar/legion#42") {
				t.Fatalf("the read of the branch sent pr-closed-others-open %+v, want one that names #42 closed and sjawhar/legion#43 still open", told)
			}
			if told := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(told) != 0 {
				t.Fatalf("the read of the branch sent pr-closed-unmerged %+v, want none: sjawhar/legion#43 is open", told)
			}
		})
	}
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
