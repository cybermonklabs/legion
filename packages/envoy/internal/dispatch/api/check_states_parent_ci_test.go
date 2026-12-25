// A parent's pull request is keyed under the parent, and its head commit is the fork's (head_repo).
// GitHub runs a fork pull request's pull_request workflows in the parent, so the parent's CI record
// holds them. These tests read such a head through the results route and the check states settler.
package api

import (
	"fmt"
	"net/http"
	"testing"
)

const parentCIFork, parentCIParent = "acme/widgets", "acme-upstream/widgets"

// parentCIRig is an issue of ciJobRepository, neither the fork nor the parent, that links the
// parent's pull request #70: a row keyed under the parent whose head repository is the fork, at H1,
// as a writer of this build stores it for a parent the App is installed on.
func parentCIRig(t *testing.T, verification string) (*checkStatesRig, http.Handler) {
	t.Helper()
	return parentCIRigShaped(t, verification, false)
}

// parentCIRigShaped is parentCIRig, with read_via the fork too where readVia: a parent the App is
// not installed on.
func parentCIRigShaped(t *testing.T, verification string, readVia bool) (*checkStatesRig, http.Handler) {
	t.Helper()
	rig := newCheckStatesRig(t, verification)
	route := newRouteServer(t, rig)
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		rig.issue, "https://github.com/"+parentCIParent+"/pull/70")
	writeHead(t, rig.database, parentCIParent, 70, eachHeadH1, "open", "")
	rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, parentCIFork, parentCIParent)
	if readVia {
		rig.exec(t, `update pull_request_heads set read_via = $1 where repo = $2 and number = 70`, parentCIFork, parentCIParent)
	}
	return rig, route
}

// wantAtParentHead holds the results route's subject of check at the parent's pull request's head
// (its basis names the parent) and the state the settler publishes there (under the parent, the
// pull request's repository) to want. A miss in the route still reads the settler's state, so one
// run names both readers.
func wantAtParentHead(t *testing.T, what string, rig *checkStatesRig, route http.Handler, check string, want stateAt) {
	t.Helper()
	subject, held := routeSubjects(t, route, rig.issue, check, ciJobRepository)[parentCIParent+"@"+eachHeadH1]
	switch {
	case !held:
		t.Errorf("%s: the results route names no subject of %s at %s@%.7s", what, check, parentCIParent, eachHeadH1)
	case !subject.same(want):
		t.Errorf("%s: the results route answers %s at %s@%.7s %s, want %s", what, check, parentCIParent, eachHeadH1, subject, want)
	}
	wantPublished(t, what, rig, check, parentCIParent, eachHeadH1, want)
}

var (
	parentCIPass = stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
	parentCIFail = stateAt{state: "no", reason: "fail", ciCase: "failure"}
)

// A check that names no ci_repo reads, at a parent's pull request's head, the parent's CI record
// where Dispatch holds any CI fact of the head there, and else the fork's: the parent's record alone
// holding a success passes; the parent's failure beside the fork's success fails; with no record of
// the parent, the fork's success passes.
//
// Mutant: both readers read the fork's record alone (the first two cases fail).
func TestAParentPullRequestsHeadReadsTheParentsCIRecordWhereItHoldsAny(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		parent, fork string
		want         stateAt
	}{
		{"the parent's record alone holds a success", "success", "", parentCIPass},
		{"the parent's record holds a failure, the fork's a success", "failure", "success", parentCIFail},
		{"no record of the parent, the fork's holds a success", "", "success", parentCIPass},
	} {
		for _, readVia := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, read_via %v", tc.name, readVia), func(t *testing.T) {
				t.Parallel()
				rig, route := parentCIRigShaped(t, checkStatesWithCI, readVia)
				if tc.parent != "" {
					rig.ci.webhook(parentCIParent, eachHeadH1, checkStatesJob, 901, "completed", tc.parent, ciRunCompletedAt)
				}
				if tc.fork != "" {
					rig.ci.webhook(parentCIFork, eachHeadH1, checkStatesJob, 902, "completed", tc.fork, ciRunCompletedAt)
				}
				rig.owe(t, rig.issue)
				settleOwed(t, rig)
				wantAtParentHead(t, tc.name, rig, route, "k3", tc.want)
			})
		}
	}
}

// A check whose ci_repo names the parent applies to a parent's pull request's head and reads the
// parent's record; one whose ci_repo names the fork reads the fork's record, though the parent's
// holds a run of the same name; and one that names none reads the parent's.
//
// Mutants: a check's ci_repo matched against the fork alone (k5 applies to no head); every check
// reading the record an unscoped check reads (k6 passes).
func TestACIRepoCheckAtAParentPullRequestsHeadReadsThatRepositorysRecord(t *testing.T) {
	t.Parallel()
	ciCheck := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	rig, route := parentCIRig(t, checkStatesBlock("k3", ciCheck, "CI builds the server at the head.")+"\n"+
		checkStatesBlock("k5", ciCheck+` ci_repo="`+parentCIParent+`"`, "CI builds the server in the parent.")+"\n"+
		checkStatesBlock("k6", ciCheck+` ci_repo="`+parentCIFork+`"`, "CI builds the server in the fork."))
	rig.ci.webhook(parentCIParent, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	rig.ci.webhook(parentCIFork, eachHeadH1, checkStatesJob, 902, "completed", "failure", ciRunCompletedAt)
	rig.owe(t, rig.issue)
	settleOwed(t, rig)
	wantAtParentHead(t, "ci_repo the parent", rig, route, "k5", parentCIPass)
	wantAtParentHead(t, "ci_repo the fork", rig, route, "k6", parentCIFail)
	wantAtParentHead(t, "no ci_repo", rig, route, "k3", parentCIPass)
}

// For an issue of a third repository, a pass whose commit repository names the parent stands at
// the head of the parent's pull request the issue links, in the results read and in the settler's
// placement, as a pass naming the fork does.
//
// Mutant: a result at a parent's pull request's head matched against the fork alone (k1 reads no
// for no_result in both).
func TestAPassNamingTheParentStandsAtItsPullRequestsHeadForAnIssueOfAThirdRepository(t *testing.T) {
	t.Parallel()
	rig, route := parentCIRig(t, checkStatesTwoChecks)
	storedResult(t, rig, "k1", "tester", "pass", eachHeadH1, parentCIParent)
	storedResult(t, rig, "k2", "tester", "pass", eachHeadH1, parentCIFork)
	rig.owe(t, rig.issue)
	settleOwed(t, rig)
	wantAtParentHead(t, "control: a pass naming the fork", rig, route, "k2", routeYes)
	wantAtParentHead(t, "a pass naming the parent", rig, route, "k1", routeYes)
}
