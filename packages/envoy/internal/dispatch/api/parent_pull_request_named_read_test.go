// The results route's read of a named commit (?at=) that is the head of an installed parent's pull
// request whose head is a fork's commit answers a check whose ci_repo names the parent as its read
// naming no commit does: the CI result derived from the parent's record, and a CI-absent fallback
// that record allows, stand there; a recorded pass naming the fork stands nowhere (review round 1,
// finding 4). Main named that head by the parent, so such a result stood at the named commit.
package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// parentNamedStands is the pass_stands of check on the results route, read naming no commit
// (unnamed) and naming the head, eachHeadH1 (named).
func parentNamedStands(t *testing.T, r *parentAbsenceRig, check string) (unnamed, named displaymodel.CheckPassStands) {
	t.Helper()
	return checkOf(t, readResults(t, r.route, r.issue), check).PassStands,
		checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), check).PassStands
}

// wantParentNamedControl requires ro, whose recorded pass names the fork, to stand at neither read.
func wantParentNamedControl(t *testing.T, r *parentAbsenceRig) {
	t.Helper()
	unnamed, named := parentNamedStands(t, r, "ro")
	if unnamed.Answer != model.PassStandsNo || named.Answer != model.PassStandsNo {
		t.Errorf("control: ro's recorded pass naming the fork stands %+v at the read naming no commit and %+v at the read at the head, want no at both",
			unnamed, named)
	}
}

// TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead: the tester's
// CI-absent pass of pa, whose ci_repo names the parent, at the head of the installed parent's pull
// request the issue links, where the parent's record proves the job absent, stands at the results
// route's read naming the head as at its read naming no commit: written now under the fork, and
// stored before the roll under the parent. In both CI servings.
//
// Control: ro, whose recorded pass names the fork, stands at neither read.
//
// Mutants: the named read stands no CI-absent result under the parent's ci_repo
// (M-NamedReadDropsFallback), or stands a recorded pass there too (M-NamedReadStandsARecordedPass).
func TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		for _, row := range []string{"written now", "recorded as the parent's before the roll"} {
			t.Run(mode.name+"/"+row, func(t *testing.T) {
				t.Parallel()
				r := newParentAbsenceRig(t, mode.listener)
				var id string
				if row == "written now" {
					response := r.recordFallback(t)
					if response.Code != http.StatusCreated {
						t.Fatalf("the tester's pass where the parent's record proves the job absent: status=%d body=%s, want 201",
							response.Code, response.Body.String())
					}
					id = decodeBody[recordedResult](t, response).Result.ID
				} else {
					id = storedParentAbsence(t, r.checkStatesRig, "pa", eachHeadH1, matrixParent)
				}
				storedResult(t, r.checkStatesRig, "ro", "tester", "pass", eachHeadH1, matrixFork)
				unnamed, named := parentNamedStands(t, r, "pa")
				if unnamed.Answer != model.PassStandsYes {
					t.Errorf("pa's fallback %s stands %+v at the read naming no commit, want yes", id, unnamed)
				}
				if named.Answer != model.PassStandsYes || !slices.Contains(named.Results, id) {
					t.Errorf("pa's fallback %s stands %+v at the read at the head, want yes on it, as at the read naming no commit", id, named)
				}
				wantParentNamedControl(t, r)
			})
		}
	}
}

// TestAParentScopedCIResultStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead: the parent's
// record holds a success of pa's job at the head of the installed parent's pull request the issue
// links, and the fork's holds a success too. The CI result Dispatch derives from the parent's
// record, the record pa reads, stands at the results route's read naming the head as at its read
// naming no commit. Dispatch's own CI serving.
//
// Control: ro, whose recorded pass names the fork, stands at neither read.
//
// Mutant: the named read stands no derived CI result under the parent's ci_repo
// (M-NamedReadDropsCIResult).
func TestAParentScopedCIResultStandsAtTheResultsRoutesReadAtTheHeadAsAtItsUnnamedRead(t *testing.T) {
	t.Parallel()
	r := newParentAbsenceRig(t, false)
	r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 901, "completed", "success", ciRunCompletedAt)
	storedResult(t, r.checkStatesRig, "ro", "tester", "pass", eachHeadH1, matrixFork)
	unnamed, named := parentNamedStands(t, r, "pa")
	if unnamed.Answer != model.PassStandsYes || !slices.Contains(unnamed.Roles, ciResultRole) {
		t.Errorf("pa stands %+v at the read naming no commit, want yes on the parent's CI", unnamed)
	}
	if named.Answer != model.PassStandsYes || !slices.Contains(named.Roles, ciResultRole) {
		t.Errorf("pa stands %+v at the read at the head, want yes on the parent's CI, as at the read naming no commit", named)
	}
	wantParentNamedControl(t, r)
}

// TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadAsAtTheHead: the tester's
// CI-absent pass of pa at the head of the installed parent's pull request the issue links, where
// the parent's record proves the job absent, stands at the results route's read naming that commit
// after a push moved the pull request to eachHeadH2, as while it was the head: the commit is a former
// head of the pull request's open lifetime, the read admits it under pa's ci_repo and verifies the
// result in the parent's record, which keeps its facts at the commit. Written now under the fork,
// and stored before the roll under the parent. In both CI servings: Dispatch's own record, and the
// listener's (parent_pull_request_former_fallback_test.go reads the listener's on main as well).
//
// Controls: ro, whose recorded pass names the fork, stands nowhere at the read; and once the
// parent's record holds a counted failure of the job at the commit (run 912), pa's fallback stands
// nowhere there.
//
// Mutants: M-FormerHeadUnadmitted, M-FormerHeadLegacyKeyUnread (stored before the roll) and
// M-FormerHeadStandsNowhere.
func TestAParentScopedFallbackStandsAtTheResultsRoutesReadAtAFormerHeadAsAtTheHead(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		for _, row := range []string{"written now", "recorded as the parent's before the roll"} {
			t.Run(mode.name+"/"+row, func(t *testing.T) {
				t.Parallel()
				r := newParentAbsenceRig(t, mode.listener)
				var id string
				if row == "written now" {
					response := r.recordFallback(t)
					if response.Code != http.StatusCreated {
						t.Fatalf("the tester's pass where the parent's record proves the job absent: status=%d body=%s, want 201",
							response.Code, response.Body.String())
					}
					id = decodeBody[recordedResult](t, response).Result.ID
				} else {
					id = storedParentAbsence(t, r.checkStatesRig, "pa", eachHeadH1, matrixParent)
				}
				storedResult(t, r.checkStatesRig, "ro", "tester", "pass", eachHeadH1, matrixFork)
				parentFormerPush(t, r.checkStatesRig, matrixParent, "")
				read := readResultsAt(t, r.route, r.issue, eachHeadH1)
				if named := checkOf(t, read, "pa").PassStands; named.Answer != model.PassStandsYes || !slices.Contains(named.Results, id) {
					t.Errorf("pa's fallback %s stands %+v at the read at the former head, want yes on it, as at the head", id, named)
				}
				if ro := checkOf(t, read, "ro").PassStands; ro.Answer != model.PassStandsNo {
					t.Errorf("control: ro's recorded pass naming the fork stands %+v at the read at the former head, want no", ro)
				}
				r.failParent()
				if failed := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pa").PassStands; failed.Answer == model.PassStandsYes ||
					slices.Contains(failed.Results, id) {
					t.Errorf("control: once the parent's record holds a counted failure, pa's fallback %s stands %+v at the read at the former head, want it to stand nowhere",
						id, failed)
				}
			})
		}
	}
}

func TestReviewTheNamedReadTakesTheParentsFailureOverTheForksSuccess(t *testing.T) {
	t.Parallel()
	for _, scope := range []struct{ name, attributes string }{
		{"ci_repo names the parent", ` ci_repo="` + matrixParent + `"`},
		{"no ci_repo", ""},
	} {
		for _, branch := range []struct {
			name, attributes, unnamedReason string
		}{
			{"applicable branch", "", ""},
			{"another branch", ` branches="release/other"`, model.ReasonNoPullRequestOnBranches},
		} {
			for _, holder := range matrixHolders[:2] {
				t.Run(scope.name+"/"+branch.name+"/"+holder.name, func(t *testing.T) {
					t.Parallel()
					attributes := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"` + scope.attributes + branch.attributes
					r := newParentMatrixRig(t, checkStatesBlock("pa", attributes, "CI builds the server."))
					r.seedParentHead(t, matrixShapes[0], holder)
					r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 901, "completed", "failure", ciRunCompletedAt)
					r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 902, "completed", "success", ciRunCompletedAt)
					unnamed := checkOf(t, readResults(t, r.route, r.issue), "pa").PassStands
					named := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pa")
					if unnamed.Answer != model.PassStandsNo ||
						branch.unnamedReason != "" && unnamed.Reason != branch.unnamedReason {
						t.Errorf("control: the read naming no commit stands %+v, want no with reason %q", unnamed, branch.unnamedReason)
					}
					if named.PassStands.Answer != model.PassStandsNo || slices.Contains(named.PassStands.Roles, ciResultRole) ||
						named.CI == nil || named.CI.State != model.CIStateFail || named.CI.Result != "ci-run:901" {
						t.Errorf("the read naming the head stands %+v with CI %+v, want no on the parent's failed run 901", named.PassStands, named.CI)
					}
				})
			}
		}
	}
}

func TestTheGatesReadAtAPriorCommitKeepsTheBranchFilter(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" ci_repo="` + matrixParent + `"`
	verification := checkStatesBlock("excluded", attributes+` branches="release/other"`, "CI builds the other branch.") + "\n" +
		checkStatesBlock("applies", attributes+` branches="`+matrixFork+`:fix"`, "CI builds the fix branch.")
	r := newParentMatrixRig(t, verification)
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 901, "completed", "failure", ciRunCompletedAt)
	control := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "excluded").CI
	if control == nil || control.State != model.CIStateFail || control.Result != "ci-run:901" {
		t.Fatalf("the named results route answers CI %+v, want the parent's failed run 901", control)
	}
	body, _, err := r.served.readIssueChecks(t.Context(), r.issue, eachHeadH1, false, &ciGate{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	results := issueResults{Checks: body.Checks}
	ci := checkOf(t, results, "excluded").CI
	if ci == nil || ci.State != model.CIStateUnread || ci.Result != "" {
		t.Errorf("the gate's prior-commit read answers CI %+v, want unread with no run from the excluded branch", ci)
	}
	applies := checkOf(t, results, "applies").CI
	if applies == nil || applies.State != model.CIStateFail || applies.Result != "ci-run:901" {
		t.Errorf("the gate's prior-commit read on the applicable branch answers CI %+v, want the parent's failed run 901", applies)
	}
}

func TestScopedCIRecordDoesNotFallBackToAnotherRepository(t *testing.T) {
	t.Parallel()
	head := delivery.NewestHead{Repo: matrixFork, Number: 70, HeadSHA: eachHeadH1}
	for _, tc := range []struct{ scope, want string }{
		{matrixParent, ""},
		{matrixFork, matrixFork},
		{"", matrixFork},
	} {
		records := ciRecordHeads{reader: &comparisonReader{}, rowsRead: true}
		got, err := records.of(t.Context(), head, tc.scope, displaymodel.CheckBlock{})
		if err != nil || got.Repo != tc.want {
			t.Errorf("no candidate with ci_repo %q: repository %q, err=%v, want %q", tc.scope, got.Repo, err, tc.want)
		}
		direct := ciRecordHead(head, tc.scope, []delivery.NewestHead{head}, nil, nil, nil)
		if direct.Repo != tc.want {
			t.Errorf("nonmatching candidate with ci_repo %q: repository %q, want %q", tc.scope, direct.Repo, tc.want)
		}
	}
}

func siblingListenerRecord(repo string, jobs ...cistore.Check) cistore.State {
	state := parentAbsenceState(repo, jobs...)
	state.Number = "71"
	state.SettledHash = state.Hash()
	return state
}

func seedOtherForkAtSharedCommit(t *testing.T, r *parentAbsenceRig) {
	t.Helper()
	writeHead(t, r.database, matrixParent, 71, eachHeadH1, "open", "")
	r.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4243
		where repo = $2 and number = 71`, matrixThird, matrixParent)
	r.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
		r.issue, "https://github.com/"+matrixParent+"/pull/71")
	r.records.set(siblingListenerRecord(matrixParent))
}

func TestResultsReadBranchChecksShareTheWholeParentListenerRecord(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" ci_repo="` + matrixParent + `"`
	verification := checkStatesBlock("first", attributes+` branches="`+matrixFork+`:fix"`, "CI builds the first fork's fix.") + "\n" +
		checkStatesBlock("second", attributes+` branches="`+matrixThird+`:fix"`, "CI builds the second fork's fix.")
	r := newParentAbsenceRigOf(t, true, verification, true, false)
	seedOtherForkAtSharedCommit(t, r)
	passes := []struct {
		check, id string
		number    int
	}{
		{"first", storedParentAbsence(t, r.checkStatesRig, "first", eachHeadH1, matrixFork), 70},
		{"second", storedParentAbsence(t, r.checkStatesRig, "second", eachHeadH1, matrixThird), 71},
	}
	control := readResults(t, r.route, r.issue)
	for _, pass := range passes {
		stands := checkOf(t, control, pass.check).PassStands
		if len(stands.Subjects) != 1 {
			t.Fatalf("control: %s has subjects %+v, want only #%d", pass.check, stands.Subjects, pass.number)
		}
		subject := stands.Subjects[0]
		if subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != pass.number || subject.Answer != model.PassStandsYes ||
			!slices.Contains(subject.Results, pass.id) {
			t.Fatalf("control: %s's subject %+v must stand at #%d on fallback %s", pass.check, subject, pass.number, pass.id)
		}
	}

	for _, failed := range []string{"71", "70"} {
		first, second := parentAbsenceState(matrixParent), siblingListenerRecord(matrixParent)
		if failed == "71" {
			second = siblingListenerRecord(matrixParent, parentAbsenceJob("failure"))
		} else {
			first = parentAbsenceState(matrixParent, parentAbsenceJob("failure"))
		}
		r.records.set(first)
		r.records.set(second)
		read := readResults(t, r.route, r.issue)
		for _, pass := range passes {
			stands := checkOf(t, read, pass.check).PassStands
			if len(stands.Subjects) != 1 {
				t.Fatalf("with failure at #%s, %s has subjects %+v, want only #%d", failed, pass.check, stands.Subjects, pass.number)
			}
			subject := stands.Subjects[0]
			if subject.Answer != model.PassStandsNo || slices.Contains(subject.Results, pass.id) ||
				subject.CI == nil || subject.CI.State != model.CIStateFail || subject.CI.Result != "ci-run:912" {
				t.Errorf("with failure at #%s, %s stands %+v with CI %+v, want no on failed run 912", failed, pass.check, subject, subject.CI)
			}
		}
	}
}

func TestResultsReadAtCommitCountsAFormerSiblingInTheParentListenerRecord(t *testing.T) {
	t.Parallel()
	r := newParentAbsenceRig(t, true)
	seedOtherForkAtSharedCommit(t, r)
	id := storedParentAbsence(t, r.checkStatesRig, "pa", eachHeadH1, matrixParent)
	pushHead(t, r.database, matrixParent, 71, eachHeadH1, eachHeadH2, "", time.Now().Add(time.Hour))
	var former bool
	if err := r.database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from pull_request_former_heads f join pull_request_heads h using (repo, number)
		where f.repo = $1 and f.number = 71 and f.head_sha = $2 and h.head_sha = $3 and h.head_repo = $4)`,
		matrixParent, eachHeadH1, eachHeadH2, matrixThird).Scan(&former); err != nil || !former {
		t.Fatalf("control: #71 must be a former head of %s at %s and now at %s: found=%v err=%v", matrixThird, eachHeadH1, eachHeadH2, former, err)
	}
	control := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pa").PassStands
	if control.Answer != model.PassStandsYes || !slices.Contains(control.Results, id) {
		t.Fatalf("control: pa stands %+v, want its fallback %s to stand while both records prove absence", control, id)
	}

	r.records.set(siblingListenerRecord(matrixParent, parentAbsenceJob("failure")))
	check := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pa")
	if check.PassStands.Answer != model.PassStandsNo || slices.Contains(check.PassStands.Results, id) ||
		check.CI == nil || check.CI.State != model.CIStateFail || check.CI.Result != "ci-run:912" {
		t.Errorf("pa stands %+v with CI %+v, want no on former #71's failed run 912", check.PassStands, check.CI)
	}
}
