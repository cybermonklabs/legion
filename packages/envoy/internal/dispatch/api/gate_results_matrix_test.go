package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestReadinessDirectResultsMatrix(t *testing.T) {
	t.Parallel()
	ready := mergebot.Readiness{Ready: true}
	notPassed := mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}
	unread := mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactIssueResults}
	k1, c1 := []string{"k1"}, []string{"c1"}

	t.Run("interim_absent", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		// A real successful listing with no go-checks run, not a window snapshot that
		// cannot distinguish an absent run from an undecided conclusion.
		r.github.set(r.repo, headCommit, completedRun(81, "unrelated-job", "success"))
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "c1")
		requireMatrixCI(t, check, "absent", model.PassStandsNo, model.PassStandsReasonNoResult)
		requireMatrixGate(t, r, headCommit, 70, []displaymodel.CheckBlock{check}, ready, c1, c1)
	})
	t.Run("interim_not_proved", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateCheck)
		requireMatrixGate(t, r, headCommit, 70, nil, ready, k1, k1)
	})
	t.Run("interim_failed", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateCheck)
		response := recordResult(t, r.handler, r.issue, resultBody("k1", "fail", headCommit, map[string]any{"failed": 1}))
		if response.Code != http.StatusCreated {
			t.Fatalf("record the failed result: HTTP %d, %s", response.Code, response.Body.String())
		}
		requireMatrixGate(t, r, headCommit, 70, nil, notPassed, k1, nil)
	})
	t.Run("interim_unread", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		// No listing fixture for the recorded head: the GitHub stand-in refuses the read.
		// The window snapshot cannot produce this listing error. Feed the actual results
		// reader's answer to the gate's compiled check-to-readiness boundary.
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "c1")
		requireMatrixCI(t, check, "github_unreadable", model.PassStandsUnknown, model.PassStandsReasonReadFailed)
		requireMatrixGate(t, r, headCommit, 70, []displaymodel.CheckBlock{check}, unread, c1, nil)
	})
	t.Run("interim_in_progress", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		r.evidence = mergebot.SnapshotChecks{Head: headCommit, Successful: []string{"ci-ok"}, Running: []string{"go-checks"}}
		requireMatrixGate(t, r, headCommit, 70, nil, notPassed, c1, nil)
		r.github.set(r.repo, headCommit, map[string]any{"id": int64(81), "name": "go-checks", "status": "in_progress", "html_url": ciRunURL(81)})
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "c1")
		requireMatrixCI(t, check, "not_completed", model.PassStandsNo, model.PassStandsReasonNoResult)
	})
	t.Run("interim_wrong_derived_head", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		r.head(t, 70, "legion/work", newHeadCommit, nil)
		r.github.set(r.repo, newHeadCommit, completedRun(81, "go-checks", "success"))
		r.evidence = mergebot.SnapshotChecks{Head: headCommit, Successful: []string{"ci-ok", "go-checks"}}
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "c1")
		requireMatrixCI(t, check, "not_derived_at", model.PassStandsNo, model.PassStandsReasonNoResult)
		requireMatrixGate(t, r, headCommit, 70, nil, notPassed, c1, nil)
		// The stale requested head also blocks the outer reader. Test the classification
		// separately so that stale-head defense cannot hide a broadened interim.
		classified := gateResultsOf([]displaymodel.CheckBlock{check}, c1, true)
		classified.AcceptanceRequired, classified.AcceptancePassed = true, true
		requireMatrixReadiness(t, classified, botReadiness(r.issue, headCommit, 70, classified), notPassed, c1, nil)
	})
	t.Run("interim_no_head", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, ciEachHeadVerification)
		writeHead(t, r.served.deps.Store, r.repo, 70, headCommit, "open", "")
		tag, err := r.served.deps.Store.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = $2`,
			r.issue, "https://github.com/acme/widgets/pull/70")
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove the issue's only head link: removed %d, error %v", tag.RowsAffected(), err)
		}
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "c1")
		requireMatrixCI(t, check, "no_head", model.PassStandsNo, model.PassStandsReasonNoResult)
		results, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
		if err == nil || !strings.Contains(err.Error(), "acme/widgets#70") {
			t.Fatalf("gate with no stored head for the issue: results=%+v error=%v; want the missing head of acme/widgets#70", results, err)
		}
		// As above, also exercise the classifier without the outer missing-head guard.
		classified := gateResultsOf([]displaymodel.CheckBlock{check}, c1, true)
		classified.AcceptanceRequired, classified.AcceptancePassed = true, true
		requireMatrixReadiness(t, classified, botReadiness(r.issue, headCommit, 70, classified), notPassed, c1, nil)
	})
	t.Run("interim_ends_with_branch", func(t *testing.T) {
		t.Parallel()
		const wholeBranch = "legion/GATE-1"
		r := newMatrixGateRig(t, gateCheck)
		r.head(t, 70, gateBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, newHeadCommit, nil)
		acceptancePlan(t, r, []string{"implementer"}, 1)
		recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, newHeadCommit, time.Now())
		requireMatrixGate(t, r, newHeadCommit, 71, nil, ready, k1, k1)

		uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateCheck+"\n"+gateBranchCICheck)
		merged := time.Now()
		r.head(t, 70, gateBranch, headCommit, &merged)
		var state, branch string
		err := r.served.deps.Store.Pool.QueryRow(t.Context(), `select state, head_ref from pull_request_heads where repo = $1 and number = 70`, r.repo).Scan(&state, &branch)
		if err != nil || state != "merged" || branch != gateBranch {
			t.Fatalf("store the only pull request on the named branch as merged: state=%q branch=%q error=%v", state, branch, err)
		}
		// #71 is the issue's own pull request. The named check is not due on it,
		// but its branch declaration still ends the interim for the whole issue.
		requireMatrixGate(t, r, newHeadCommit, 71, nil, notPassed, k1, nil)
	})
	t.Run("interim_no_route_mask", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateCheck)
		// The readiness decision can excuse k1; neither version of the result route can.
		requireMatrixGate(t, r, headCommit, 70, nil, ready, k1, k1)
		requireMatrixNoResult(t, checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "k1"))
		response := dispatchRequest(t, r.handler, http.MethodGet, "/api/v2/issues/"+r.issue+"/checks?at="+headCommit, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read v2 checks: HTTP %d, %s", response.Code, response.Body.String())
		}
		items := decodeBody[page[displaymodel.CheckBlock]](t, response).Items
		requireMatrixNoResult(t, checkOf(t, issueResults{Checks: items}, "k1"))
	})
	t.Run("branched_old_head", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCheck)
		r.head(t, 70, gateBranch, headCommit, nil)
		r.pass(t, "k1", headCommit)
		requireMatrixGate(t, r, headCommit, 70, nil, ready, nil, nil)
		r.head(t, 70, gateBranch, newHeadCommit, nil)
		recordMatrixAssigneeAcceptance(t, r, 70, newHeadCommit)
		requireMatrixGate(t, r, newHeadCommit, 70, nil, notPassed, k1, nil)
	})
	t.Run("retracted", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCheck)
		r.head(t, 70, gateBranch, headCommit, nil)
		id := r.pass(t, "k1", headCommit)
		requireMatrixGate(t, r, headCommit, 70, nil, ready, nil, nil)
		response := retractAsPerson(t, r.handler, id, "The run tested the wrong branch.")
		if response.Code != http.StatusCreated {
			t.Fatalf("retract pass %s: HTTP %d, %s", id, response.Code, response.Body.String())
		}
		requireMatrixGate(t, r, headCommit, 70, nil, notPassed, k1, nil)
	})
	t.Run("moved_words", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCheck)
		r.head(t, 70, gateBranch, headCommit, nil)
		r.pass(t, "k1", headCommit)
		requireMatrixGate(t, r, headCommit, 70, nil, ready, nil, nil)
		uploadDocument(t, r.handler, "/api/v1/issues/"+r.issue, "verification.md", gateBranchCheckReworded)
		requireMatrixGate(t, r, headCommit, 70, nil, notPassed, k1, nil)
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "k1")
		if len(check.Results) != 1 || check.Results[0].CheckWordsMoved == nil || !*check.Results[0].CheckWordsMoved {
			t.Fatalf("read the pass against the new words: results=%+v; want the old pass marked as using changed words", check.Results)
		}
	})
	t.Run("ci_proved", func(t *testing.T) {
		t.Parallel()
		r := newMatrixGateRig(t, gateBranchCICheck)
		r.head(t, 70, gateBranch, headCommit, nil)
		r.evidence = mergebot.SnapshotChecks{Head: headCommit, Successful: []string{"ci-ok", "go-checks"}}
		requireMatrixGate(t, r, headCommit, 70, nil, ready, nil, nil)
		r.github.set(r.repo, headCommit, completedRun(81, "go-checks", "success"))
		check := checkOf(t, readResultsAt(t, r.handler, r.issue, headCommit), "c1")
		requireMatrixCI(t, check, "success", model.PassStandsYes, "")
		if len(check.Results) != 1 || check.Results[0].CommitSHA != headCommit || check.Results[0].Verdict != "pass" {
			t.Fatalf("derived a result of c1: %+v; want one pass of go-checks at %s", check.Results, headCommit)
		}
	})
	t.Run("ci_ok_cutover", func(t *testing.T) {
		t.Parallel()
		r := newGateRig(t, "# Verification\n")
		r.head(t, 70, gateBranch, ciOKTestHead, nil)
		recordMatrixAssigneeAcceptance(t, r, 70, ciOKTestHead)
		// The document write route refuses new checks naming ci-ok. Enter through the
		// compiled reader with the parsed legacy block, as results_ci_ok_test.go does.
		legacy := ciOKCheckOf(r.issue, "ci-ok")
		legacy.Branches = []string{gateBranch}
		end := contracts.CIOKEvidenceEnd
		r.github.set(r.repo, ciOKTestHead, ciOKRunStarted(81, "ci-ok", "success", end.Add(-time.Hour)))
		before := matrixReadLegacyCheck(t, r, legacy, nil)
		ciOKWants(t, "ci-ok before the cutover", before, "pass", "success", "pass", 81)
		requireMatrixGate(t, r, ciOKTestHead, 70, []displaymodel.CheckBlock{before}, ready, nil, nil)

		r.github.set(r.repo, ciOKTestHead, ciOKRunStarted(82, "ci-ok", "success", end))
		after := matrixReadLegacyCheck(t, r, legacy, nil)
		ciOKWants(t, "ci-ok at the cutover", after, "no_result", "absent", "", 0)
		requireMatrixGate(t, r, ciOKTestHead, 70, []displaymodel.CheckBlock{after}, notPassed, c1, nil)

		snapshot := &ciSnapshotEvidence{repo: r.repo, checks: mergebot.SnapshotChecks{Head: ciOKTestHead, Successful: []string{"ci-ok"}}}
		fromSnapshot := matrixReadLegacyCheck(t, r, legacy, snapshot)
		ciOKWants(t, "ci-ok success in the snapshot without a run start", fromSnapshot, "no_result", "absent", "", 0)
		requireMatrixGate(t, r, ciOKTestHead, 70, []displaymodel.CheckBlock{fromSnapshot}, notPassed, c1, nil)
	})

	for _, row := range []struct {
		name                       string
		ownCommit, wrongPR, legion bool
		want                       bool
	}{
		{name: "assignee_current", want: true},
		{name: "assignee_old_head", ownCommit: true},
		{name: "assignee_wrong_pr", wrongPR: true},
		{name: "legion_requires_daemon", legion: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newAcceptanceGateRig(t, true)
			accepted := h.Origin.SHA("p11")
			r.head(t, 70, "b70", accepted, nil)
			if row.legion {
				// An authenticated implementer run makes #70 a Legion pull request
				// independently of the branch name; it is not an owner acceptance run.
				recordGateDaemonRun(t, r, 70, 1, "implementer", "", "", h.Clock.Now())
			}
			number := 70
			if row.wrongPR {
				number = 71
				r.head(t, number, "b71", accepted, nil)
			}
			recordMatrixAssigneeAcceptance(t, r, number, accepted)
			head := accepted
			if row.ownCommit {
				requireMatrixAcceptance(t, r, accepted, 70, true)
				head = h.Origin.Commit(t, h.Origin.Clone(t), accepted, "change after acceptance", map[string]string{"own.txt": "an own change\n"})
				r.head(t, 70, "b70", head, nil)
			}
			if row.wrongPR {
				requireMatrixAcceptance(t, r, accepted, 71, true)
			}
			requireMatrixAcceptance(t, r, head, 70, row.want)
		})
	}
	for _, row := range []struct {
		name            string
		legion, wrongPR bool
	}{
		{name: "no_steps_legion", legion: true},
		{name: "no_steps_non_legion"},
		{name: "no_steps_wrong_pr", wrongPR: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, h := newAcceptanceGateRig(t, false)
			head := h.Origin.SHA("p11")
			r.head(t, 70, "b70", head, nil)
			requireMatrixAcceptance(t, r, head, 70, false)
			if row.legion {
				recordMatrixAssigneeAcceptance(t, r, 70, head)
				requireMatrixAcceptance(t, r, head, 70, true)
				r.head(t, 70, "legion/"+r.issue, head, nil)
				requireMatrixAcceptance(t, r, head, 70, false)
				recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
			} else {
				if row.wrongPR {
					r.head(t, 71, "b71", head, nil)
					recordMatrixAssigneeAcceptance(t, r, 71, head)
					requireMatrixAcceptance(t, r, head, 71, true)
					requireMatrixAcceptance(t, r, head, 70, false)
				}
				recordMatrixAssigneeAcceptance(t, r, 70, head)
			}
			requireMatrixAcceptance(t, r, head, 70, true)
		})
	}
	t.Run("plan_steps_passed_for_another_pr", func(t *testing.T) {
		t.Parallel()
		r, h := newAcceptanceGateRig(t, true)
		head := h.Origin.SHA("p11")
		r.head(t, 70, "legion/"+r.issue, head, nil)
		r.head(t, 71, "legion/"+r.issue+".other", head, nil)
		recordGateDaemonRun(t, r, 71, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
		requireMatrixAcceptance(t, r, head, 71, true)
		requireMatrixAcceptance(t, r, head, 70, false)
		h.Clock.Advance(time.Second)
		recordGateDaemonRun(t, r, 70, 2, workflowstore.RoleAcceptance, workflowstore.ResultPassed, head, h.Clock.Now())
		requireMatrixAcceptance(t, r, head, 70, true)
	})
}

func newMatrixGateRig(t *testing.T, verification string) gateRig {
	t.Helper()
	r := newGateRig(t, verification)
	recordMatrixAssigneeAcceptance(t, r, 70, headCommit)
	return r
}

// requireMatrixGate normally uses ResultsAt. With already-read checks it uses the same gate
// continuation, for listing evidence the window snapshot cannot supply and for legacy ci-ok.
func requireMatrixGate(t *testing.T, r gateRig, head string, number int, checks []displaymodel.CheckBlock, want mergebot.Readiness, failing, exempt []string) {
	t.Helper()
	var result mergebot.IssueResults
	var decision mergebot.Readiness
	if checks == nil {
		result, decision = r.readinessAt(t, head, number)
	} else {
		var err error
		result, err = r.gate.resultsOfChecks(t.Context(), r.issue, head, r.repo, r.base, number, checks)
		if err != nil {
			t.Fatalf("classify checks at #%d's head %s: %v", number, head, err)
		}
		decision = botReadiness(r.issue, head, number, result)
	}
	requireMatrixReadiness(t, result, decision, want, failing, exempt)
}

func requireMatrixReadiness(t *testing.T, results mergebot.IssueResults, decision, want mergebot.Readiness, failing, exempt []string) {
	t.Helper()
	wantRead := want.Reason != mergebot.LeftOutFactNotRead
	if results.Read != wantRead || !slices.Equal(results.Failing, failing) || !slices.Equal(results.NoBranchNoResult, exempt) || decision != want {
		t.Fatalf("results=%+v readiness=%+v; want read=%t, failing=%v, interim exceptions=%v, readiness=%+v",
			results, decision, wantRead, failing, exempt, want)
	}
}

func requireMatrixCI(t *testing.T, check displaymodel.CheckBlock, ciCase, answer, reason string) {
	t.Helper()
	if check.CI == nil || check.CI.Case != ciCase || check.PassStands.Answer != answer || check.PassStands.Reason != reason {
		t.Fatalf("check %s has ci=%+v pass_stands=%+v; want CI case %q and answer %q for %q",
			check.BlockID, check.CI, check.PassStands, ciCase, answer, reason)
	}
}

func requireMatrixNoResult(t *testing.T, check displaymodel.CheckBlock) {
	t.Helper()
	if check.PassStands.Answer != model.PassStandsNo || check.PassStands.Reason != model.PassStandsReasonNoResult || len(check.Results) != 0 {
		t.Fatalf("raw route returned pass_stands=%+v results=%+v; want the unmasked no_result", check.PassStands, check.Results)
	}
}

func matrixReadLegacyCheck(t *testing.T, r gateRig, check displaymodel.CheckBlock, snapshot *ciSnapshotEvidence) displaymodel.CheckBlock {
	t.Helper()
	ctx := t.Context()
	checks := []displaymodel.CheckBlock{check}
	reader := newComparisonReader(ctx, r.served, ciOKTestHead)
	reader.gateHeads = &gateOpenHeads{repo: r.repo, number: 70}
	reader.learn(ctx, checks)
	answers, heads, err := r.served.deriveCIResults(ctx, reader, r.issue, checks, snapshot)
	if err != nil || heads != 1 || checks[0].CI == nil {
		t.Fatalf("read legacy ci-ok check: heads=%d ci=%+v error=%v; want one head with a CI answer", heads, checks[0].CI, err)
	}
	reader.headCI = answers
	reader.answer(ctx, &checks[0])
	return checks[0]
}

func requireMatrixAcceptance(t *testing.T, r gateRig, head string, number int, want bool) {
	t.Helper()
	results, decision := r.readinessAt(t, head, number)
	wantDecision := mergebot.Readiness{Reason: mergebot.LeftOutIssueAcceptanceNotPassed}
	if want {
		wantDecision = mergebot.Readiness{Ready: true}
	}
	if !results.Read || !results.AcceptanceRequired || results.AcceptancePassed != want || decision != wantDecision {
		t.Fatalf("#%d at %s: results=%+v readiness=%+v; want acceptance required, passed=%t and readiness=%+v",
			number, head, results, decision, want, wantDecision)
	}
}

func recordMatrixAssigneeAcceptance(t *testing.T, r gateRig, number int, head string) {
	t.Helper()
	if _, err := r.served.deps.Store.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, r.issue); err != nil {
		t.Fatalf("assign %s to Alice: %v", r.issue, err)
	}
	id := workflowstore.AcceptanceStepID(r.issue, r.repo, number, head)
	response := dispatchRequest(t, r.handler, http.MethodPut, "/api/v2/issues/"+r.issue+"/steps/"+id, map[string]any{
		"task": "assignee-acceptance", "step": 1, "kind": "step", "role": "acceptance", "generation": 1,
		"result": "passed", "ended_at": at(20), "repo": r.repo, "pull_request": number, "end_commit": head,
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("record assignee acceptance on #%d: HTTP %d, %s", number, response.Code, response.Body.String())
	}
}
