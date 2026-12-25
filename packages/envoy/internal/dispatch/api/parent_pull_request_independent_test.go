package api

// The independent tester's cases for PR B of INFRA-3663 (test-prB.md at b3f96007): the gate, the
// settler and the explicit CI scope cases its report names, kept as merge checks.

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestIndependentExplicitParentCINeverBorrowsAForkOrForeignPass(t *testing.T) {
	t.Parallel()
	check := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	r := newParentMatrixRig(t, checkStatesBlock("wanted", check+` ci_repo="`+matrixParent+`"`, "The parent runs CI.")+"\n"+
		checkStatesBlock("fork", check+` ci_repo="`+matrixFork+`"`, "The fork runs CI."))
	r.seedParentHead(t, matrixShapes[1], matrixHolders[0])
	r.ci.webhook(matrixThird, eachHeadH1, checkStatesJob, 990, "completed", "success", ciRunCompletedAt)
	r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 992, "completed", "success", ciRunCompletedAt)
	r.settle(t)
	got := r.readAll(t)
	if want := (matrixAnswers{route: `subject unknown/read_failed ci_case "read_failed" roles []`, settler: `state unknown/read_failed ci_case "read_failed" roles []`, gate: "failing"}); got["wanted"] != want {
		t.Errorf("the absent parent record reads %+v, want %+v despite two other passes", got["wanted"], want)
	}
	if want := (matrixAnswers{route: `subject yes/ ci_case "success" roles [ci]`, settler: `state yes/ ci_case "success" roles [ci]`, gate: "not failing"}); got["fork"] != want {
		t.Errorf("the explicit fork check reads %+v, want %+v", got["fork"], want)
	}
}

func TestIndependentParentFactDoesNotMergeTheForksGreenCheck(t *testing.T) {
	t.Parallel()
	check := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	r := newParentMatrixRig(t, checkStatesBlock("default", check, "CI builds the server.")+"\n"+
		checkStatesBlock("fork", check+` ci_repo="`+matrixFork+`"`, "The fork builds the server."))
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	r.ci.webhook(matrixParent, eachHeadH1, "only-a-different-check", 991, "completed", "success", ciRunCompletedAt)
	r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 992, "completed", "success", ciRunCompletedAt)
	r.settle(t)
	got := r.readAll(t)
	if row, held := got["default"]; !held || strings.HasPrefix(row.route, "subject yes/") || strings.HasPrefix(row.settler, "state yes/") || row.gate != "failing" {
		t.Errorf("an unrelated fact makes the parent the record of choice, without importing the fork's check: got %+v (found %v)", row, held)
	}
	if want := (matrixAnswers{route: `subject yes/ ci_case "success" roles [ci]`, settler: `state yes/ ci_case "success" roles [ci]`, gate: "not failing"}); got["fork"] != want {
		t.Errorf("the fork's independent check reads %+v, want %+v", got["fork"], want)
	}
}

func TestIndependentForeignHeadDoesNotChangeTheParentsGateAtSharedSHA(t *testing.T) {
	t.Parallel()
	for _, conclusion := range []string{"success", "failure"} {
		t.Run(conclusion, func(t *testing.T) {
			check := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
			r := newParentMatrixRig(t, checkStatesBlock("build", check, "CI builds the server."))
			r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
			r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 981, "completed", conclusion, ciRunCompletedAt)
			r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 982, "completed", "failure", ciRunCompletedAt)
			wantFail := conclusion != "success"
			gate := func(stage string) {
				t.Helper()
				got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
				if err != nil || !got.Read || slices.Contains(got.Failing, "build") != wantFail {
					t.Errorf("%s: parent #70's CI record alone should decide this gate: got %+v, %v; want failing %v", stage, got, err, wantFail)
				}
			}
			gate("control with the parent's head alone")
			// The third repository's own #90 is a different head repository, not a lower- or
			// higher-numbered candidate in the parent/fork group that shares one CI answer.
			writeHead(t, r.database, matrixThird, 90, eachHeadH1, "open", r.issue)
			r.ci.webhook(matrixThird, eachHeadH1, checkStatesJob, 983, "completed", "success", ciRunCompletedAt)
			gate("independent repository has a passing record at the same SHA")
		})
	}
}

func TestIndependentParentIssueGateNeedsTheExactClaim(t *testing.T) {
	t.Parallel()
	check := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" branches="` + matrixFork + `:fix"`
	r := newParentMatrixRig(t, checkStatesBlock("claimed", check, "The claimed head passes CI."))
	r.seedParentHead(t, matrixShapes[0], matrixHolders[3])
	r.seedCI(matrixShapes[0])
	r.settle(t)
	if got := r.readAll(t)["claimed"]; got.route != "none no/no_pull_request_on_branches" || got.settler != "none" || got.gate != "not failing" {
		t.Errorf("an explicit link is a gate claim but not a broad head of this issue: %+v", got)
	}
	r.exec(t, `delete from issue_external_links where issue_key = $1 and url = $2`, r.issue, "https://github.com/"+matrixParent+"/pull/70")
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70); err == nil {
		t.Errorf("the requested row alone is not a gate claim: %+v", got)
	}
}

func TestIndependentAnUnprovenParentHeadGatesAsAnOwnUnprovenHeadDoes(t *testing.T) {
	t.Parallel()
	r := newParentMatrixRig(t, checkStatesTwoChecks)
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	storedResult(t, r.checkStatesRig, "k1", "tester", "pass", eachHeadH1, matrixFork)
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70); err != nil || !got.Read || slices.Contains(got.Failing, "k1") {
		t.Fatalf("proven control for k1: %+v, %v", got, err)
	}
	r.exec(t, `update pull_request_heads set attribution_whole_read_at = null, attribution_source = 'commit_message'
		where repo = $1 and number = 70`, matrixParent)
	r.settle(t)
	result := r.readAll(t)["k1"]
	if !strings.HasPrefix(result.route, "subject unknown/read_failed ") || !strings.HasPrefix(result.settler, "state unknown/read_failed ") {
		t.Errorf("the unproven parent's route and settler should be unread, got %+v", result)
	}
	// The gate keeps #11645's rule for an unproven head of the issue's own repository, which the
	// tester's own-head probe at the base (daemon-go-2h5n8) shows answers read with k1 not failing:
	// a parent's head reads as an own head does. Making the gate unread at every unproven head would
	// also hold every head the merge bot claims for an issue that does not credit it (Proven false),
	// a change of #11645's gate that PR B does not make.
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70); err != nil || !got.Read || slices.Contains(got.Failing, "k1") {
		t.Errorf("the same unproven parent's gate should answer as #11645's gate at an own unproven head (read, k1 not failing): %+v, %v", got, err)
	}
}

func TestIndependentTheSettlerKeepsBothForksAtOneParentCommit(t *testing.T) {
	t.Parallel()
	base := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	r := newParentMatrixRig(t, checkStatesBlock("one", base+` ci_repo="`+matrixFork+`"`, "The first fork runs CI.")+"\n"+
		checkStatesBlock("two", base+` ci_repo="`+matrixThird+`"`, "The second fork runs CI."))
	setDefaultRepository(t, r.handler, ciJobProject, "acme/other")
	for number, fork := range map[int]string{70: matrixFork, 71: matrixThird} {
		url := fmt.Sprintf("https://github.com/%s/pull/%d", matrixParent, number)
		r.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, r.issue, url)
		writeHead(t, r.database, matrixParent, number, eachHeadH1, "open", "")
		r.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = $2 where repo = $3 and number = $4`, fork, number+4200, matrixParent, number)
		r.ci.webhook(fork, eachHeadH1, checkStatesJob, int64(number+900), "completed", "success", ciRunCompletedAt)
	}
	r.settle(t)
	got := r.readAll(t)
	for _, check := range []string{"one", "two"} {
		if row := got[check]; !strings.HasPrefix(row.route, "subject yes/") || !strings.HasPrefix(row.settler, "state yes/") {
			t.Errorf("%s: each fork's scoped CI result should be published at %s's same commit: %+v", check, matrixParent, row)
		}
	}
}

func TestIndependentRetestForeignCIRecordGapCannotHoldParentsGate(t *testing.T) {
	t.Parallel()
	check := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	r := newParentMatrixRig(t, checkStatesBlock("build", check, "CI builds the server."))
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 981, "completed", "success", ciRunCompletedAt)
	gate := func(stage string) {
		t.Helper()
		got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
		if err != nil || !got.Read || slices.Contains(got.Failing, "build") {
			t.Errorf("%s: the passing parent record must decide build: %+v, %v", stage, got, err)
		}
	}
	gate("parent alone")
	writeHead(t, r.database, matrixThird, 90, eachHeadH1, "open", r.issue)
	subjects := routeSubjects(t, r.route, r.issue, "build", matrixFork)
	if foreign, held := subjects[matrixThird+"@"+eachHeadH1]; !held || foreign.state != "unknown" || foreign.reason != "read_failed" {
		t.Fatalf("control: the foreign head must really be visible and hold an unread record, got %+v (found %v)", foreign, held)
	}
	gate("a different repository has a CI record gap at the same SHA")
	r.ci.webhook(matrixThird, eachHeadH1, checkStatesJob, 983, "completed", "success", ciRunCompletedAt)
	gate("the foreign record becomes complete")
}

func TestIndependentRetestSameParentSharedCheckDoesNotHideAnUnreadFork(t *testing.T) {
	t.Parallel()
	for _, goodFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(goodFirst), func(t *testing.T) {
			check := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
			r := newParentMatrixRig(t, checkStatesBlock("build", check, "CI builds the server.")+"\n"+
				checkStatesBlock("good", check+` ci_repo="`+matrixFork+`"`, "CI builds the server in the first fork.")+"\n"+
				checkStatesBlock("gap", check+` ci_repo="`+matrixThird+`"`, "CI builds the server in the second fork."))
			setDefaultRepository(t, r.handler, ciJobProject, "acme/other")
			first, second := matrixThird, matrixFork
			if goodFirst {
				first, second = second, first
			}
			for index, fork := range []string{first, second} {
				number := 70 + index
				url := fmt.Sprintf("https://github.com/%s/pull/%d", matrixParent, number)
				r.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1,$2,'url')`, r.issue, url)
				writeHead(t, r.database, matrixParent, number, eachHeadH1, "open", "")
				r.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = $2, read_via = $1 where repo = $3 and number = $4`, fork, number+4200, matrixParent, number)
			}
			r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 982, "completed", "success", ciRunCompletedAt)
			r.settle(t)
			got := r.readAll(t)
			if row := got["good"]; !strings.HasPrefix(row.settler, "state yes/") {
				t.Fatalf("control: scoped good fork's check was not published as passing: %+v", row)
			}
			if row := got["gap"]; !strings.HasPrefix(row.settler, "state unknown/read_failed ") {
				t.Fatalf("control: scoped unread fork's check did not remain unread: %+v", row)
			}
			if row := got["build"]; !strings.HasPrefix(row.settler, "state unknown/read_failed ") {
				t.Errorf("the unscoped check still has an unread head at the one published parent/commit key, got %+v; lower number passing = %v", row, goodFirst)
			}
		})
	}
}
