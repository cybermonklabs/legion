package api

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

// gateFailsBuild is whether the gate of repo#number at eachHeadH1 fails the check build; a gate that
// answers an error or no read fails the test.
func gateFailsBuild(t *testing.T, r *parentMatrixRig, repo string, number int) bool {
	t.Helper()
	got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, repo, "main", number)
	if err != nil || !got.Read {
		t.Fatalf("the gate of %s#%d answered %+v, %v; want a read", repo, number, got, err)
	}
	return slices.Contains(got.Failing, "build")
}

// TestAForksOwnPullRequestsGateReadsItsOwnCIRecordBesideAParentsAtItsCommit: the gate takes the CI
// record of the pull request it reads for, and no other pull request's at its commit. The fork's own
// #90 and a parent's #70 whose head is the same fork commit are both attributed to the issue, and the
// fork's record and the parent's give opposite verdicts, either way round. #90's gate reads the
// fork's record, as main's read of a pull request in its own repository does, and #70's gate reads
// the parent's, which holds a fact of the commit (ciRecordHead).
//
// Control: #70's gate answers the parent's verdict.
//
// Mutant: the gate takes the record CIHeadFor chooses among every pull request at the commit, the
// lowest-numbered #70's, so #90's gate answers the parent's verdict (M-GateRowIgnored).
func TestAForksOwnPullRequestsGateReadsItsOwnCIRecordBesideAParentsAtItsCommit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ fork, parent string }{{"success", "failure"}, {"failure", "success"}} {
		t.Run("the fork's record "+row.fork, func(t *testing.T) {
			t.Parallel()
			r := newParentMatrixRig(t, checkStatesBlock("build", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server."))
			r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
			writeHead(t, r.database, matrixFork, 90, eachHeadH1, "open", r.issue)
			r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 971, "completed", row.parent, ciRunCompletedAt)
			r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 972, "completed", row.fork, ciRunCompletedAt)
			if fails, want := gateFailsBuild(t, r, matrixParent, 70), row.parent != "success"; fails != want {
				t.Errorf("control: #70's gate fails build %v, want %v from the parent's record (%s)", fails, want, row.parent)
			}
			if fails, want := gateFailsBuild(t, r, matrixFork, 90), row.fork != "success"; fails != want {
				t.Errorf("#90's gate fails build %v, want %v from the fork's own record (%s), not the parent's (%s)", fails, want, row.fork, row.parent)
			}
		})
	}
}

func TestAParentsStatusAloneDoesNotHideTheForksCheckRun(t *testing.T) {
	t.Parallel()
	r := newParentMatrixRig(t, checkStatesBlock("build", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server."))
	r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
	lane := newCILaneFedRig(t, r.database.Pool)
	r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, 981, "completed", "success", ciRunCompletedAt)
	if gateFailsBuild(t, r, matrixParent, 70) {
		t.Fatal("the gate did not see the fork's successful run before the parent had any evidence")
	}

	status := ciLaneFedStatus(ciLaneFedStatusSteps()[0])
	status["sha"], status["name"] = eachHeadH1, matrixParent
	repository := ciLaneFedRepository()
	repository["full_name"], repository["owner"] = matrixParent, map[string]any{"login": "acme-upstream"}
	status["repository"] = repository
	lane.deliver("status", status)
	lane.settle("the parent's commit status")
	head, err := cievents.Read(t.Context(), r.database.Pool, matrixParent, eachHeadH1)
	if err != nil || !head.Known || !head.StatusOnly {
		t.Fatalf("the parent's CI record is %+v, %v, want only a commit status", head, err)
	}
	if gateFailsBuild(t, r, matrixParent, 70) {
		t.Error("the parent's commit status hid the fork's successful check run")
	}

	r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 982, "completed", "failure", ciRunCompletedAt)
	if !gateFailsBuild(t, r, matrixParent, 70) {
		t.Error("the parent's check run did not supersede the fork's check run")
	}
}

// TestEachParentsGateReadsItsOwnCIRecordAtAForkCommitTheyShare: two parents' pull requests whose head
// is one fork commit, #70 of acme-upstream/widgets and #80 of acme/third, are both attributed to the
// issue, and their CI records give opposite verdicts, either way round. Each gate reads its own pull
// request's record, which holds a fact of the commit (ciRecordHead), and answers that record's
// verdict.
//
// Control: #70's gate answers #70's verdict.
//
// Mutant: the gate takes the record CIHeadFor chooses among every pull request at the commit, the
// lowest-numbered #70's, so #80's gate answers #70's verdict (M-GateRowIgnored).
func TestEachParentsGateReadsItsOwnCIRecordAtAForkCommitTheyShare(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ first, second string }{{"success", "failure"}, {"failure", "success"}} {
		t.Run("#70's record "+row.first, func(t *testing.T) {
			t.Parallel()
			r := newParentMatrixRig(t, checkStatesBlock("build", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI builds the server."))
			r.seedParentHead(t, matrixShapes[0], matrixHolders[0])
			writeHead(t, r.database, matrixThird, 80, eachHeadH1, "open", r.issue)
			r.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 80`, matrixFork, matrixThird)
			r.ci.webhook(matrixParent, eachHeadH1, checkStatesJob, 961, "completed", row.first, ciRunCompletedAt)
			r.ci.webhook(matrixThird, eachHeadH1, checkStatesJob, 962, "completed", row.second, ciRunCompletedAt)
			if fails, want := gateFailsBuild(t, r, matrixParent, 70), row.first != "success"; fails != want {
				t.Errorf("control: #70's gate fails build %v, want %v from #70's record (%s)", fails, want, row.first)
			}
			if fails, want := gateFailsBuild(t, r, matrixThird, 80), row.second != "success"; fails != want {
				t.Errorf("#80's gate fails build %v, want %v from #80's own record (%s), not #70's (%s)", fails, want, row.second, row.first)
			}
		})
	}
}
