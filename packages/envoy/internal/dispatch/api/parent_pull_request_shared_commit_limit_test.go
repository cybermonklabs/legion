// A current pull request and a former parent head at the same commit share one answer.
package api

import (
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds checks that the fork's
// current #60 does not overwrite the answer from the parent's verified fallback at the same SHA.
func TestOneSubjectAnswersForBothRowsAtAFormerParentHeadTheForkNowHolds(t *testing.T) {
	t.Parallel()
	r := newParentFormerRig(t, false)
	id := r.fallbackOf(t, "pn", "written now")
	parentFormerPush(t, r.checkStatesRig, parentFormerParent, r.attributed)
	writeHead(t, r.database, parentFormerFork, 60, eachHeadH1, "open", r.issue)
	check := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "pn")
	if stands := check.PassStands; stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, id) {
		t.Errorf("the named read at %.7s answers %q with results %v, want yes on the fallback %s the parent's record verified",
			eachHeadH1, stands.Answer, stands.Results, id)
	}
}

const sharedCommitForkPull = 90

func newSharedCommitAbsenceRig(t *testing.T, listener bool) (*parentAbsenceRig, *githubtest.Counter) {
	t.Helper()
	var records *parentAbsenceRecords
	var settler settlerServerOptions
	if listener {
		records = &parentAbsenceRecords{}
		settler.ciRecords = records
	}
	checks := checkStatesBlock("unit", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI runs the unit job.")
	rig := newCheckStatesRigOf(t, checks, checkStatesRigOptions{}, settler, nil)
	github := githubtest.NewCounter(t, githubtest.Spec{Handle: parentAbsenceGitHub(rig).ServeHTTP})
	route, _, _, _ := newRegisteredTestServer(t, testServerOptions{
		store: rig.database, app: &auth.AppConfig{ClientID: "Iv1.route", PEM: fixtureAppPEM(t)}, githubAPIBase: github.URL(),
		stagedCI: listener, ciRecords: settler.ciRecords,
	})
	r := &parentAbsenceRig{
		parentMatrixRig: &parentMatrixRig{checkStatesRig: rig, route: route},
		records:         records,
	}
	r.seedParentHead(t, matrixShape{headRepo: matrixFork}, matrixHolder{issueRepo: matrixFork})
	if listener {
		r.records.set(parentAbsenceState(matrixParent))
	} else {
		r.ci.webhook(matrixParent, eachHeadH1, "lint", 911, "completed", "success", ciRunCompletedAt)
	}
	return r, github
}

func recordSharedCommitForkJob(r *parentAbsenceRig, status, conclusion string) {
	const runID = 922
	job := parentAbsenceRun(checkStatesJob, conclusion)
	job.CheckRunID, job.Status = runID, status
	if status == "in_progress" {
		job.CompletedAt, job.ObservedAt = "", ciRunStartedAt
	}
	if r.records == nil {
		r.ci.webhook(matrixFork, eachHeadH1, checkStatesJob, runID, status, conclusion, job.ObservedAt)
		return
	}
	record := parentAbsenceState(matrixFork, job)
	record.Number = strconv.Itoa(sharedCommitForkPull)
	record.SettledHash = record.Hash()
	r.records.set(record)
}

func writeSharedCommitFallback(t *testing.T, r *parentAbsenceRig) string {
	t.Helper()
	response := r.recordFallbackOf(t, "unit")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the pass verified by the sole parent record at %.7s: status=%d body=%s, want 201",
			eachHeadH1, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](t, response).Result.ID
}

func TestSharedCommitCIAbsenceChecksTheForksOwnRecord(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		for _, scenario := range []struct {
			name       string
			status     string
			conclusion string
			wantPass   bool
			wantWrite  int
		}{
			{"fork_failure", "completed", "failure", false, http.StatusConflict},
			{"fork_in_progress", "in_progress", "", false, http.StatusConflict},
			{"fork_record_missing", "", "", true, http.StatusCreated},
		} {
			t.Run(mode.name+"/"+scenario.name, func(t *testing.T) {
				t.Parallel()
				r, github := newSharedCommitAbsenceRig(t, mode.listener)
				writeSharedCommitFallback(t, r)
				writeHead(t, r.database, matrixFork, sharedCommitForkPull, eachHeadH1, "open", r.issue)
				if scenario.status != "" {
					recordSharedCommitForkJob(r, scenario.status, scenario.conclusion)
				}
				beforeProviderCalls := len(github.Requests())
				response := r.recordFallbackOf(t, "unit")
				if response.Code != scenario.wantWrite {
					t.Errorf("write a new pass at %.7s: status=%d body=%s, want %d",
						eachHeadH1, response.Code, response.Body.String(), scenario.wantWrite)
				} else if scenario.wantWrite == http.StatusConflict {
					if code, _ := refusalOf(t, response); code != "CHECK_PROVED_BY_CI" {
						t.Errorf("write a new pass at %.7s: refusal=%q, want CHECK_PROVED_BY_CI", eachHeadH1, code)
					}
				}
				named := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "unit").PassStands
				if (named.Answer == model.PassStandsYes) != scenario.wantPass {
					t.Errorf("named results at %.7s answer %+v, want yes=%t", eachHeadH1, named, scenario.wantPass)
				}
				ordinary := checkOf(t, readResults(t, r.route, r.issue), "unit").PassStands
				if (ordinary.Answer == model.PassStandsYes) != scenario.wantPass {
					t.Errorf("ordinary results for the issue answer %+v, want yes=%t", ordinary, scenario.wantPass)
				}
				for _, request := range github.Requests()[beforeProviderCalls:] {
					switch request.Path {
					case "/repos/" + matrixFork + "/installation",
						"/repos/" + matrixFork + "/commits/" + eachHeadH1 + "/check-runs":
						t.Errorf("the writer or results reads added a fork GitHub request: %s %s (query %q)",
							request.Method, request.Path, request.Query)
					}
				}
				r.settle(t)
				row, held := publishedRow(t, r.database, r.issue, matrixFork, eachHeadH1, "unit")
				if !held || (row.state == model.PassStandsYes) != scenario.wantPass {
					t.Errorf("settled state at %s@%.7s is %+v (held %t), want a row with yes=%t",
						matrixFork, eachHeadH1, row, held, scenario.wantPass)
				}
			})
		}
	}
}

func TestAForksCountedFailureDisqualifiesAFallbackAtAFormerParentHead(t *testing.T) {
	t.Parallel()
	for _, mode := range parentAbsenceModes {
		t.Run(mode.name, func(t *testing.T) {
			t.Parallel()
			r, _ := newSharedCommitAbsenceRig(t, mode.listener)
			id := writeSharedCommitFallback(t, r)
			parentFormerPush(t, r.checkStatesRig, matrixParent, "")
			writeHead(t, r.database, matrixFork, sharedCommitForkPull, eachHeadH1, "open", r.issue)
			recordSharedCommitForkJob(r, "completed", "failure")

			stands := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "unit").PassStands
			if stands.Answer == model.PassStandsYes || slices.Contains(stands.Results, id) {
				t.Errorf("named results at the parent's former head %.7s answer %+v, want the fork's failed run to disqualify fallback %s",
					eachHeadH1, stands, id)
			}
		})
	}
}

func TestAForksCountedFailureSupersedesAFallbackStoredUnderItsParent(t *testing.T) {
	t.Parallel()
	r, _ := newSharedCommitAbsenceRig(t, true)
	id := storedParentAbsence(t, r.checkStatesRig, "unit", eachHeadH1, matrixParent)
	before := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "unit").PassStands
	if before.Answer != model.PassStandsYes || !slices.Contains(before.Results, id) {
		t.Fatalf("before the fork's failure the named read answers %+v, want yes from parent-keyed fallback %s", before, id)
	}

	writeHead(t, r.database, matrixFork, sharedCommitForkPull, eachHeadH1, "open", r.issue)
	recordSharedCommitForkJob(r, "completed", "failure")
	r.settle(t)

	var state, reason, ciCase, ciResult string
	if err := r.database.Pool.QueryRow(t.Context(), `
		select state, reason, ci_case, coalesce(ci_result_id, '')
		from check_states where issue_key = $1 and repo = $2 and head_sha = $3 and check_block_id = 'unit'`,
		r.issue, matrixFork, eachHeadH1).Scan(&state, &reason, &ciCase, &ciResult); err != nil {
		t.Fatalf("read the settled check at %s@%.7s: %v", matrixFork, eachHeadH1, err)
	}
	if state != "no" || reason != "fail" || ciCase != "failure" || ciResult != "ci-run:922" {
		t.Errorf("the settler published %q/%q/%q from %q, want no/fail/failure from ci-run:922", state, reason, ciCase, ciResult)
	}

	r.records.mu.Lock()
	delete(r.records.states, parentAbsenceKey("acme", "widgets", strconv.Itoa(sharedCommitForkPull), eachHeadH1))
	r.records.mu.Unlock()

	var repo string
	var superseded int16
	var run int64
	if err := r.database.Pool.QueryRow(t.Context(), `
		select coalesce(commit_repo, ''), ci_superseded, ci_superseding_run_id
		from check_results where id = $1::uuid and ci_absent and commit_sha = $2`, id, eachHeadH1).
		Scan(&repo, &superseded, &run); err != nil {
		t.Fatalf("read the stored authority of fallback %s: %v", id, err)
	}
	if repo != matrixParent || superseded != int16(ciSupersededFailure) || run != 922 {
		t.Errorf("fallback %s is stored under %q with supersession %d from run %d, want %s with failure from run 922",
			id, repo, superseded, run, matrixParent)
	}
	after := checkOf(t, readResultsAt(t, r.route, r.issue, eachHeadH1), "unit").PassStands
	if after.Answer == model.PassStandsYes || slices.Contains(after.Results, id) {
		t.Errorf("after the fork's record is removed the named read answers %+v, want fallback %s to stay disqualified", after, id)
	}
}

func TestTheSettlerAsksAWholeReadOnlyForThePrimaryForkPullRequest(t *testing.T) {
	t.Parallel()
	const forkPull = 5
	records := &parentAbsenceRecords{}
	checks := checkStatesBlock("unit", ciCheckOrdinary+` ci_check="`+checkStatesJob+`"`, "CI runs the unit job.")
	rig := newCheckStatesRigOf(t, checks, checkStatesRigOptions{}, settlerServerOptions{ciRecords: records}, nil)
	r := &parentMatrixRig{checkStatesRig: rig}
	r.seedParentHead(t, matrixShape{headRepo: matrixFork, readVia: matrixFork}, matrixHolder{issueRepo: matrixFork, attributed: true})
	writeHead(t, r.database, matrixFork, forkPull, eachHeadH1, "open", r.issue)
	partial := parentAbsenceState(matrixFork)
	partial.Number = strconv.Itoa(forkPull)
	partial.RunsWhole, partial.SettledHash = false, ""
	records.set(partial)

	r.settle(t)
	for _, want := range []struct {
		repo   string
		number int
		sha    string
		asks   int64
	}{
		{matrixFork, forkPull, eachHeadH1, 1},
		{matrixParent, 70, "", 0},
	} {
		var sha string
		var asks int64
		if err := r.database.Pool.QueryRow(t.Context(), `
			select coalesce(ci_read_whole_sha, ''), ci_read_whole_asks
			from pull_request_heads where repo = $1 and number = $2`, want.repo, want.number).
			Scan(&sha, &asks); err != nil {
			t.Fatalf("read whole-read requests on %s#%d: %v", want.repo, want.number, err)
		}
		if sha != want.sha || asks != want.asks {
			t.Errorf("%s#%d holds a whole-read request for %q with %d asks, want %q and %d",
				want.repo, want.number, sha, asks, want.sha, want.asks)
		}
	}
}
