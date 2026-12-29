package api

import (
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logtest"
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

func TestAParentGateDoesNotUseASiblingNumberInTheForksListener(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" ci_repo="` + matrixFork + `"`
	r := newParentAbsenceRigOf(t, true, checkStatesBlock("pa", attributes, "The fork builds the server."), true, false)
	storedParentAbsence(t, r.checkStatesRig, "pa", eachHeadH1, matrixFork)
	writeHeadOf(t, r.database, matrixParent, 71, r.issue, prEventOf("opened", eachHeadH1, 0))
	writeHeadOf(t, r.database, matrixParent, 71, r.issue, pushOf(eachHeadH1, eachHeadH2, 1))
	writeHead(t, r.database, matrixFork, 71, eachHeadH1, "open", "")
	foreign := parentAbsenceState(matrixFork, parentAbsenceJob("failure"))
	foreign.Number = "71"
	foreign.SettledHash = foreign.Hash()
	r.records.set(foreign)

	got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	if err != nil || !got.Read || slices.Contains(got.Failing, "pa") {
		t.Errorf("the parent's gate answers %+v (%v), want the verified fallback to stand", got, err)
	}
	want := []string{cistore.RevisionKey("acme", "widgets", "70", eachHeadH1)}
	if !slices.Equal(got.RecordKeys, want) {
		t.Errorf("the parent's gate read %v, want only %v", got.RecordKeys, want)
	}
}

func TestTheGateLogsTheRepositoryOfEachListenerRecord(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" ci_repo="`
	verification := checkStatesBlock("parent", attributes+matrixParent+`"`, "The parent builds the server.") + "\n" +
		checkStatesBlock("fork", attributes+matrixFork+`"`, "The fork builds the server.")
	r := newParentAbsenceRigOf(t, true, verification, false, false)
	r.records.mu.Lock()
	r.records.states = nil
	r.records.mu.Unlock()
	logs := &logtest.Buffer{}
	deps := r.served.deps
	deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	got, err := NewGateReader(deps, nil).ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{
		cistore.RevisionKey("acme-upstream", "widgets", "70", eachHeadH1),
		cistore.RevisionKey("acme", "widgets", "70", eachHeadH1),
	}
	if !slices.Equal(slices.Sorted(slices.Values(got.RecordKeys)), slices.Sorted(slices.Values(keys))) {
		t.Fatalf("the gate read %v, want both record keys %v", got.RecordKeys, keys)
	}
	var repos []string
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch: merge gate: the listener's CI record cannot decide a check" && line["check_run"] == checkStatesJob {
			repo, _ := line["repo"].(string)
			repos = append(repos, repo)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(repos)), []string{matrixParent, matrixFork}) {
		t.Errorf("the gate logged missing records in %v, want %s and %s", repos, matrixParent, matrixFork)
	}
}

func TestTheGateKeepsALegacyListenerAliasSeparateFromTheRepositoryRecord(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" ci_repo="` + matrixFork + `"`
	const gateBranch = ` branches="` + matrixFork + `:fix"`
	verification := checkStatesBlock("ordinary", attributes+gateBranch, "The fork builds the server.") + "\n" +
		checkStatesBlock("aggregate", attributes+` branches="`+matrixThird+`:fix"`, "The other fork verifies its changes.") + "\n" +
		checkStatesBlock("fallback", attributes+gateBranch, "The fork verifies its changes.")
	r := newParentAbsenceRigOf(t, true, verification, true, false)
	writeHead(t, r.database, matrixFork, 71, eachHeadH1, "open", r.issue)
	r.exec(t, `update pull_request_heads set head_ref = 'fix', head_repo = $1, head_repo_id = 4243 where repo = $2 and number = 71`, matrixThird, matrixFork)
	storedParentAbsence(t, r.checkStatesRig, "fallback", eachHeadH1, matrixFork)
	storedParentAbsence(t, r.checkStatesRig, "aggregate", eachHeadH1, matrixThird)
	r.records.set(parentAbsenceState(matrixFork, parentAbsenceJob("failure")))
	success := parentAbsenceJob("success")
	success.CheckRunID = 903
	aggregate := parentAbsenceState(matrixFork, success)
	aggregate.Number = "71"
	aggregate.SettledHash = aggregate.Hash()
	r.records.set(aggregate)

	_, reader, err := r.served.readIssueChecks(t.Context(), r.issue, eachHeadH1, false, newCIGate(matrixParent, 70), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ check, repo, state, result string }{
		{"ordinary", matrixFork, model.CIStateFail, "ci-run:912"},
		{"aggregate", matrixThird, model.CIStatePass, "ci-run:903"},
		{"fallback", matrixFork, model.CIStateFail, "ci-run:912"},
	} {
		ci := reader.headCI[want.check][ciHeadKeyOf(want.repo, eachHeadH1)]
		if ci == nil || ci.State != want.state || ci.Result != want.result {
			t.Errorf("%s at %s answers %+v, want %s from %s", want.check, want.repo, ci, want.state, want.result)
		}
	}

	got, err := r.gate.ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	wantKeys := []string{
		cistore.RevisionKey("acme", "widgets", "70", eachHeadH1),
		cistore.RevisionKey("acme", "widgets", "71", eachHeadH1),
	}
	if err != nil || !got.Read || !slices.Equal(slices.Sorted(slices.Values(got.Failing)), []string{"fallback", "ordinary"}) ||
		!slices.Equal(slices.Sorted(slices.Values(got.RecordKeys)), wantKeys) {
		t.Errorf("the parent's gate answers %+v (%v), want both checks to fail from #70 and exactly the keys %v", got, err, wantKeys)
	}
}

func TestTheGateKeepsAMergedListenerRecordHistoricalWhenAnotherRepositoryUsesItsNumber(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `"`
	r := newParentAbsenceRigOf(t, true, checkStatesBlock("build", attributes, "CI builds the server."), true, false)
	writeHead(t, r.database, matrixFork, 70, eachHeadH1, "merged", r.issue)
	r.exec(t, `update pull_request_heads set head_repo = $1, head_repo_id = 4243 where repo = $2 and number = 70`, matrixThird, matrixFork)
	r.records.set(parentAbsenceState(matrixParent, parentAbsenceJob("success")))
	merged := parentAbsenceState(matrixFork, parentAbsenceJob("success"))
	merged.SuiteFacts = nil
	merged.SettledHash = merged.Hash()
	r.records.set(merged)

	_, reader, err := r.served.readIssueChecks(t.Context(), r.issue, eachHeadH1, false, newCIGate(matrixParent, 70), nil)
	if err != nil {
		t.Fatal(err)
	}
	ci := reader.headCI["build"][ciHeadKeyOf(matrixThird, eachHeadH1)]
	if ci == nil || ci.State != model.CIStatePass || ci.Result != "ci-run:902" {
		t.Errorf("the merged pull request's listener record answers %+v, want its historical run 902 to pass", ci)
	}
}

func TestTheGateNamesTheSelectedListenerRecordInFallbackDetail(t *testing.T) {
	t.Parallel()
	const attributes = ciCheckOrdinary + ` ci_check="` + checkStatesJob + `" ci_repo="` + matrixParent + `"`
	r := newParentAbsenceRigOf(t, true, checkStatesBlock("fallback", attributes, "CI verifies the parent."), true, false)
	storedParentAbsence(t, r.checkStatesRig, "fallback", eachHeadH1, matrixFork)
	parent := parentAbsenceState(matrixParent, parentAbsenceJob("success"))
	parent.SuiteFacts = nil
	parent.SettledHash = parent.Hash()
	r.records.set(parent)
	logs := &logtest.Buffer{}
	deps := r.served.deps
	deps.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	got, err := NewGateReader(deps, nil).ResultsAt(t.Context(), r.issue, eachHeadH1, matrixParent, "main", 70)
	wantKeys := []string{cistore.RevisionKey("acme-upstream", "widgets", "70", eachHeadH1)}
	if err != nil || !slices.Equal(got.RecordUndecided, []string{"fallback"}) || !slices.Equal(got.RecordKeys, wantKeys) {
		t.Fatalf("the parent's gate answers %+v (%v), want a gap in the record %v", got, err, wantKeys)
	}
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] != "dispatch: merge gate: the listener's CI record cannot decide a check" || line["check_run"] != checkStatesJob {
			continue
		}
		detail, _ := line["detail"].(string)
		if line["repo"] != matrixParent || !strings.Contains(detail, matrixParent+"#70") || strings.Contains(detail, matrixFork+"#70") {
			t.Errorf("the diagnostic describes %v, want it to name only the selected parent record", line)
		}
		return
	}
	t.Error("the gate logged no diagnostic for the parent record's missing suite facts")
}
