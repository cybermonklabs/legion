package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func TestTheSettlerUnionsChecksOfParentAndForkPullRequestsWithTheSameNumber(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 70, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, parent, 70, settlerWholeBranch, "", formerA, formerSecond(10))
	rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, ciJobRepository, parent)

	heads, err := rig.settler.heads.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0].RowRepo() != parent || heads[1].RowRepo() != ciJobRepository ||
		heads[0].ApplicabilityBranch() != settlerWholeBranch || heads[1].ApplicabilityBranch() != settlerPartBranch {
		t.Fatalf("attributed heads = %+v, want the newer parent row followed by the fork row, with different branches", heads)
	}
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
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

func TestTheSettlerDoesNotInferAResultRepositoryFromTheScope(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	subject := checkStateSubject{repo: repo, head: formerA, current: true, pullRequests: []checkStatePullRequest{{number: 1}}}
	check := stateCheckBlock("c", "", placedResult("c", "tester", "pass", formerA))
	check.CIRepo = repo
	placement := checkStatesPlacement{bases: []checkStateBasis{{repo: repo, head: formerA, checks: []string{"c"}}}}
	for _, at := range []*checkStateSubject{nil, &subject} {
		placed := placement.place([]displaymodel.CheckBlock{check}, at)
		if got := stateAtSubject(placed["c"], subject, checkStateCI{}, false, nil); got.state != model.PassStandsNo || got.reason != model.PassSubjectReasonNoResult {
			t.Fatalf("a result whose repository is unknown: %+v, want no/no_result", got)
		}
	}
	placement.ownRepo = repo
	placed := placement.place([]displaymodel.CheckBlock{check}, nil)
	if got := stateAtSubject(placed["c"], subject, checkStateCI{}, false, nil); got.state != model.PassStandsYes {
		t.Fatalf("a result of the issue's repository: %+v, want yes", got)
	}
}

func TestScopedSiblingResultsDoNotDecideAnUnscopedCheckAtTheSameCommit(t *testing.T) {
	t.Parallel()
	const own, linked = "acme/widgets", "acme/gadgets"
	verification := checkStatesBlock("whole-pass", ciCheckOrdinary, "The first whole issue check.") + "\n" +
		checkStatesBlock("whole-fail", ciCheckOrdinary, "The second whole issue check.") + "\n" +
		checkStatesBlock("part", ciCheckOrdinary+` branches="`+linked+`:`+settlerPartBranch+`"`, "The part check.")
	rig := newCheckStatesRig(t, verification)
	rig.exec(t, `update projects set default_repo = $1 where key = $2`, own, ciJobProject)
	writeSettlerBranchHead(t, rig, own, 70, settlerWholeBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, linked, 71, settlerPartBranch, "", formerA, formerSecond(0))
	storedResult(t, rig, "whole-pass", "tester", "fail", formerA, linked)
	storedResult(t, rig, "whole-fail", "tester", "pass", formerA, linked)
	route := newRouteServer(t, rig)
	settleOwed(t, rig)
	for _, check := range []string{"whole-pass", "whole-fail"} {
		wantBoth(t, "only the excluded repository has a result", rig, route, check, own, formerA, own, routeNoResult)
	}
	storedResult(t, rig, "whole-pass", "tester", "pass", formerA, "")
	storedResult(t, rig, "whole-fail", "tester", "fail", formerA, "")
	settleOwed(t, rig)
	wantBoth(t, "an eligible pass beside an excluded failure", rig, route, "whole-pass", own, formerA, own, routeYes)
	wantBoth(t, "an eligible failure beside an excluded pass", rig, route, "whole-fail", own, formerA, own, stateAt{state: "no", reason: "fail"})
}
