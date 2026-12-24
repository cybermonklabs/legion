package api

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// legacyRecord records, in the older CI mode's listener record, a completed run of job at sha of
// repository's pull request #70 with conclusion.
func (r *legacyCheckStatesRig) legacyRecord(t *testing.T, repository, sha, job string, id uint64, conclusion string) {
	t.Helper()
	owner, repo, _ := strings.Cut(repository, "/")
	if err := r.listener.Record(testnats.Context(t), contracts.CIObservation{
		Owner: owner, Repo: repo, Number: "70", SHA: sha, CheckName: contracts.CheckNameKey(job),
		CheckRunID: id, Status: "completed", Conclusion: conclusion, ObservedAt: ciRunCompletedAt,
	}); err != nil {
		t.Fatalf("record the legacy %s of %s in %s: %v", conclusion, job, repository, err)
	}
}

// TestTheLegacyCIModeReadsAParentHeadByTheSameRule: in the older CI mode a check at an installed
// parent's pull request's head reads exactly one listener record, by the rule the event mode reads
// by (review blocker 7): a check with no ci_repo the parent's where it holds a run of the head, else
// the fork's; one whose ci_repo names the fork the fork's alone; one whose ci_repo names the parent
// the parent's alone. Published under the parent, the pull request's repository.
//
// Mutant: one legacy record read for every check (k5 reads the parent's success).
func TestTheLegacyCIModeReadsAParentHeadByTheSameRule(t *testing.T) {
	t.Parallel()
	ciCheck := ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	verification := checkStatesBlock("k3", ciCheck, "CI builds the server at the head.") + "\n" +
		checkStatesBlock("k5", ciCheck+` ci_repo="`+matrixFork+`"`, "CI builds the server in the fork.") + "\n" +
		checkStatesBlock("k6", ciCheck+` ci_repo="`+matrixParent+`"`, "CI builds the server in the parent.")
	success := stateAt{state: "yes", ciCase: "success", roles: []string{ciResultRole}}
	failure := stateAt{state: "no", reason: "fail", ciCase: ciCaseFailure}
	for _, parentRun := range []bool{true, false} {
		name := "the parent's listing holds a run"
		if !parentRun {
			name = "no run of the parent"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newLegacyCheckStatesRig(t, verification, false)
			rig.exec(t, `update projects set default_repo = $1 where key = $2`, matrixFork, ciJobProject)
			writeHead(t, rig.database, matrixParent, 70, eachHeadH1, "open", rig.issue)
			rig.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, matrixFork, matrixParent)
			if parentRun {
				rig.legacyRecord(t, matrixParent, eachHeadH1, checkStatesJob, 901, "success")
			}
			rig.legacyRecord(t, matrixFork, eachHeadH1, checkStatesJob, 902, "failure")
			rig.owe(t, rig.issue)
			settleOwed(t, rig.checkStatesRig)
			if parentRun {
				wantPublished(t, "no ci_repo, the parent's run", rig.checkStatesRig, "k3", matrixParent, eachHeadH1, success)
				wantPublished(t, "ci_repo the parent", rig.checkStatesRig, "k6", matrixParent, eachHeadH1, success)
			} else {
				wantPublished(t, "no ci_repo, no run of the parent: the fork's", rig.checkStatesRig, "k3", matrixParent, eachHeadH1, failure)
			}
			wantPublished(t, "ci_repo the fork", rig.checkStatesRig, "k5", matrixParent, eachHeadH1, failure)
		})
	}
}
