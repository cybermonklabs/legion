package workflow

import (
	"fmt"
	"reflect"
	"slices"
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

// noneOpenAfter is the branch read that finds no pull request open after repo#number closed.
func noneOpenAfter(key, repo string, number int) intake.PullRequestBranchReadDone {
	return intake.PullRequestBranchReadDone{Issue: key, Generation: 1, Repo: repo, Number: number}
}

// A pull request closed with no merge while another of its issue's set is open tells the architect
// in a notice of its own kind and moves nothing (dispatch://INFRA-5910 D5).
func TestAPullRequestClosedUnmergedWhileAnotherIsOpenKeepsTheOtherInTheSet(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := noCheckEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedAt(t, pool, root, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), HeadSHA: headOne, Failing: []string{}})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleImplementer, Claim: "implement-claim"})
	apply := applyFacts(t, pool, engine)
	linkDeploy(t, pool, apply, root.Key, "", 2, "legion/LEGION-208")
	mustSpend(t, "the close of "+linkedPR, apply("closed-6990", deployClosed))
	if told := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(told) != 0 {
		t.Fatalf("the close of %s sent pr-closed-unmerged %+v, want none: #42 is still open", linkedPR, told)
	}
	if told := noticesOf(t, pool, root.Key, "pr-closed-others-open"); len(told) != 1 || !strings.Contains(told[0].Reason, "sjawhar/legion#42") ||
		!strings.Contains(told[0].Reason, linkedPR) {
		t.Fatalf("the close of %s sent pr-closed-others-open %+v, want one that names it closed and sjawhar/legion#42 still open", linkedPR, told)
	}
	if reads := branchReadsOf(t, pool, root.Key); len(reads) != 0 {
		t.Fatalf("the close of %s queued the branch reads %+v, want none: #42 is still open", linkedPR, reads)
	}
	stillOpen(t, pool, root.Key, phase.Reviewing, "the close of "+linkedPR)
	if set := pullRequestSetOf(t, pool, root.Key); !slices.Contains(set, "sjawhar/legion#42") {
		t.Fatalf("after the close of %s the set of %s is %v, want sjawhar/legion#42 in it", linkedPR, root.Key, set)
	}

	mustSpend(t, "reviewer approves #42", apply("approve-42", intake.PullRequestReview{
		Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne, HeadSHA: headOne,
		Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne), SubmittedAt: linkedAt.Add(4 * time.Minute)}))
	stillOpen(t, pool, root.Key, phase.Accepting, "reviewer approval of #42")
	mustSpend(t, "sign-off", apply("sign-off", intake.SignOff{Issue: root.Key, Generation: 1,
		By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: record.StepEntry{Place: placeOf("step", 5), Starts: 1}}))
	stillOpen(t, pool, root.Key, phase.Retro, "sign-off")
	mustSpend(t, "retro completes", complete(t, pool, engine, "retro-done", intake.HandoffComplete{Generation: 1, Issue: root.Key,
		Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "retro done", Commit: headOne}))
	stillOpen(t, pool, root.Key, phase.Merging, "retro")
	mustSpend(t, "the merge of #42", apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headOne}))
	closedDone(t, pool, root.Key, "the merge of #42")
	if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || pr.State != record.PullRequestClosed {
		t.Fatalf("after the close of %s it is %+v, want it still closed", root.Key, pr)
	}
}

// The last open pull request of an issue's set closed with no merge, after another merged, makes
// the daemon judge the close again (dispatch://INFRA-5910 D5, Verification v16 c-unmerged).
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
		// On main nothing closes unlinked PR C (#43), so it stays open.
		if pr := storedPullRequest(t, pool, drafted.Repo, drafted.Number); pr == nil || pr.State != record.PullRequestOpen {
			t.Fatalf("after the close of %s, #43 is %+v, want it still open on main", root.Key, pr)
		}
	})
}

// The last open pull request of an issue's set closed with no merge, while none merged, tells the
// architect as the daemon does today (dispatch://INFRA-5910 D5), once the daemon's read of the
// issue's branch on GitHub finds no other pull request open there.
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

// Close and early-merge notices name the pull request's task: a is reviewing while b leaves the
// issue in implementing. Close cases cover a known open peer, a peer found by the branch read,
// and no peer; the early merge has no peer.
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

func TestABranchReadSettlesItsCompleteObservation(t *testing.T) {
	t.Parallel()
	const sharedHead = "4344434443444344434443444344434443444344"
	const other = "LEGION-300"
	for _, row := range []struct {
		name                    string
		lowerDraft, higherDraft bool
		// intoOther merges P into another issue's branch (other's), not main
		// (record.PullRequest.MergedIntoIssueBase): P's work is not on main, so GitHub still decides
		// the round, which the ready unapproved links hold. Without it P merges to main.
		intoOther bool
		wantPhase phase.Phase
		// wantStuck is the review-stuck notices the branch read sends. The baseline of the held
		// round is the round as the read found it, whichever link's row the read writes first, so
		// the two orders of one reopened draft and one reopened ready link send the same notices.
		// None is sent because that baseline puts back the closed rows of A and B the reopen held
		// (holdPrior), reviewRound counts the closed unapproved A as a stuck member, and the round
		// after the read is stuck on the same head (round.stuckAs). This changes only which notice
		// is deduped: the round waits on the reopened ready link either way. Where P merged to
		// main, the round decides nothing: P's work is on main, and the reviewer's completed report
		// alone decides the step (githubDecides; LEGION's rulings of 2026-12-20), so every such row
		// ends in accepting, which the merge put it in, whatever the reopened links' drafts.
		wantStuck int
	}{
		{name: "lower_numbered_draft_first", lowerDraft: true, wantPhase: phase.Accepting},
		{name: "lower_numbered_ready_first", higherDraft: true, wantPhase: phase.Accepting},
		{name: "both reopened links are drafts so the held round reaches accepting", lowerDraft: true, higherDraft: true, wantPhase: phase.Accepting},
		{name: "off main: lower_numbered_draft_first", lowerDraft: true, intoOther: true, wantPhase: phase.Reviewing},
		{name: "off main: lower_numbered_ready_first", higherDraft: true, intoOther: true, wantPhase: phase.Reviewing},
		{name: "off main: both reopened links are drafts so the held round reaches accepting", lowerDraft: true, higherDraft: true, intoOther: true,
			wantPhase: phase.Accepting},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, engine, apply, root := reviewingWithLink(t)
			branch := claim.IssueBranch(root.Key)
			a := intake.PullRequestLink{Repo: root.Repo, Number: 43}
			b := intake.PullRequestLink{Repo: root.Repo, Number: 44}
			mustSpend(t, "P's approval", apply("approve-own", reviewerReview(root.Repo, 42, headOne, "approved", 40)))
			mustSpend(t, "reviewer completes", apply("review-complete", intake.HandoffComplete{
				Issue: root.Key, Generation: root.Generation, Role: claim.RoleReviewer, Claim: reviewClaim,
				Summary: "reviewed", Commit: headOne, HandoffRecord: "review-1", HandoffVersion: 1}))
			if reviewer := phaseRowOf(t, pool, claim.RoleReviewer); !reviewer.Completed() || reviewer.HandoffCommit != headOne ||
				reviewer.Decision == nil || reviewer.Decision.State != "approved" || reviewer.Decision.Head != headOne {
				t.Fatalf("the reviewer's row = %+v, want its completion with P approved at %s", reviewer, headOne)
			}
			if pr := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestOpen || pr.Draft {
				t.Fatalf("the external link = %+v, want it linked, open and ready", pr)
			}
			decisionOf(t, pool, deployLink.Repo, deployLink.Number, "", "", "the reviewer's completion")
			stillOpen(t, pool, root.Key, phase.Reviewing, "the ready unapproved external link holds the completed round")
			merge := intake.PullRequestMerged{Repo: root.Repo, Number: 42, HeadSHA: headOne, MergeSHA: "merge-42"}
			during, why := phase.Accepting, "P merged: its work is on main, so the reviewer's completed report decides the step, not the ready unapproved external link"
			if row.intoOther {
				seedAt(t, pool, record.Issue{Key: other, Repo: root.Repo, DefaultBranch: "main", GitHubRepo: root.Repo, Tree: other, Project: "LEGION",
					Title: other, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: other, Repo: root.Repo, Number: 50,
					Branch: claim.IssueBranch(other), HeadSHA: "head-50", Failing: []string{}})
				merge.Base = claim.IssueBranch(other)
				during, why = phase.Reviewing, "P merged into another issue's branch: its work is not on main, so GitHub decides and the ready unapproved external link holds the round"
			}
			mustSpend(t, "P merges outside merging", apply("merged-own", merge))
			if pr := storedPullRequest(t, pool, root.Repo, 42); pr == nil || pr.State != record.PullRequestMerged || pr.MergedIntoIssueBase != row.intoOther {
				t.Fatalf("P after its merge = %+v, want it merged, into another issue's branch %t", pr, row.intoOther)
			}
			stillOpen(t, pool, root.Key, during, why)

			mustSpend(t, "link A and B on the task branch", apply("links-a-b", linkEvent(t, pool, root.Key, "", 3, deployLink, a, b)))
			for _, pair := range []struct {
				link intake.PullRequestLink
				base string
			}{{a, "release-a"}, {b, "release-b"}} {
				read := linkRead(root.Key, pair.link.Repo, pair.link.Number, record.PullRequestOpen, branch)
				read.HeadSHA, read.Base, read.UpdatedAt = sharedHead, pair.base, linkedAt.Add(time.Minute)
				mustSpend(t, "read linked task-branch PR", apply("read-"+pair.base, read))
				if pr := storedPullRequest(t, pool, pair.link.Repo, pair.link.Number); pr == nil || !pr.Linked ||
					pr.State != record.PullRequestOpen || pr.Draft || pr.Issue != root.Key || pr.Branch != branch || pr.HeadSHA != sharedHead {
					t.Fatalf("the linked task-branch PR = %+v, want it linked, open and ready on %s at %s", pr, branch, sharedHead)
				}
				decisionOf(t, pool, pair.link.Repo, pair.link.Number, "", "", "the linked task-branch read")
			}
			mustSpend(t, "the external link closes", apply("close-external", intake.PullRequestClosed{
				Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: reviewLinkedHead, UpdatedAt: linkedAt.Add(2 * time.Minute)}))
			stillOpen(t, pool, root.Key, during, "A and B remain ready and unapproved")
			mustSpend(t, "A closes unmerged", apply("close-a", intake.PullRequestClosed{
				Repo: a.Repo, Number: a.Number, HeadSHA: sharedHead, UpdatedAt: linkedAt.Add(3 * time.Minute)}))
			if reads := branchReadsOf(t, pool, root.Key); len(reads) != 0 {
				t.Fatalf("before the last close queued branch reads = %+v, want none", reads)
			}
			mustSpend(t, "B closes unmerged", apply("close-b", intake.PullRequestClosed{
				Repo: b.Repo, Number: b.Number, HeadSHA: sharedHead, UpdatedAt: linkedAt.Add(4 * time.Minute)}))
			stillOpen(t, pool, root.Key, during, "the last close queued the branch read")
			wantRead := record.PullRequestBranchRead{Generation: root.Generation, Repo: root.Repo, Number: b.Number, Branches: []string{branch}}
			if reads := branchReadsOf(t, pool, root.Key); len(reads) != 1 || !reflect.DeepEqual(reads[0], wantRead) {
				t.Fatalf("the last close queued branch reads = %+v, want exactly %+v", reads, wantRead)
			}
			for _, link := range []intake.PullRequestLink{a, b} {
				if pr := storedPullRequest(t, pool, link.Repo, link.Number); pr == nil || !pr.Linked || pr.State != record.PullRequestClosed {
					t.Fatalf("before the branch read %s#%d = %+v, want it linked and closed", link.Repo, link.Number, pr)
				}
			}
			ownershipOf := func(after string) {
				t.Helper()
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(t.Context())
				issue, err := engine.store.Issue(t.Context(), tx, root.Key)
				if err != nil || issue == nil {
					t.Fatalf("read issue: %+v %v", issue, err)
				}
				first, err := engine.pullRequestRow(t.Context(), tx, a.Repo, a.Number)
				if err != nil || first == nil {
					t.Fatalf("read A: %+v %v", first, err)
				}
				scope, err := pullRequestScope(t.Context(), engine.store, tx, *issue, *first)
				if err != nil {
					t.Fatal(err)
				}
				own, err := engine.scopePullRequestRow(t.Context(), tx, scope)
				if err != nil || own == nil || own.Repo != root.Repo || own.Number != 42 || own.State != record.PullRequestMerged ||
					!first.Linked || first.Issue != root.Key {
					t.Fatalf("%s own = %+v, A = %+v, error = %v, want merged own P #42 and linked non-own A", after, own, first, err)
				}
			}
			ownershipOf("before the branch read")
			opened := func(link intake.PullRequestLink, base string, draft bool) intake.PullRequestOpened {
				return intake.PullRequestOpened{Repo: link.Repo, Number: link.Number, Branch: branch, Base: base,
					HeadSHA: sharedHead, Draft: new(draft), UpdatedAt: linkedAt.Add(5 * time.Minute)}
			}
			// The producer sorts by number, so vary the draft flag rather than the observation order.
			toldStuck := len(noticesOf(t, pool, root.Key, "review-stuck"))
			readBranches(t, pool, apply, root.Key, opened(a, "release-a", row.lowerDraft), opened(b, "release-b", row.higherDraft))
			for _, want := range []struct {
				link  intake.PullRequestLink
				draft bool
			}{{a, row.lowerDraft}, {b, row.higherDraft}} {
				if pr := storedPullRequest(t, pool, want.link.Repo, want.link.Number); pr == nil || !pr.Linked ||
					pr.State != record.PullRequestOpen || pr.Draft != want.draft || pr.Issue != root.Key || pr.Branch != branch || pr.HeadSHA != sharedHead {
					t.Fatalf("after the branch read %s#%d = %+v, want it linked and open on %s at %s with draft=%t",
						want.link.Repo, want.link.Number, pr, branch, sharedHead, want.draft)
				}
				decisionOf(t, pool, want.link.Repo, want.link.Number, "", "", "the reopened link has no deciding review")
			}
			ownershipOf("after the branch read")
			if notices := noticesOf(t, pool, root.Key, "pr-closed-unmerged"); len(notices) != 0 {
				t.Fatalf("the branch read sent closed-unmerged despite open links: %+v", notices)
			}
			if got := len(noticesOf(t, pool, root.Key, "review-stuck")) - toldStuck; got != row.wantStuck {
				t.Fatalf("the branch read sent %d review-stuck notices, want %d: the baseline of the held round is the round the read found, whichever link it wrote first", got, row.wantStuck)
			}
			stillOpen(t, pool, root.Key, row.wantPhase, "the complete branch read must settle the held round on both reopened links")
		})
	}
}
