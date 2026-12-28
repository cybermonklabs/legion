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
