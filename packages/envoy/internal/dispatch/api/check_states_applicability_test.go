package api

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	settlerPartBranch  = "legion/ACME-1-a"
	settlerWholeBranch = "legion/ACME-1"
)

var settlerApplicabilityChecks = checkStatesBlock("p", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "The part passes.") + "\n" +
	checkStatesBlock("w", ciCheckOrdinary, "The remaining branches pass.") + "\n" +
	checkStatesBlock("r", ciCheckOrdinary+` ci_repo="acme/other"`, "The other repository passes.")

func writeSettlerBranchHead(t *testing.T, rig *checkStatesRig, repo string, number int, branch, before, head string, at time.Time) {
	t.Helper()
	request := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadRef: branch, HeadSHA: head, BaseRef: "main", State: "open",
		IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, FromEvent: true, Before: before,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, request); err != nil {
		t.Fatalf("write %s#%d at %s: %v", repo, number, head, err)
	}
}

func requireSettlerCheckSet(t *testing.T, rig *checkStatesRig, head string, want ...string) {
	t.Helper()
	var got []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select checks from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, ciJobRepository, head).Scan(&got); err != nil {
		t.Fatalf("read checks at %s: %v", head, err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("checks at %s = %v, want %v", head, got, want)
	}
}

func requireNoSettlerState(t *testing.T, rig *checkStatesRig, head, check string) {
	t.Helper()
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, head, check); held {
		t.Fatalf("unexpected state of %s at %s: %+v", check, head, row)
	}
}

func TestTheSettlerGivesEachHeadOnlyTheChecksThatApplyToIt(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p")
	requireSettlerCheckSet(t, rig, formerB, "w")
	requireNoSettlerState(t, rig, formerA, "w")
	requireNoSettlerState(t, rig, formerB, "p")
	requireNoSettlerState(t, rig, formerA, "r")
	requireNoSettlerState(t, rig, formerB, "r")
	storedResult(t, rig, "r", "tester", "pass", formerB, ciJobRepository)
	writeSettlerBranchHead(t, rig, "acme/other", 3, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	if row, held := publishedRow(t, rig.database, rig.issue, "acme/other", formerB, "r"); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("other-repository check with only a primary-repository pass = %+v, held %v, want no/no_result", row, held)
	}
	storedResult(t, rig, "r", "tester", "pass", formerB, "acme/other")
	settleOwed(t, rig)
	if row, held := publishedRow(t, rig.database, rig.issue, "acme/other", formerB, "r"); !held || row.state != "yes" {
		t.Fatalf("other-repository check with its own pass = %+v, held %v, want yes", row, held)
	}

	rig.upload(t, rig.issue, settlerApplicabilityChecks+"\n"+
		checkStatesBlock("later", ciCheckOrdinary+` when="after_merge" branches="legion/ACME-1-later"`, "The release passes."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 4, "legion/ACME-1-later", "", formerC, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerC)
	requireNoSettlerState(t, rig, formerC, "w")
}

func TestTheSettlerKeepsAFormerHeadToItsPullRequestsChecks(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, formerB, formerC, formerSecond(10))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerB, "w")
	requireSettlerCheckSet(t, rig, formerC, "w")
	requireNoSettlerState(t, rig, formerB, "p")
	requireNoSettlerState(t, rig, formerB, "r")
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, formerC, formerD, formerSecond(20))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerB, "p")
	requireSettlerCheckSet(t, rig, formerC, "p")
	requireNoSettlerState(t, rig, formerB, "w")
}

func TestTheSettlerKeepsAKnownForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	text := checkStatesBlock("p1", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "The part passes.") + "\n" +
		checkStatesBlock("w1", ciCheckOrdinary, "The remaining branches pass.")
	rig := newCheckStatesRig(t, text)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, "", formerB, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, formerB, formerC, formerSecond(10))
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, false from pull_request_heads where repo = $2 and number = 2`,
		rig.issue, ciJobRepository); err != nil {
		t.Fatal(err)
	}
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p1")
	requireSettlerCheckSet(t, rig, formerC, "w1")
	requireSettlerCheckSet(t, rig, formerB, "w1")
}

func TestTheSettlerUnionsTheChecksOfPullRequestsAtOneCommit(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerA, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	requireNoSettlerState(t, rig, formerA, "r")
	for _, check := range []string{"p", "w"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerA, check); !held || row.state != "no" || row.reason != "no_result" {
			t.Fatalf("state of %s at shared head = %+v, held %v, want no/no_result", check, row, held)
		}
	}
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, formerA, formerB, formerSecond(10))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, formerA, formerC, formerSecond(20))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
}

// The fork's #70 and the parent's #70 at one commit are one subject, published under the commit's
// repository, the fork: the fork's own head on its part branch takes p, and the parent's, whose
// head is the fork's (in_repo false), takes w, the check no branch rule keeps off it.
func TestTheSettlerUnionsChecksOfParentAndForkPullRequestsWithTheSameNumber(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 70, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, parent, 70, settlerWholeBranch, "", formerA, formerSecond(10))
	rig.exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, ciJobRepository, parent)

	heads, err := rig.settler.heads.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0].Repo != parent || heads[0].HeadRepo != ciJobRepository || heads[1].Repo != ciJobRepository ||
		heads[0].ApplicabilityBranch() != "" || heads[1].ApplicabilityBranch() != settlerPartBranch {
		t.Fatalf("attributed heads = %+v, want the newer parent row (its head the fork's, no branch of its own) followed by the fork row", heads)
	}
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	var atParent int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, parent, formerA).Scan(&atParent); err != nil {
		t.Fatalf("read checks at the parent's key: %v", err)
	}
	if atParent != 0 {
		t.Fatalf("the settler publishes %d check sets at (%s, %.7s), want none: the head is named by its commit repository", atParent, parent, formerA)
	}
}

func TestTheSettlerPassesNoCheckWhoseCIRepoIsNoRepository(t *testing.T) {
	t.Parallel()
	verification := checkStatesBlock("c", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`"`, "The ordinary check passes.") + "\n" +
		checkStatesBlock("job", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`" ci_check="`+checkStatesJob+`"`, "CI passes.")
	rig := newCheckStatesRig(t, verification)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	storedResult(t, rig, "c", "tester", "pass", formerB, "")
	rig.ci.webhook(ciJobRepository, formerB, checkStatesJob, 200, "completed", "success", "2026-12-01T09:00:00Z")
	settleOwed(t, rig)
	for _, check := range []string{"c", "job"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerB, check); !held || row.state != "yes" {
			t.Fatalf("valid-scope control %s = %+v, held %v, want yes", check, row, held)
		}
	}

	_, _, deps := newTestServer(t, testServerOptions{store: rig.database, browserPeers: true, settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	writeBrowserDocument(t, documents, rig.verification, strings.ReplaceAll(verification, `ci_repo="`+ciJobRepository+`"`, `ci_repo="acme/.."`))
	rig.settler.docs = documents
	storedResult(t, rig, "c", "reviewer", "fail", formerB, "")
	rig.owe(t, rig.issue)
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerB, "c", "job")
	for _, check := range []string{"c", "job"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerB, check); !held || row.state != "no" || row.reason != "no_result" || row.ciCase != "" {
			t.Fatalf("invalid-scope state %s = %+v, held %v, want no/no_result with no CI evidence", check, row, held)
		}
	}
}

// TestASettleThatCannotReadTheIssuesRepositoryPublishesNothing: c names a ci_repo, and its pass
// names no repository, so it counts through the issue's own. A settle whose read of that repository
// fails publishes nothing and leaves the pass standing, and the settle after it publishes nothing
// either. It fails where the failed read is taken as an issue with no repository: c publishes no
// for no_result, and yes again at the next settle.
func TestASettleThatCannotReadTheIssuesRepositoryPublishesNothing(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("c", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`"`, "The ordinary check passes."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	storedResult(t, rig, "c", "tester", "pass", formerB, "")
	settleOwed(t, rig)
	wantPass := func(what string) {
		t.Helper()
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerB, "c"); !held || row.state != "yes" {
			t.Fatalf("%s: c is published as %+v (held=%t), want yes", what, row, held)
		}
	}
	wantPass("before the failed read")

	refused := &failingStatement{marker: "with recursive subjects as (select $1::text as key), " + refs.IssueRepoTerms}
	served, _ := newSettlerServer(t, storetest.TracedStore(t, rig.database, refused))
	settler := rig.settlerOf(t, served.deps, "the settler whose repository read fails", checkStatesHooks{})
	rig.owe(t, rig.issue)
	after := lastEventID(t, rig.database)
	ran, failed, _ := settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
	if refused.failed.Load() == 0 {
		t.Fatal("the settle sent no read of the issue's repository")
	}
	if events := checkStateEventsAfter(t, rig.database, after); !ran || !failed || len(events) != 0 {
		t.Fatalf("the settle whose repository read failed: ran=%t failed=%t events=%v; want a failed settle that publishes nothing", ran, failed, events)
	}
	wantPass("after the failed read")

	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the settle after the failed one published %v, want nothing", events)
	}
	wantPass("once the repository is read again")
}

// TestASettleWaitsForTheRetryOfAFailedRead: a failed read set the issue's mark to a later time, and
// the issue also has something to publish. A process that listed the issue before that takes its turn
// and reads nothing until then. It fails where the settle looks only at what is left to publish.
func TestASettleWaitsForTheRetryOfAFailedRead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("c", ciCheckOrdinary, "The ordinary check passes."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	rig.owe(t, rig.issue)
	rig.exec(t, `update check_states_owed set failures = 1, due_at = now() + interval '1 hour' where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`, rig.issue)
	reads, marks := 0, marksHeld(t, rig.database, rig.issue)
	other := rig.settlerOf(t, rig.served.deps, "another process", checkStatesHooks{afterMarks: func(string) { reads++ }})
	ran, failed, owed := other.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
	left := marksHeld(t, rig.database, rig.issue)
	if !ran || failed || owed || reads != 0 || len(marks) != 1 || len(left) != 1 || left[0].id != marks[0].id || !left[0].dueAt.Equal(marks[0].dueAt) {
		t.Fatalf("a settle inside the retry wait: ran=%t failed=%t owed=%t, %d reads, the marks %+v; want a turn that reads nothing and leaves %+v", ran, failed, owed, reads, left, marks)
	}
	listed := func() bool {
		t.Helper()
		issues, err := other.owedIssues(poolguard.WithTransactionTracking(t.Context()))
		if err != nil {
			t.Fatalf("list the issues that are due: %v", err)
		}
		return slices.Contains(issues, rig.issue)
	}
	if listed() {
		t.Fatal("a pass takes up the issue inside its retry wait")
	}
	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	if !listed() {
		t.Fatal("a pass leaves out the issue at its retry time")
	}
	if ran, failed, _ := other.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue); !ran || failed || reads == 0 {
		t.Fatalf("the settle at the retry time: ran=%t failed=%t, %d reads; want one that reads", ran, failed, reads)
	}
}

// TestASettleOfAnIssueWhoseParentsAreTooDeepPublishes: no read of the repository of an issue whose
// parent chain passes the cap can succeed, so the settle goes on without one. The issue's passed
// check is published, and no mark waits for a retry. It fails where that read counts as a failed one.
func TestASettleOfAnIssueWhoseParentsAreTooDeepPublishes(t *testing.T) {
	t.Parallel()
	const first, ancestors = 1000, refs.IssueDepthCap + 1
	rig := newCheckStatesRig(t, checkStatesBlock("c", ciCheckOrdinary, "The ordinary check passes."))
	rig.exec(t, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select $1 || '-' || n, $1, n, 'Ancestor ' || n, case when n > $2 then $1 || '-' || (n - 1) end,
			'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series($2::int, $2::int + $3::int - 1) n order by n`, ciJobProject, first, ancestors)
	rig.exec(t, `update issues set parent_key = $2 where key = $1`, rig.issue, fmt.Sprintf("%s-%d", ciJobProject, first+ancestors-1))
	if _, err := refs.IssueRepository(t.Context(), rig.database.Pool, rig.issue); !errors.Is(err, refs.ErrIssueRepoTooDeep) {
		t.Fatalf("precondition: the repository of an issue with %d ancestors is read with %v, want %v", ancestors, err, refs.ErrIssueRepoTooDeep)
	}
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	storedResult(t, rig, "c", "tester", "pass", formerB, "")
	settleOwed(t, rig)
	wantPublished(t, "the issue whose parents are too deep", rig, "c", ciJobRepository, formerB, routeYes)
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the settle left %d marks, want none", left)
	}
}
