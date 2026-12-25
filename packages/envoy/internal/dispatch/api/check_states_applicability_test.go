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

// The results route leaves out a pull request a check does not apply to before it reads proof, so
// the unproven #2, on a branch p does not name, must not hold p's pass at the shared commit unknown.
func TestTheSettlerReadsAnUnprovenPullRequestOnlyForTheChecksThatApplyToIt(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	storeUnprovenHead(t, rig.database, ciJobRepository, 2, "open", formerA, rig.issue)
	storedResult(t, rig, "p", "tester", "pass", formerA, "")
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	for _, want := range []struct{ check, state, reason string }{
		{"p", "yes", ""},
		{"w", "unknown", "read_failed"},
	} {
		row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerA, want.check)
		if !held || row.state != want.state || row.reason != want.reason {
			t.Fatalf("state of %s at the shared head = %+v, held %v, want %s/%s", want.check, row, held, want.state, want.reason)
		}
	}
}

// The results route compares a check whose ci_repo is not a repository with no pull request head
// (headBases), so no pull request's proof reaches its answer: an unproven pull request at the
// commit leaves the state the settler publishes there with every pull request proven.
func TestTheSettlerReadsNoProofForACheckWhoseCIRepoIsNotARepository(t *testing.T) {
	t.Parallel()
	valid := checkStatesBlock("c", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`"`, "The ordinary check passes.")
	for _, row := range []struct {
		name     string
		unproven bool
	}{
		{"every pull request proven", false},
		{"pull request 2 unproven", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, valid)
			writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerWholeBranch, "", formerA, formerSecond(0))
			if row.unproven {
				storeUnprovenHead(t, rig.database, ciJobRepository, 2, "open", formerA, rig.issue)
			} else {
				writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, "", formerA, formerSecond(0))
			}
			storedResult(t, rig, "c", "tester", "pass", formerA, "")
			_, _, deps := newTestServer(t, testServerOptions{store: rig.database, browserPeers: true, settle: time.Hour})
			documents := deps.Docs.(*docs.Service)
			writeBrowserDocument(t, documents, rig.verification, strings.ReplaceAll(valid, `ci_repo="`+ciJobRepository+`"`, `ci_repo="acme/.."`))
			rig.settler.docs = documents
			rig.owe(t, rig.issue)
			settleOwed(t, rig)
			requireSettlerCheckSet(t, rig, formerA, "c")
			if got, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerA, "c"); !held || got.state != "no" || got.reason != "no_result" {
				t.Fatalf("state of c at the shared head = %+v, held %v, want no/no_result", got, held)
			}
		})
	}
}

// No published state shows this rule: r applies only to pull requests of its ci_repo, so where it
// holds a state at the commit, a pull request it applies to there is itself a basis in its scope,
// and where every such basis is unproven, so is that pull request, which makes r unknown anyway.
// The issue resolves to no repository, so the result's commit alone matches each basis there, and
// only r's scope keeps the proven head of ciJobRepository from making the commit known.
func TestTheSettlerPlacesAResultByTheBasesInItsChecksScopeAlone(t *testing.T) {
	t.Parallel()
	const other = "acme/other"
	repo := other
	check := displaymodel.CheckBlock{BlockID: "r", CIRepo: other, Results: []displaymodel.CheckResult{
		{ID: "r-pass", Verdict: "pass", Role: "tester", CommitSHA: formerA, CommitRepo: &repo},
	}}
	for _, row := range []struct {
		name            string
		inScopeUnproven bool
		answer, reason  string
	}{
		{"the head in scope unproven", true, model.CommitUnknown, model.ReasonReadFailed},
		{"the head in scope proven", false, model.CommitAtBasis, ""},
	} {
		placement := checkStatesPlacement{bases: []checkStateBasis{
			{repo: ciJobRepository, head: formerA},
			{repo: other, head: formerA, unproven: row.inScopeUnproven},
		}}
		stands := placement.place([]displaymodel.CheckBlock{check}, nil)["r"].Results[0].CommitStands
		if stands == nil || stands.Answer != row.answer || stands.Reason != row.reason {
			t.Fatalf("%s: r's pass at the commit stands %+v, want %s/%s", row.name, stands, row.answer, row.reason)
		}
	}
}

// The fork's #70 and the parent's #70 at one commit are two subjects, each published under its own
// pull request's repository: the fork's own head on its part branch takes p, and the parent's,
// whose head is the fork's (in_repo false), takes w, the check no branch rule keeps off it.
func TestTheSettlerPublishesTheChecksOfParentAndForkPullRequestsOfOneCommitUnderEachRepository(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 70, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, parent, 70, settlerWholeBranch, "", formerA, formerSecond(10))
	rig.exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, ciJobRepository, parent)

	heads, err := rig.settler.heads.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{})
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0].Repo != parent || heads[0].HeadRepo != ciJobRepository || heads[1].Repo != ciJobRepository ||
		heads[0].ApplicabilityBranch() != "" || heads[1].ApplicabilityBranch() != settlerPartBranch {
		t.Fatalf("attributed heads = %+v, want the newer parent row (its head the fork's, no branch of its own) followed by the fork row", heads)
	}
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p")
	var parentChecks []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select checks from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, parent, formerA).Scan(&parentChecks); err != nil {
		t.Fatalf("read checks at the parent's key: %v", err)
	}
	if !slices.Equal(parentChecks, []string{"w"}) {
		t.Fatalf("checks at (%s, %.7s) = %v, want [w]", parent, formerA, parentChecks)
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
