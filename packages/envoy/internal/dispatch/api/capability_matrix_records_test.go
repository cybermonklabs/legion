package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	matrixRecords         = "MXREC"
	matrixRecordsPrivate  = "MXRECP"
	matrixRecordsSourced  = "MXRECA"
	matrixRecordsUnlinked = "MXRECU"
)

const (
	matrixResults = iota + 1
	matrixSharedCheck
	matrixHandoffs
	matrixClosedHandoffs
	matrixLenses
	matrixPrivateCheckResults
	matrixCIChecks
	matrixApprovedParent
	matrixApprovedChecks
	matrixNewerApprovedChecks
	matrixCarryResults
)

func matrixRecord(number int) string {
	return fmt.Sprintf("%s-%d", matrixRecords, number)
}

const (
	matrixUnlinkedChecks = iota + 1
	matrixUnlinkedClosedChild
)

func matrixUnlinked(number int) string {
	return fmt.Sprintf("%s-%d", matrixRecordsUnlinked, number)
}

const (
	matrixFreshResult     = `select id::text from check_results where issue_key = 'MXREC-1' and verdict = 'pass'`
	matrixRetractedResult = `select id::text from check_results where issue_key = 'MXREC-1' and verdict = 'fail'`
	matrixRetractedReason = "Recorded at the wrong commit."
	matrixResultRecorder  = "ses_matrix_recorder"
)

const matrixPrivateResult = `select id::text from check_results where issue_key = 'MXRECP-1' and commit_sha = '1111111111111111111111111111111111111111'`

const matrixPrivateCheckResult = `select id::text from check_results where issue_key = 'MXREC-6'`

const matrixPrivateRecordingResult = `select id::text from check_results where issue_key = 'MXRECP-2' and verdict = 'pass'`
const matrixPrivateRecordingRetractedResult = `select id::text from check_results where issue_key = 'MXRECP-2' and verdict = 'fail'`

const (
	matrixAuthorLens  = "7265636f-7264-4000-8000-000000000011"
	matrixGoneLens    = "7265636f-7264-4000-8000-000000000012"
	matrixMissingLens = "7265636f-7264-4000-8000-000000000013"
)

var (
	matrixLensSpec      = "dispatch://" + matrixRecord(matrixLenses) + "/spec"
	matrixDeletedNotes  = "dispatch://" + matrixRecord(matrixLenses) + "/artifact/notes-md"
	matrixUnlinkedCheck = "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-k1@v1"
	matrixCarryCheck    = "dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md#b-k1@v1"
	matrixPrivateCarry  = "dispatch://" + matrixRecordsPrivate + "-1/artifact/verification-md#b-k1@v1"
)

const matrixRecordsAssignee = "matrix-records-assignee@example.com"
const matrixRecordsRestricted = "matrix-records-restricted@example.com"

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "records",
	private: matrixRecordsPrivate,
	public:  matrixRecords,
	options: func(t *testing.T) testServerOptions {
		return matrixRecordsServers(t, nil)
	},
	fill:  fillCapabilityMatrixRecords,
	cases: capabilityMatrixRecordsCases,
})

func TestCapabilityMatrixRecords(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "records")
	t.Run("deploy-recorder", func(t *testing.T) {
		t.Parallel()
		options, github := resultsGitHubCountedOptions(t, map[string]bool{"acme/matrix-deploys": true},
			map[string]bool{headCommit: true}, "main", func(string, string) (int, string) { return http.StatusOK, "ahead" })
		options.deployRecorderRows = mustDeployRecorderRows(t,
			deploysTokenService+"="+deploysTokenSession+"=acme/matrix-deploys=worker")
		family := capabilityMatrixFamilies["records"]
		family.options = func(*testing.T) testServerOptions { return options }
		rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), family, "browser")
		rig.class = deployCapabilityCaller(t, rig.capabilityRig)
		for _, each := range capabilityMatrixDeployRecorderCases {
			t.Run(each.state, func(t *testing.T) {
				beforeAdviceRows := countRows(t, rig.check.database, `select count(*) from deploys`)
				beforeRows := countRows(t, rig.call.database, `select count(*) from deploys`)
				beforeGitHub := len(github.Requests())
				rig.run(t, each)
				if rows := countRows(t, rig.check.database, `select count(*) from deploys`); rows != beforeAdviceRows {
					t.Errorf("capability advice left %d deploy rows, want %d", rows, beforeAdviceRows)
				}
				requests := github.Requests()[beforeGitHub:]
				if each.want(rig.class).verdict == "denied" {
					if rows := countRows(t, rig.call.database, `select count(*) from deploys`); rows != beforeRows {
						t.Errorf("the refused recorder left %d deploy rows, want %d", rows, beforeRows)
					}
					if len(requests) != 0 {
						t.Errorf("the refused recorder made GitHub requests: %+v", requests)
					}
					return
				}
				if rows := countRows(t, rig.call.database, `select count(*) from deploys`); rows != beforeRows+1 {
					t.Errorf("the granted recorder left %d deploy rows, want %d", rows, beforeRows+1)
				}
				commitReads := 0
				for _, request := range requests {
					if request.Method == http.MethodGet && request.Path == "/repos/acme/matrix-deploys/commits/"+headCommit {
						commitReads++
					}
				}
				if commitReads != 1 {
					t.Errorf("the granted recorder made %d commit lookups, want one; requests = %+v", commitReads, requests)
				}
			})
		}
	})
	t.Run("github", func(t *testing.T) {
		t.Parallel()
		var calls atomic.Int64
		family := capabilityMatrixFamilies["records"]
		family.options = func(t *testing.T) testServerOptions {
			return matrixRecordsServers(t, &calls)
		}
		rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), family, "browser")
		for _, class := range rig.classes {
			for _, each := range capabilityMatrixRecordsCases {
				if each.tool != "dispatch_deploy" && (each.tool != "dispatch_result" || each.targets["issue"] == "") {
					continue
				}
				before := calls.Load()
				if answered := rig.send(t, class, capabilityRequest(class, each.tool, each.targets, each.policy), nil); answered.response.Code != http.StatusOK {
					t.Errorf("%s on %s as %s: the check answered %d %s, want 200", each.tool, each.state, class.name, answered.response.Code, answered.response.Body)
				}
				if made := calls.Load() - before; made != 0 {
					t.Errorf("%s on %s as %s: the check made %d requests of GitHub, want none", each.tool, each.state, class.name, made)
				}
			}
		}
	})
}

func TestCapabilityResultCIAbsenceStoredState(t *testing.T) {
	const repo = "acme/matrix-records"
	issue := matrixRecord(matrixCIChecks)
	targets := map[string]string{"issue": issue}
	check := "dispatch://" + issue + "/artifact/verification-md#b-scoped@v1"
	fixture := capabilityMatrixFixture(t)
	policy := func(commit string) map[string]any {
		return map[string]any{"check": check, "verdict": "fail", "commit": commit}
	}
	pair := func(t *testing.T, rig capabilityMatrixRig, input map[string]any, want matrixWant, status int, staged bool, beforeCall func()) {
		t.Helper()
		response, statements := rig.tracedSend(t, rig.class, capabilityRequest(rig.class, "dispatch_result", targets, input))
		requireTaken(t, "check the CI result capability", response, http.StatusOK)
		if staged {
			readMode := false
			for _, statement := range statements {
				if strings.Contains(normalizedStatement(statement.sql), "from ci_lane_serving") {
					readMode = true
				}
			}
			if !readMode {
				t.Error("the staged capability read no stored CI serving mode")
			}
		}
		answer := decodeBody[capabilityAnswerForTest](t, response)
		step := oneStep(t, "the CI result capability", answer)
		if answer.Command != "dispatch_result" || answer.Decision != want.verdict || len(answer.Gaps) != 0 ||
			step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/results" ||
			step.Path != "/api/v2/issues/"+issue+"/results" || step.Verdict != want.verdict ||
			step.Reason != want.reason || step.Code != want.code || step.Input != "" || !strings.Contains(step.Message, want.message) {
			t.Errorf("the CI result capability answered %+v, want %s on POST /api/v2/issues/%s/results", answer, want, issue)
		}
		if want.verdict == "at-call" && step.Message == "" {
			t.Error("the at-call CI result capability named no rule")
		}
		if beforeCall != nil {
			beforeCall()
		}
		call := rig.makeCall(t, rig.class, "dispatch_result", callArguments(targets, input), nil)
		code := ""
		if status >= http.StatusBadRequest {
			code = want.code
		}
		if call.status != status || call.code != code {
			t.Fatalf("the paired CI result call answered %d %s, want %d %s", call.status, call.body, status, code)
		}
		requireStepAsCall(t, "the CI result capability", step, call, want)
	}
	requireStored := func(t *testing.T, twin *brokerTokenRig, commit string, want int) {
		t.Helper()
		var total, absent int
		err := twin.database.Pool.QueryRow(t.Context(), `select count(*),
			count(*) filter (where ci_absent and commit_repo = $3)
			from check_results where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`,
			issue, commit, repo).Scan(&total, &absent)
		if err != nil || total != want || absent != want {
			t.Fatalf("stored %d results, %d with verified absence in %s at %s (%v), want %d of each",
				total, absent, repo, commit, err, want)
		}
	}
	for _, reader := range []struct {
		name   string
		staged bool
	}{
		{name: "default"},
		{name: "store-value"},
		{name: "store-pointer"},
		{name: "staged-event", staged: true},
	} {
		t.Run(reader.name, func(t *testing.T) {
			family := capabilityMatrixFamilies["records"]
			family.options = func(t *testing.T) testServerOptions {
				options := matrixRecordsServers(t, nil)
				options.stagedCI = reader.staged
				return options
			}
			rig := newCapabilityMatrixRig(t, fixture, family, "browser")
			twins := []*brokerTokenRig{rig.check, rig.call}
			var records []*ciRecordRig
			for _, twin := range twins {
				ci := newCIRecordRig(t)
				ci.attach(twin.database.Pool)
				records = append(records, ci)
				switch reader.name {
				case "store-value":
					twin.served.deps.CIEvidence = cievents.StoreReader{Queryer: twin.database.Pool}
				case "store-pointer":
					twin.served.deps.CIEvidence = &cievents.StoreReader{Queryer: twin.database.Pool}
				}
				if reader.staged {
					cieventstest.ServeForTest(t, twin.database.Pool)
				}
			}
			t.Run("missing-evidence", func(t *testing.T) {
				pair(t, rig, policy(newHeadCommit), wantDenied("CHECK_PROVED_BY_CI"), http.StatusConflict, reader.staged, nil)
				requireStored(t, rig.check, newHeadCommit, 0)
				requireStored(t, rig.call, newHeadCommit, 0)
			})
			for index, twin := range twins {
				writeHeadOf(t, twin.database, repo, 713, issue, prEventOf("opened", headCommit, 0))
				records[index].w().Head(cieventstest.Run{Repo: repo, SHA: headCommit, Name: ciCheckRun, ID: 31, SuiteID: 301,
					Conclusion: "failure", StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)})
			}
			t.Run("counted-evidence", func(t *testing.T) {
				pair(t, rig, policy(headCommit), wantDenied("CHECK_PROVED_BY_CI"), http.StatusConflict, reader.staged, nil)
				requireStored(t, rig.check, headCommit, 0)
				requireStored(t, rig.call, headCommit, 0)
			})
			for _, ci := range records {
				ci.w().Head(cieventstest.Run{Repo: repo, SHA: newHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
					Conclusion: "success", StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)})
			}
			t.Run("later-negative-control-rule", func(t *testing.T) {
				input := policy(newHeadCommit)
				input["verdict"] = "pass"
				pair(t, rig, input, wantDenied("NEGATIVE_CONTROL_REQUIRED"), http.StatusBadRequest, reader.staged, nil)
				requireStored(t, rig.check, newHeadCommit, 0)
				requireStored(t, rig.call, newHeadCommit, 0)
			})
			t.Run("settled-absence", func(t *testing.T) {
				pair(t, rig, policy(newHeadCommit), wantAllowed(), http.StatusCreated, reader.staged, nil)
				requireStored(t, rig.check, newHeadCommit, 0)
				requireStored(t, rig.call, newHeadCommit, 1)
			})
			requireTaken(t, "record the check twin's prior absent-job result",
				rig.check.serve(rig.class.request(t, http.MethodPost, "/api/v2/issues/"+issue+"/results", policy(newHeadCommit))), http.StatusCreated)
			for _, twin := range twins {
				requireStored(t, twin, newHeadCommit, 1)
				seedExec(t, twin.database, "the prior fallback's stored CI supersession", `update check_results
					set ci_superseded = 2, ci_superseding_run_id = 99
					where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2 and ci_absent and commit_repo = $3`,
					issue, newHeadCommit, repo)
			}
			t.Run("stored-supersession", func(t *testing.T) {
				pair(t, rig, policy(newHeadCommit), wantDenied("CHECK_PROVED_BY_CI"), http.StatusConflict, reader.staged, nil)
				for _, twin := range twins {
					requireStored(t, twin, newHeadCommit, 1)
					var superseded int16
					var run int64
					err := twin.database.Pool.QueryRow(t.Context(), `select ci_superseded, ci_superseding_run_id
						from check_results where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`,
						issue, newHeadCommit).Scan(&superseded, &run)
					if err != nil || superseded != 2 || run != 99 {
						t.Errorf("the stored supersession is %d by run %d (%v), want 2 by run 99", superseded, run, err)
					}
				}
			})
		})
	}
	for _, rule := range []struct {
		name, job, conclusion, block, mapRepo  string
		app                                    int64
		renamed, exact, incomplete, superseded bool
		status                                 int
	}{
		{name: "configured-skipped-job", job: ciCheckRun, conclusion: "skipped", app: 4242, status: http.StatusCreated},
		{name: "renamed-configured-skipped-job", job: "renamed", conclusion: "skipped", app: 4242, renamed: true, status: http.StatusCreated},
		{name: "renamed-counted-job", job: "renamed", conclusion: "failure", app: 4242, renamed: true, status: http.StatusConflict},
		{name: "renamed-wrong-app-skip", job: "renamed", conclusion: "skipped", app: 57789, renamed: true, status: http.StatusConflict},
		{name: "renamed-wrong-app-success", job: "renamed", conclusion: "success", app: 57789, renamed: true, status: http.StatusConflict},
		{name: "another-repositorys-app-map", job: ciCheckRun, conclusion: "skipped", app: 4242, mapRepo: "acme/matrix-other", status: http.StatusConflict},
		{name: "exact-skip-before-mapped-failure", job: "renamed", conclusion: "failure", app: 4242, renamed: true, exact: true, status: http.StatusCreated},
		{name: "incomplete-absence-record", job: ciCheckRun, conclusion: "skipped", app: 4242, incomplete: true, status: http.StatusConflict},
		{name: "whole-suite-counted-and-superseded", job: "ci", conclusion: "failure", block: "whole", superseded: true, status: http.StatusCreated},
	} {
		t.Run("event-selection/"+rule.name, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, fixture, capabilityMatrixFamilies["records"], "browser")
			block := rule.block
			if block == "" {
				block = "scoped"
			}
			input := policy(newHeadCommit)
			input["check"] = "dispatch://" + issue + "/artifact/verification-md#b-" + block + "@v1"
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				mapRepo := rule.mapRepo
				if mapRepo == "" {
					mapRepo = repo
				}
				entries := map[string][]string{}
				if rule.renamed {
					entries[ciCheckRun] = []string{rule.job}
				}
				storeCIChecksMap(t, twin.database, mapRepo, ciMapCommit, nil, map[string]int64{rule.job: 4242}, entries)
				ci := newCIRecordRig(t)
				ci.attach(twin.database.Pool)
				lint := cieventstest.Run{Repo: repo, SHA: newHeadCommit, Name: "lint", ID: 41, SuiteID: 401,
					Conclusion: "success", StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)}
				job := cieventstest.Run{Repo: repo, SHA: newHeadCommit, Name: rule.job, ID: 42, SuiteID: 402, AppID: rule.app,
					Conclusion: rule.conclusion, StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)}
				switch {
				case rule.incomplete:
					ci.w().Head(lint)
					ci.w().Runs(job)
				case rule.exact:
					ci.w().Head(lint, job, cieventstest.Run{Repo: repo, SHA: newHeadCommit, Name: ciCheckRun, ID: 43, SuiteID: 403,
						Conclusion: "skipped", StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)})
				default:
					ci.w().Head(lint, job)
				}
				if rule.superseded {
					recordResultAsSession(t, twin.handler, issue, matrixResultRecorder, resultBody(block, "fail", newHeadCommit, nil))
					seedExec(t, twin.database, "the whole-suite fallback's stored supersession", `update check_results
						set ci_superseded = 2, ci_superseding_run_id = 99
						where issue_key = $1 and check_block_id = $2 and commit_sha = $3`, issue, block, newHeadCommit)
				}
			}
			want := wantDenied("CHECK_PROVED_BY_CI")
			stored := int64(0)
			if rule.status == http.StatusCreated {
				want = wantAllowed()
				stored = 1
			}
			pair(t, rig, input, want, rule.status, false, nil)
			prior := int64(0)
			if rule.superseded {
				prior = 1
			}
			for index, twin := range []*brokerTokenRig{rig.check, rig.call} {
				expected := prior
				if index == 1 {
					expected += stored
				}
				if got := countRows(t, twin.database, `select count(*) from check_results
					where issue_key = $1 and check_block_id = $2 and commit_sha = $3 and ci_absent and commit_repo = $4`,
					issue, block, newHeadCommit, repo); got != expected {
					t.Errorf("the result twin %d stored %d absent-job results, want %d", index, got, expected)
				}
			}
		})
	}
	t.Run("custom-reader", func(t *testing.T) {
		rig := newCapabilityMatrixRig(t, fixture, capabilityMatrixFamilies["records"], "browser")
		var readers []*countingCIReader
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			ci := newCIRecordRig(t)
			ci.attach(twin.database.Pool)
			ci.w().Head(cieventstest.Run{Repo: repo, SHA: newHeadCommit, Name: "lint", ID: 32, SuiteID: 302,
				Conclusion: "success", StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)})
			reads := &countingCIReader{reader: cievents.StoreReader{Queryer: twin.database.Pool}}
			readers = append(readers, reads)
			twin.served.deps.CIEvidence = reads
		}
		pair(t, rig, policy(newHeadCommit), wantRuleAtCall("CHECK_PROVED_BY_CI"), http.StatusCreated, false, func() {
			for _, reads := range readers {
				if got := reads.reads.Load(); got != 0 {
					t.Fatalf("the capability invoked the custom CI reader %d times, want none", got)
				}
			}
		})
		if readers[0].reads.Load() != 0 || readers[1].reads.Load() == 0 {
			t.Fatalf("custom CI reads: check=%d call=%d, want none for the capability and a configured read for the write",
				readers[0].reads.Load(), readers[1].reads.Load())
		}
		requireStored(t, rig.check, newHeadCommit, 0)
		requireStored(t, rig.call, newHeadCommit, 1)
	})
	t.Run("listener-record", func(t *testing.T) {
		var reads atomic.Int64
		listener := &listenerBridgeFixture{repository: repo, commit: headCommit, beforeRead: func(context.Context) {
			reads.Add(1)
		}}
		state := cistore.State{Owner: "acme", Repo: "matrix-records", Number: "70", SHA: headCommit, RunsWhole: true}
		state.SettledHash = state.Hash()
		listener.set(state, true, nil)
		family := capabilityMatrixFamilies["records"]
		family.options = func(t *testing.T) testServerOptions {
			options := matrixRecordsServers(t, nil)
			options.stagedCI, options.ciRecords = true, listener
			return options
		}
		rig := newCapabilityMatrixRig(t, fixture, family, "browser")
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			writeHeadOf(t, twin.database, repo, 70, issue, prEventOf("opened", headCommit, 0))
			ci := newCIRecordRig(t)
			ci.attach(twin.database.Pool)
			ci.w().Head(cieventstest.Run{Repo: repo, SHA: headCommit, Name: ciCheckRun, ID: 31, SuiteID: 301,
				Conclusion: "failure", StartedAt: ciTime(t, ciRunStartedAt), CompletedAt: ciTime(t, ciRunCompletedAt)})
			if err := cievents.SetServing(t.Context(), twin.database.Pool, 1, false); err != nil {
				t.Fatalf("select listener CI serving: %v", err)
			}
		}
		pair(t, rig, policy(headCommit), wantRuleAtCall("CHECK_PROVED_BY_CI"), http.StatusCreated, true, func() {
			if got := reads.Load(); got != 0 {
				t.Fatalf("the capability invoked the listener %d times, want none", got)
			}
		})
		if reads.Load() == 0 {
			t.Fatal("the real write invoked no configured listener")
		}
		requireStored(t, rig.check, headCommit, 0)
		requireStored(t, rig.call, headCommit, 1)
		for _, rule := range []struct {
			name, job, conclusion, block string
			app                          string
			renamed, unsettled           bool
			status                       int
		}{
			{name: "configured-skipped-job", job: ciCheckRun, conclusion: "skipped", app: "4242", status: http.StatusCreated},
			{name: "renamed-configured-skipped-job", job: "renamed", conclusion: "skipped", app: "4242", renamed: true, status: http.StatusCreated},
			{name: "renamed-counted-job", job: "renamed", conclusion: "failure", app: "4242", renamed: true, status: http.StatusConflict},
			{name: "renamed-wrong-app-skip", job: "renamed", conclusion: "skipped", app: "57789", renamed: true, status: http.StatusConflict},
			{name: "unsettled-record", job: "lint", conclusion: "success", app: "15368", unsettled: true, status: http.StatusConflict},
			{name: "whole-suite-counted-job", job: "ci", conclusion: "failure", block: "whole", app: "15368", status: http.StatusCreated},
		} {
			t.Run(rule.name, func(t *testing.T) {
				block := rule.block
				if block == "" {
					block = "scoped"
				}
				input := policy(headCommit)
				input["check"] = "dispatch://" + issue + "/artifact/verification-md#b-" + block + "@v1"
				entries := map[string][]string{}
				if rule.renamed {
					entries[ciCheckRun] = []string{rule.job}
				}
				for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
					storeCIChecksMap(t, twin.database, repo, ciMapCommit, nil, map[string]int64{rule.job: 4242}, entries)
				}
				state := cistore.State{Owner: "acme", Repo: "matrix-records", Number: "70", SHA: headCommit, RunsWhole: true}
				if rule.job != "" {
					state.Checks = map[string]cistore.Check{rule.job: {
						Name: rule.job, CheckRunID: 51, SuiteID: "100", AppID: rule.app, Status: "completed",
						Conclusion: rule.conclusion, StartedAt: ciRunStartedAt, CompletedAt: ciRunCompletedAt, ObservedAt: ciRunCompletedAt,
					}}
					state.SuiteFacts = bridgeSuiteFacts()
				}
				if !rule.unsettled {
					state.SettledHash = state.Hash()
				}
				listener.set(state, true, nil)
				before := reads.Load()
				pair(t, rig, input, wantRuleAtCall("CHECK_PROVED_BY_CI"), rule.status, true, func() {
					if got := reads.Load(); got != before {
						t.Fatalf("the capability invoked the listener %d times, want none", got-before)
					}
				})
			})
		}
	})
	t.Run("without-listener-record", func(t *testing.T) {
		family := capabilityMatrixFamilies["records"]
		family.options = func(t *testing.T) testServerOptions {
			options := matrixRecordsServers(t, nil)
			options.stagedCI = true
			return options
		}
		rig := newCapabilityMatrixRig(t, fixture, family, "browser")
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			twin.served.deps.CIRecords = nil
			ci := newCIRecordRig(t)
			ci.attach(twin.database.Pool)
			if err := cievents.SetServing(t.Context(), twin.database.Pool, 1, false); err != nil {
				t.Fatalf("select listener CI serving without a bucket: %v", err)
			}
		}
		row := capabilityMatrixCase{
			tool: "dispatch_result", state: "a-pinned-ci-check-with-no-listener-bucket", route: "POST /api/v2/issues/{key}/results", traced: true,
			targets: targets, policy: policy(newHeadCommit),
			want: matrixRecordsWant(matrixWant{verdict: "denied", code: "CHECK_PROVED_BY_CI",
				message: "Dispatch runs with no CI bucket, so it holds no verified listener record"}),
		}
		pair(t, rig, row.policy, matrixWantOf(row, rig.class), http.StatusConflict, true, nil)
		requireStored(t, rig.check, newHeadCommit, 0)
		requireStored(t, rig.call, newHeadCommit, 0)
	})
}

func TestCapabilityResultCIReadFailureKeepsItsMappedRefusal(t *testing.T) {
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["records"], "browser")
	issue := matrixRecord(matrixCIChecks)
	targets := map[string]string{"issue": issue}
	policy := map[string]any{
		"check": "dispatch://" + issue + "/artifact/verification-md#b-scoped@v1", "verdict": "fail", "commit": newHeadCommit,
	}
	rig.check.served.deps.Store = storetest.Reopened(t, rig.check.database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["lock_timeout"] = "200ms"
		config.ConnConfig.Tracer = capabilityTracer{}
	})
	holder, err := rig.check.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the CI record's lock holder: %v", err)
	}
	defer func() { _ = holder.Rollback(t.Context()) }()
	if _, err := holder.Exec(t.Context(), `lock table ci_check_runs in access exclusive mode`); err != nil {
		t.Fatalf("hold the CI record against reads: %v", err)
	}

	trace := &capabilityTrace{}
	request := rig.class.request(t, http.MethodPost, capabilityChecksPath, capabilityRequest(rig.class, "dispatch_result", targets, policy))
	response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
	requireTaken(t, "check a result whose CI record read fails", response, http.StatusOK)
	answer := decodeBody[capabilityAnswerForTest](t, response)
	step := oneStep(t, "the failed CI record read", answer)
	if answer.Decision != "denied" || len(answer.Gaps) != 0 || step.Verdict != "denied" ||
		step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/results" ||
		step.Path != "/api/v2/issues/"+issue+"/results" || step.Code != "CHECK_PROVED_BY_CI" ||
		step.Reason != "" || step.Input != "" || !strings.Contains(step.Message, "lock timeout") {
		t.Errorf("the failed CI record read answered %+v, want denied CHECK_PROVED_BY_CI naming the lock timeout", answer)
	}
	statements := trace.read()
	begun := checkBegins(statements)
	if begun < 0 {
		t.Fatalf("the failed CI record check began no transaction: %+v", statements)
	}
	if begin := statements[begun]; normalizedStatement(begin.sql) != "begin isolation level repeatable read read only" ||
		begin.before != 'I' || begin.after != 'T' {
		t.Errorf("the failed CI record check began %+v, want a healthy read-only repeatable-read transaction", begin)
	}
	failed := -1
	for i, statement := range statements {
		if strings.Contains(normalizedStatement(statement.sql), "from ci_check_runs") {
			if statement.before != 'T' || statement.after != 'E' {
				t.Errorf("the blocked CI record read ran %+v, want transaction status T -> E", statement)
			}
			failed = i
			break
		}
	}
	if failed < 0 {
		t.Fatalf("the capability made no CI record read: %+v", statements)
	}
	if after := statements[failed+1:]; len(after) != 1 || normalizedStatement(after[0].sql) != "rollback" ||
		after[0].before != 'E' || after[0].after != 'I' {
		t.Errorf("after its failed CI record read the capability ran %+v, want only rollback from E -> I", after)
	}

	call := rig.check.serve(rig.class.request(t, http.MethodPost, "/api/v2/issues/"+issue+"/results", policy))
	requireTaken(t, "record a result whose CI record read fails", call, http.StatusConflict)
	refusal := decodeBody[refusalAnswer](t, call)
	if refusal.Code != "CHECK_PROVED_BY_CI" || !strings.Contains(refusal.Error, "lock timeout") || step.Message != refusal.Error {
		t.Errorf("the real result call answered %s, want the capability's CHECK_PROVED_BY_CI refusal %q", call.Body, step.Message)
	}
	if stored := countRows(t, rig.check.database, `select count(*) from check_results
		where issue_key = $1 and check_block_id = 'scoped' and commit_sha = $2`, issue, newHeadCommit); stored != 0 {
		t.Errorf("the failed CI record read stored %d results, want none", stored)
	}
}

func TestResultCheckMappedRefusalsRespectTheOriginalViewer(t *testing.T) {
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["records"], "project-scoped-unseen")
	rig, caller := matrix.capabilityRig, matrix.class
	browser := rig.class(t, "browser")
	parent, child := matrixRecordsPrivate+"-1", matrixUnlinked(matrixUnlinkedChecks)
	var order []string
	if err := rig.check.database.Pool.QueryRow(t.Context(), `select array_agg(key order by key) from issues where key = any($1)`,
		[]string{parent, child}).Scan(&order); err != nil || len(order) != 2 || order[0] != parent {
		t.Fatalf("the check candidates sort as %v (%v), want the private parent %s first", order, err, parent)
	}
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		seedExec(t, twin.database, "the public child's private parent", `update issues set parent_key = $2 where key = $1`, child, parent)
		seedExec(t, twin.database, "the Verification approval gates", `update projects set gated_steps = $2 where key = any($1)`,
			[]string{matrixRecordsPrivate, matrixRecordsUnlinked}, []string{model.GatedStepCriteria})
		for _, key := range []string{parent, child} {
			var artifact string
			if err := twin.database.Pool.QueryRow(t.Context(), `select a.id::text from artifacts a
				join document_blocks b on b.artifact_id = a.id and b.block_id = 'k1' and b.type = 'check'
				where a.issue_key = $1 and a.slug = 'verification-md'`, key).Scan(&artifact); err != nil {
				t.Fatalf("read %s's indexed check document: %v", key, err)
			}
			requireTaken(t, "approve "+key+"'s Verification", twin.serve(browser.request(t, http.MethodPost,
				"/api/v1/artifacts/"+artifact+"/reviews", map[string]any{"state": "approved"})), http.StatusCreated)
		}
	}
	for _, schemas := range []struct {
		name          string
		parent, child int
		hidden        bool
	}{
		{name: "different newer schemas", parent: pmdoc.SchemaVersion() + 2, child: pmdoc.SchemaVersion() + 1, hidden: true},
		{name: "identical newer schemas", parent: pmdoc.SchemaVersion() + 1, child: pmdoc.SchemaVersion() + 1},
	} {
		t.Run(schemas.name, func(t *testing.T) {
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				for _, declaration := range []struct {
					issue   string
					version int
				}{{parent, schemas.parent}, {child, schemas.child}} {
					seedExec(t, twin.database, "the approved schema declaration of "+declaration.issue, `
						insert into artifact_version_forms (version_id, schema_version)
						select v.id, $2::integer from artifact_versions v join artifacts a on a.id = v.artifact_id
						where a.issue_key = $1 and a.slug = 'verification-md'
						  and v.number = (select max(number) from artifact_versions where artifact_id = a.id)
						on conflict (version_id) do update set schema_version = excluded.schema_version`, declaration.issue, declaration.version)
				}
			}
			for _, route := range []struct {
				name, pattern string
				policy        map[string]any
			}{
				{name: "ordinary", pattern: "/api/v2/issues/{key}/results",
					policy: map[string]any{"check": "k1", "verdict": "fail", "commit": newHeadCommit}},
				{name: "carry", pattern: "/api/v2/issues/{key}/result-carries",
					policy: map[string]any{"check": "k1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason}},
			} {
				t.Run(route.name, func(t *testing.T) {
					targets := map[string]string{"issue": child}
					answer := rig.tracedAsk(t, caller, "dispatch_result", targets, route.policy)
					step := oneStep(t, route.name, answer)
					call := rig.makeCall(t, caller, "dispatch_result", callArguments(targets, route.policy), nil)
					var refusal refusalAnswer
					if err := json.Unmarshal([]byte(call.body), &refusal); err != nil {
						t.Fatalf("read the paired call's refusal: %v", err)
					}
					if call.status != http.StatusConflict || call.code != "DOC_NEWER_CONTENT" ||
						!strings.Contains(refusal.Error, fmt.Sprintf("the version declares schema version %d,", schemas.parent)) ||
						!strings.Contains(refusal.Error, fmt.Sprintf("this build reads schema version %d and below", pmdoc.SchemaVersion())) {
						t.Fatalf("the paired call answered %d %s, want 409 DOC_NEWER_CONTENT for the private parent's schema %d",
							call.status, call.body, schemas.parent)
					}
					if schemas.hidden {
						requireUnreadableStep(t, route.name, answer, http.MethodPost, route.pattern)
					} else if answer.Decision != "denied" || len(answer.Gaps) != 0 ||
						step.Method != http.MethodPost || step.Route != route.pattern ||
						step.Path != strings.ReplaceAll(route.pattern, "{key}", child) ||
						step.Verdict != "denied" || step.Code != refusal.Code || step.Message != refusal.Error {
						t.Errorf("the check answered %+v, want the paired call's identical refusal %d %s", answer, call.status, call.body)
					}
				})
			}
		})
	}
}

func matrixRecordsServers(t *testing.T, calls *atomic.Int64) testServerOptions {
	t.Helper()
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if calls != nil {
			calls.Add(1)
		}
		http.NotFound(w, r)
	}})
	return testServerOptions{app: &auth.AppConfig{ClientID: "Iv1.matrix-records", PEM: fixtureAppPEM(t)}, githubAPIBase: github}
}

func fillCapabilityMatrixRecords(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixRecords, matrixRecordsPrivate, matrixRecordsSourced, matrixRecordsUnlinked} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	parent := createdIssue(t, "file the private parent", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixRecordsPrivate, "title": "A private parent whose check k1 a child shares", "force": true,
	}))
	for number, issue := range []map[string]any{
		matrixResults:             {"title": "An issue whose results the matrix retracts"},
		matrixSharedCheck:         {"title": "A child whose check k1 its private parent shares", "parent": parent.Key},
		matrixHandoffs:            {"title": "An issue the matrix writes handoffs on"},
		matrixClosedHandoffs:      {"title": "A closed issue the matrix writes a handoff on"},
		matrixLenses:              {"title": "An issue the matrix invokes lenses on", "spec": "An opening paragraph.\n"},
		matrixPrivateCheckResults: {"title": "A child of the private parent that holds no check of its own", "parent": parent.Key},
		matrixCIChecks:            {"title": "An issue whose check c1 CI proves"},
		matrixApprovedParent:      {"title": "A parent whose child's Verification a person approved"},
		matrixApprovedChecks:      {"title": "A child whose approved Verification holds the check c1 CI proves", "parent": matrixRecord(matrixApprovedParent)},
		matrixNewerApprovedChecks: {"title": "A child whose approved Verification version a newer build wrote", "parent": matrixRecord(matrixApprovedParent)},
		matrixCarryResults:        {"title": "An issue whose standing pass the matrix carries"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixRecords, true
		if created := createdIssue(t, "file "+matrixRecord(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixRecord(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixRecord(number))
		}
	}
	for _, key := range []string{matrixRecord(matrixResults), matrixRecord(matrixSharedCheck), matrixRecord(matrixCarryResults), parent.Key} {
		checks := twoChecks
		if key == matrixRecord(matrixCarryResults) {
			checks += "\n:::check{#blank-control}\nThe guard refuses a missing proof.\n:::\n"
		}
		uploadDocument(t, fill.handler, "/api/v1/issues/"+key, "verification.md", checks)
	}
	uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixCIChecks), "verification.md", ciCheckBlock("c1", ciCheckKept)+"\n"+
		ciCheckBlock("scoped", ciCheckKept+` ci_repo="acme/matrix-records"`)+"\n"+
		ciCheckBlock("whole", `negative_control="`+ciCheckNegativeControl+`" ci_check="ci" ci_repo="acme/matrix-records"`)+"\n"+twoChecks+
		"\n:::check{#production when=\"after_merge\" subject=\"production\"}\nProduction answers.\n:::\n"+
		"\n:::check{#graph when=\"after_merge\" subject=\"graph\"}\nThe graph answers.\n:::\n")
	approved := uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixApprovedChecks), "verification.md", ciCheckBlock("c1", ciCheckKept)+"\n"+twoChecks)
	reviewDocument(t, fill.handler, approved.Artifact.ID, "alice", "approved", "")
	newer := uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixNewerApprovedChecks), "verification.md", twoChecks)
	reviewDocument(t, fill.handler, newer.Artifact.ID, "alice", "approved", "")
	for number, issue := range []map[string]any{
		matrixUnlinkedChecks:      {"title": "An issue of a project that names no repository, whose checks the matrix records on"},
		matrixUnlinkedClosedChild: {"title": "A closed child that records results on its parent's checks", "parent": matrixUnlinked(matrixUnlinkedChecks)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixRecordsUnlinked, true
		if created := createdIssue(t, "file "+matrixUnlinked(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUnlinked(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUnlinked(number))
		}
	}
	uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixUnlinked(matrixUnlinkedChecks), "verification.md", twoChecks+
		"\n:::check{#after when=\"after_merge\"}\nThe merged service answers.\n:::\n"+
		"\n:::check{#trunk when=\"default_branch\"}\nThe default branch answers.\n:::\n"+
		"\n:::check{#blank-control}\nThe guard refuses a missing proof.\n:::\n")
	requireTaken(t, "close "+matrixUnlinked(matrixUnlinkedClosedChild), fill.asPerson(t, http.MethodPatch,
		"/api/v1/issues/"+matrixUnlinked(matrixUnlinkedClosedChild), map[string]any{"status": "done"}), http.StatusOK)
	privateChild := createdIssue(t, "file a private child of a public check", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixRecordsPrivate, "title": "A private issue whose check belongs to a public project", "parent": matrixRecord(matrixResults), "force": true,
	}))
	recordResultAsSession(t, fill.handler, privateChild.Key, matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	privateRetracted := recordResultAsSession(t, fill.handler, privateChild.Key, matrixResultRecorder, resultBody("k1", "fail", headCommit, nil))
	requireTaken(t, "retract a private result of a public check", fill.asPerson(t, http.MethodPut, "/api/v2/results/"+privateRetracted.ID+"/state", map[string]any{
		"state": "retracted", "reason": matrixRetractedReason,
	}), http.StatusOK)
	recordResultAsSession(t, fill.handler, matrixRecord(matrixResults), matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	retracted := recordResultAsSession(t, fill.handler, matrixRecord(matrixResults), matrixResultRecorder, resultBody("k1", "fail", headCommit, nil))
	requireTaken(t, "retract a result", fill.asPerson(t, http.MethodPut, "/api/v2/results/"+retracted.ID+"/state", map[string]any{
		"state": "retracted", "reason": matrixRetractedReason,
	}), http.StatusOK)
	recordResultAsSession(t, fill.handler, parent.Key, matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	recordResultAsSession(t, fill.handler, matrixRecord(matrixPrivateCheckResults), matrixResultRecorder, resultBody("k1", "pass", headCommit, nil))
	for _, key := range []string{matrixRecord(matrixCarryResults), parent.Key, matrixRecord(matrixApprovedChecks), matrixUnlinked(matrixUnlinkedChecks)} {
		recordResultAsSession(t, fill.handler, key, matrixResultRecorder, resultBody("k1", "pass", formerA, nil))
	}
	for number, key := range []string{matrixRecord(matrixCarryResults), parent.Key, matrixRecord(matrixApprovedChecks), matrixUnlinked(matrixUnlinkedChecks)} {
		writeHeadOf(t, fill.database, "acme/matrix-records", 700+number, key, prEventOf("opened", formerC, 0))
		writeHeadOf(t, fill.database, "acme/matrix-records", 700+number, key, pushOf(formerC, formerA, 10))
		writeHeadOf(t, fill.database, "acme/matrix-records", 700+number, key, pushOf(formerA, newHeadCommit, 20))
	}
	writeHeadOf(t, fill.database, "acme/matrix-records", 710, matrixRecord(matrixCarryResults), prEventOf("opened", strayCommit, 0))
	writeHeadOf(t, fill.database, "acme/matrix-records", 711, matrixRecord(matrixCIChecks), prEventOf("opened", newHeadCommit, 0))
	writeHeadOf(t, fill.database, "acme/matrix-other", 712, matrixRecord(matrixCIChecks), prEventOf("opened", newHeadCommit, 0))
	requireTaken(t, "close "+matrixRecord(matrixClosedHandoffs), fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixRecord(matrixClosedHandoffs), map[string]any{"status": "done"}), http.StatusOK)
	notes := uploadDocument(t, fill.handler, "/api/v1/issues/"+matrixRecord(matrixLenses), "notes.md", "# Notes\n\nA document an earlier build deleted.\n")
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"the default repository of " + matrixRecords, `update projects set default_repo = 'acme/matrix-records' where key = $1`, []any{matrixRecords}},
		{"historical standing passes with no negative control", `insert into check_results (
			issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, verdict, actor
		)
		select a.issue_key, a.issue_key, a.id, b.block_id, b.changed_version, b.text_sha256,
			'tester', $2::text, 'pass', '{"kind":"user","id":"alice"}'::jsonb
		from artifacts a join document_blocks b on b.artifact_id = a.id
		where a.issue_key = any($1) and a.slug = 'verification-md' and b.block_id = 'blank-control' and b.type = 'check'`,
			[]any{[]string{matrixRecord(matrixCarryResults), matrixUnlinked(matrixUnlinkedChecks)}, formerA}},
		{"a delivery-rank setting no project holds", `insert into project_rank_orders (project_key) values ('MXRECS')`, nil},
		{"the signed-in assignee", `insert into people (email) values ($1) on conflict do nothing`, []any{matrixRecordsAssignee}},
		{"the restricted assignee", `insert into people (email, member_kind) values ($1, 'restricted') on conflict do nothing`, []any{matrixRecordsRestricted}},
		{"an architecture source", `insert into architecture_sources (project_key, repo, branch, installation_id, created_by) values ($1, 'acme/matrix-architecture', 'main', 1, $2::jsonb)`,
			[]any{matrixRecordsSourced, `{"kind": "user", "id": "` + brokerTestPerson + `"}`}},
		{"the deleted mark of a document", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), $2::jsonb)`,
			[]any{notes.Artifact.ID, `{"kind": "user", "id": "` + brokerTestPerson + `"}`}},
		{"the schema version a newer build declared on an approved Verification version", `insert into artifact_version_forms (version_id, schema_version)
			select id, $2::integer from artifact_versions
			where artifact_id = $1::uuid and number = (select max(number) from artifact_versions where artifact_id = $1::uuid)
			on conflict (version_id) do update set schema_version = excluded.schema_version`, []any{newer.Artifact.ID, pmdoc.SchemaVersion() + 1}},
	} {
		if err := fill.exec(statement.what, statement.sql, statement.args...); err != nil {
			return err
		}
	}
	if err := writeMatrixLenses(t, fill); err != nil {
		return err
	}
	requireTaken(t, "take a lens gone", fill.asPerson(t, http.MethodPost, statePath(matrixRecord(matrixLenses), lensAddress(matrixGoneLens), "state"), map[string]any{"state": "gone"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixRecordsPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixRecordsPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixRecordsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

func writeMatrixLenses(t *testing.T, fill capabilityMatrixFill) error {
	t.Helper()
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	person, key := model.Actor{Kind: "user", ID: brokerTestPerson}, matrixRecord(matrixLenses)
	_, on, err := findEndUnderIssue(fill.ctx, tx, person, key, matrixLensSpec)
	if err != nil {
		return err
	}
	kind, err := lensKindNamed(fill.ctx, tx, person, "trade-off")
	if err != nil {
		return err
	}
	at, err := transactionNow(fill.ctx, tx)
	if err != nil {
		return err
	}
	for id, visibility := range map[string]string{matrixAuthorLens: graphstore.VisibilityAuthor, matrixGoneLens: graphstore.VisibilityProject} {
		if _, err := writeReasoningNodes(fill.ctx, tx, reasoningWrite{
			reasoningCaller: reasoningCaller{proving: person, recorded: person}, issue: key, at: at,
			nodes: []reasoningNode{newLens(id, kind.ID, on, visibility, nil)},
		}); err != nil {
			return fmt.Errorf("write the lens %s: %w", id, err)
		}
	}
	return tx.Commit(fill.ctx)
}

var matrixRecordsGate = map[string]matrixWant{
	"read-only-broker":   wantDenied("READ_ONLY_TOKEN"),
	"cut":                wantDenied("READ_ONLY_TOKEN"),
	"read-only-personal": wantDenied("READ_ONLY_TOKEN"),
	"results-only":       wantDenied("RESULTS_ONLY_TOKEN"),
	"approve-only":       wantDenied("APPROVE_ONLY_TOKEN"),
	"service-broker":     wantDenied("SIGN_IN_REQUIRED"),
}

var matrixDeploymentGate = map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE_DEPLOYMENT")}

func matrixRecordsWant(writer matrixWant, byClass ...map[string]matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if gate, gated := matrixRecordsGate[class.name]; gated {
			return gate
		}
		for _, wants := range byClass {
			if want, named := wants[class.name]; named {
				return want
			}
		}
		return writer
	}
}

var matrixOtherPersons = map[string]matrixWant{
	"person-broker": wantDenied("RESULT_RETRACTED"), "box-sign-in": wantDenied("RESULT_RETRACTED"),
	"writing-personal": wantDenied("RESULT_RETRACTED"),
}

var matrixAtBrowser = map[string]matrixWant{"browser": wantDenied("HANDOFF_FORBIDDEN")}

var matrixLensAuthor = map[string]matrixWant{
	"browser": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"), "person-broker": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
	"project-scoped": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"), "box-sign-in": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
	"writing-personal": wantRuleAtCall("VISIBILITY_WIDER_THAN_PARENT"),
}

var capabilityMatrixDeployRecorderCases = []capabilityMatrixCase{
	{tool: "dispatch_deploy", state: "ungranted-recorder-program", route: "POST /api/v2/deploys", traced: true,
		policy: map[string]any{"repo": "acme/matrix-deploys", "program": "scheduler", "commit": headCommit},
		want: func(credentialClass) matrixWant {
			return matrixWant{verdict: "denied", code: "DEPLOYS_ONLY_TOKEN",
				message: "the deploy token cannot record this repository and program"}
		}},
	{tool: "dispatch_deploy", state: "granted-recorder-program", route: "POST /api/v2/deploys", traced: true,
		policy: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": headCommit},
		want: func(credentialClass) matrixWant {
			return wantRuleAtCallAnswering("DEPLOY_COMMIT_UNKNOWN", http.StatusCreated)
		}},
}

var capabilityMatrixRecordsCases = []capabilityMatrixCase{
	{tool: "dispatch_result", state: "retract-a-recorded-result",
		lookup: map[string]string{"retract": matrixFreshResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantDenied("RETRACTION_FORBIDDEN"), matrixPersonScoped)},
	{tool: "dispatch_result", state: "setters-repeat",
		lookup: map[string]string{"retract": matrixRetractedResult}, policy: map[string]any{"reason": matrixRetractedReason},
		want: matrixRecordsWant(wantDenied("RETRACTION_FORBIDDEN"), map[string]matrixWant{"browser": wantAllowed()}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "setters-repeat-without-the-reason",
		lookup:   map[string]string{"retract": matrixRetractedResult},
		withheld: map[string]any{"reason": "Another reason altogether."},
		want:     matrixRecordsWant(wantDenied("RETRACTION_FORBIDDEN"), map[string]matrixWant{"browser": wantRuleAtCall("RESULT_RETRACTED")}, matrixOtherPersons)},
	{tool: "dispatch_result", state: "retract-a-missing-result",
		targets: map[string]string{"retract": capabilityMissingID}, policy: map[string]any{"reason": "No run recorded it."},
		want:   matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")}),
		unseen: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "retract-a-private-result",
		lookup: map[string]string{"retract": matrixPrivateResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-result-of-a-private-check",
		lookup: map[string]string{"retract": matrixPrivateCheckResult}, policy: map[string]any{"reason": "The run was stale."},
		want: matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_result", state: "retract-a-private-recording-of-a-public-check",
		lookup: map[string]string{"retract": matrixPrivateRecordingResult}, policy: map[string]any{"reason": "The run was stale."},
		want:   matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")}),
		unseen: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "retract-a-private-recording-of-a-public-check-already-retracted",
		lookup: map[string]string{"retract": matrixPrivateRecordingRetractedResult}, policy: map[string]any{"reason": matrixRetractedReason},
		want:   matrixRecordsWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")}),
		unseen: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "unknown-check", route: "POST /api/v2/issues/{key}/results",
		targets: map[string]string{"issue": matrixRecord(matrixResults)}, policy: map[string]any{"check": "k9", "verdict": "fail", "commit": headCommit},
		want: matrixRecordsWant(wantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-pin-past-the-newest-version",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixResults) + "/artifact/verification-md#b-k1@v9",
			"verdict": "fail", "commit": headCommit},
		want: matrixRecordsWant(wantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-pinned-check-ci-proves",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"verdict": "fail", "commit": headCommit},
		want: matrixRecordsWant(wantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-ci-check-with-an-ambiguous-commit", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"verdict": "fail", "commit": newHeadCommit},
		want: matrixRecordsWant(wantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-ci-check-scoped-to-one-commit-repository", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-scoped@v1",
			"verdict": "fail", "commit": newHeadCommit},
		want: matrixRecordsWant(wantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "a-pinned-check-ci-does-not-prove",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-k1@v1",
			"verdict": "fail", "commit": headCommit},
		want: matrixRecordsWant(wantRuleAtCall("RESULT_COMMIT_UNKNOWN"))},
	{tool: "dispatch_result", state: "an-unpinned-check-ci-proves-in-an-approved-verification",
		targets: map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		policy:  map[string]any{"check": "c1", "verdict": "fail", "commit": headCommit},
		want:    matrixRecordsWant(wantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "an-unpinned-check-in-an-approved-verification-a-newer-build-wrote",
		targets: map[string]string{"issue": matrixRecord(matrixNewerApprovedChecks)},
		policy:  map[string]any{"check": "k1", "verdict": "fail", "commit": headCommit},
		want:    matrixRecordsWant(wantDenied("DOC_NEWER_CONTENT"))},
	{tool: "dispatch_result", state: "a-pinned-result-on-a-closed-issue",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": headCommit},
		want:       matrixRecordsWant(wantDenied("ISSUE_CLOSED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-pass-with-no-negative-control",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": headCommit},
		want:       matrixRecordsWant(wantDenied("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "an-after-merge-pass-with-no-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-after@v1",
			"verdict": "pass", "commit": headCommit, "negative_control": " \t\n"},
		want:       matrixRecordsWant(wantDenied("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-default-branch-pass-with-no-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-trunk@v1",
			"verdict": "pass", "commit": headCommit},
		want:       matrixRecordsWant(wantDenied("NEGATIVE_CONTROL_REQUIRED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "an-after-merge-fail-with-no-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-after@v1",
			"verdict": "fail", "commit": headCommit},
		want:       matrixRecordsWant(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-default-branch-fail-with-no-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-trunk@v1",
			"verdict": "fail", "commit": headCommit},
		want:       matrixRecordsWant(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pass-with-a-negative-control",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": headCommit,
			"negative_control": "Removed the guard and the test failed."},
		want:       matrixRecordsWant(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-closed-issue-before-a-blank-pass-control",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "pass", "commit": headCommit},
		want:       matrixRecordsWant(wantDenied("ISSUE_CLOSED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-result-with-a-screenshot-of-no-image",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy: map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": headCommit,
			"screenshots": []any{"dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md"}},
		want:       matrixRecordsWant(wantDenied("RESULT_INPUT")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-pinned-result-the-call-records",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "verdict": "fail", "commit": headCommit},
		want:       matrixRecordsWant(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "a-check-its-private-parent-shares", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)}, policy: map[string]any{"check": "k1", "verdict": "fail", "commit": headCommit},
		want:   matrixRecordsWant(wantRuleAtCall("CHECK_PROVED_BY_CI"), map[string]matrixWant{"browser": wantDenied("CHECK_AMBIGUOUS")}),
		unseen: &matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusConflict, callCode: "CHECK_AMBIGUOUS", writable: true}},
	{tool: "dispatch_result", state: "a-private-parents-pinned-check", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": matrixPrivateCarry, "verdict": "fail", "commit": newHeadCommit},
		want:    matrixRecordsWant(wantDenied("UNKNOWN_CHECK"), map[string]matrixWant{"browser": wantAllowed()}),
		unseen:  &matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusCreated}},
	{tool: "dispatch_result", state: "an-unknown-check-beside-a-private-parent", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		policy:  map[string]any{"check": "k9", "verdict": "fail", "commit": headCommit},
		want:    matrixRecordsWant(wantDenied("UNKNOWN_CHECK")),
		unseen:  new(wantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "a-private-parents-check-with-an-invalid-verdict", route: "POST /api/v2/issues/{key}/results", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy: map[string]any{"check": matrixPrivateCarry, "verdict": "pass", "commit": newHeadCommit, "failed": 1,
			"negative_control": "Removed the guard and the test failed."},
		want:       matrixRecordsWant(wantDenied("RESULT_CONTRADICTS")),
		unseen:     new(wantDenied("RESULT_CONTRADICTS")),
		restricted: matrixBodyBeforeTheTarget("RESULT_CONTRADICTS")},
	{tool: "dispatch_result", state: "record",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy:  map[string]any{"check": "k1", "verdict": "pass", "commit": headCommit, "negative_control": "Removed the guard and the test failed."},
		want:    matrixRecordsWant(wantRuleAtCall("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixResults)},
		policy:  map[string]any{"check": "k2", "verdict": "fail", "commit": headCommit, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(wantRuleAtCall("CHECK_PROVED_BY_CI"), matrixProvingSession)},
	{tool: "dispatch_result", state: "carry-a-pinned-standing-pass", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantAllowed())},
	{tool: "dispatch_result", state: "carry-a-pass-with-no-negative-control", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md#b-blank-control@v1",
			"commit": newHeadCommit, "carried_from": formerA, "reason": carryReason,
			"screenshots": []any{"dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md"}},
		want: matrixRecordsWant(wantDenied("NEGATIVE_CONTROL_REQUIRED"))},
	{tool: "dispatch_result", state: "carry-on-a-closed-issue-before-a-blank-control", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		policy: map[string]any{"check": "dispatch://" + matrixUnlinked(matrixUnlinkedChecks) + "/artifact/verification-md#b-blank-control@v1",
			"commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:       matrixRecordsWant(wantDenied("ISSUE_CLOSED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "carry-an-approved-unpinned-standing-pass", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		policy:  map[string]any{"check": "k1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantAllowed())},
	{tool: "dispatch_result", state: "carry-an-unapproved-unpinned-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": "k1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: "CHECK_PROVED_BY_CI", status: http.StatusCreated})},
	{tool: "dispatch_result", state: "carry-a-pinned-ci-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-c1@v1",
			"commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want: matrixRecordsWant(wantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "carry-an-approved-unpinned-ci-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixApprovedChecks)},
		policy:  map[string]any{"check": "c1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("CHECK_PROVED_BY_CI"))},
	{tool: "dispatch_result", state: "carry-an-approved-check-a-newer-build-wrote", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixNewerApprovedChecks)},
		policy:  map[string]any{"check": "k1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("DOC_NEWER_CONTENT"))},
	{tool: "dispatch_result", state: "carry-a-pinned-production-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-production@v1",
			"commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want: matrixRecordsWant(wantDenied("CHECK_CANNOT_BE_CARRIED"))},
	{tool: "dispatch_result", state: "carry-a-pinned-graph-check", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCIChecks)},
		policy: map[string]any{"check": "dispatch://" + matrixRecord(matrixCIChecks) + "/artifact/verification-md#b-graph@v1",
			"commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want: matrixRecordsWant(wantDenied("CHECK_CANNOT_BE_CARRIED"))},
	{tool: "dispatch_result", state: "carry-with-no-standing-source-pass", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerC, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("CARRY_SOURCE_HAS_NO_PASS"))},
	{tool: "dispatch_result", state: "carry-from-a-different-pull-request", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": strayCommit, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("CARRY_SOURCE_NOT_IN_PULL_REQUEST"))},
	{tool: "dispatch_result", state: "carry-a-private-parents-check", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": matrixPrivateCarry, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("UNKNOWN_CHECK"), map[string]matrixWant{"browser": wantAllowed()}),
		unseen:  &matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusCreated}},
	{tool: "dispatch_result", state: "carry-a-private-parents-unpinned-check", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": "k1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("UNKNOWN_CHECK"), map[string]matrixWant{"browser": wantRuleAtCallAnswering("CHECK_PROVED_BY_CI", http.StatusCreated)}),
		unseen:  &matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusCreated}},
	{tool: "dispatch_result", state: "carry-a-check-its-private-parent-shares", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		policy:  map[string]any{"check": "k1", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantRuleAtCall("CHECK_PROVED_BY_CI"), map[string]matrixWant{"browser": wantDenied("CHECK_AMBIGUOUS")}),
		unseen:  &matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE", status: http.StatusConflict, callCode: "CHECK_AMBIGUOUS", writable: true}},
	{tool: "dispatch_result", state: "carry-an-unknown-check", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixSharedCheck)},
		policy:  map[string]any{"check": "k9", "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:    matrixRecordsWant(wantDenied("UNKNOWN_CHECK")),
		unseen:  new(wantDenied("UNKNOWN_CHECK"))},
	{tool: "dispatch_result", state: "carry-a-private-parents-check-with-no-reason", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets:    map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:     map[string]any{"check": matrixPrivateCarry, "commit": newHeadCommit, "carried_from": formerA, "reason": " "},
		want:       matrixRecordsWant(wantDenied("RESULT_INPUT")),
		unseen:     new(wantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-a-private-parents-check-as-another-session", route: "POST /api/v2/issues/{key}/result-carries", traced: true,
		targets: map[string]string{"issue": matrixRecord(matrixPrivateCheckResults)},
		policy:  map[string]any{"check": matrixPrivateCarry, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(wantDenied("UNKNOWN_CHECK"), map[string]matrixWant{"browser": wantAllowed()}, matrixProvingSession),
		unseen:  new(wantDenied("ACTOR_SESSION_MISMATCH"))},
	{tool: "dispatch_result", state: "carry-on-a-closed-issue", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixUnlinked(matrixUnlinkedClosedChild)},
		policy:     map[string]any{"check": matrixUnlinkedCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason},
		want:       matrixRecordsWant(wantDenied("ISSUE_CLOSED")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_result", state: "carry-with-a-screenshot-of-no-image", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy: map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason,
			"screenshots": []any{"dispatch://" + matrixRecord(matrixCarryResults) + "/artifact/verification-md"}},
		want: matrixRecordsWant(wantDenied("RESULT_INPUT"))},
	{tool: "dispatch_result", state: "carry-with-no-reason", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": " "},
		want:       matrixRecordsWant(wantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-with-a-multiline-reason", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": "First line.\nSecond line."},
		want:       matrixRecordsWant(wantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-from-the-same-commit", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": newHeadCommit, "reason": carryReason},
		want:       matrixRecordsWant(wantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-from-an-invalid-commit", route: "POST /api/v2/issues/{key}/result-carries",
		targets:    map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:     map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": "not-a-commit", "reason": carryReason},
		want:       matrixRecordsWant(wantDenied("RESULT_INPUT")),
		restricted: matrixBodyBeforeTheTarget("RESULT_INPUT")},
	{tool: "dispatch_result", state: "carry-as-another-session", route: "POST /api/v2/issues/{key}/result-carries",
		targets: map[string]string{"issue": matrixRecord(matrixCarryResults)},
		policy:  map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason, "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(wantAllowed(), matrixProvingSession)},

	{tool: "dispatch_deploy", state: "deploy",
		policy:     map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": headCommit},
		want:       matrixRecordsWant(wantRuleAtCall("DEPLOY_COMMIT_UNKNOWN"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},

	{tool: "dispatch_project", state: "new-key",
		policy:     map[string]any{"key": "MXRECN", "name": "A project the matrix creates", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(wantAllowed(), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key",
		policy:     map[string]any{"key": matrixRecords, "name": "A project whose key is held", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(wantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key-before-restricted-assignee",
		policy:     map[string]any{"key": matrixRecords, "name": "A held key with a restricted assignee", "default_assignee": matrixRecordsRestricted},
		want:       matrixRecordsWant(wantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "held-key-before-unknown-assignee",
		policy:     map[string]any{"key": matrixRecords, "name": "A held key with an unknown assignee", "default_assignee": "matrix-nobody-allowed"},
		want:       matrixRecordsWant(wantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "key-of-a-delivery-rank-setting",
		policy:     map[string]any{"key": "MXRECS", "name": "A project whose key a setting holds", "default_assignee": matrixRecordsAssignee},
		want:       matrixRecordsWant(wantDenied("PROJECT_EXISTS"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "assignee-not-allowed",
		policy:     map[string]any{"key": "MXRECX", "name": "A project for a login nobody allowed", "default_assignee": "matrix-nobody-allowed"},
		want:       matrixRecordsWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "restricted-assignee",
		policy:     map[string]any{"key": "MXRECR", "name": "A project a restricted member cannot own", "default_assignee": matrixRecordsRestricted},
		want:       matrixRecordsWant(wantDenied("ASSIGNEE_NOT_ALLOWED"), matrixDeploymentGate),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "no-default-assignee",
		policy: map[string]any{"key": "MXRECD", "name": "A project that names no default assignee"},
		want: matrixRecordsWant(wantAllowed(), matrixDeploymentGate, map[string]matrixWant{
			"shared-agent": wantDenied("INVALID_PROJECT"), "service-token": wantDenied("INVALID_PROJECT"),
		}),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},
	{tool: "dispatch_project", state: "actor-of-another-session",
		policy:     map[string]any{"key": "MXRECO", "name": "A project naming another session", "default_assignee": matrixRecordsAssignee, "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixRecordsWant(wantAllowed(), matrixDeploymentGate, matrixProvingSession),
		restricted: new(wantDenied("RESTRICTED_MEMBER"))},

	{tool: "dispatch_architecture_sync", state: "no-source",
		targets: map[string]string{"project": matrixRecords},
		want:    matrixRecordsWant(wantDenied("SOURCE_NOT_FOUND"))},
	{tool: "dispatch_architecture_sync", state: "a-source",
		targets:    map[string]string{"project": matrixRecordsSourced},
		want:       matrixRecordsWant(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-named-source",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "acme/matrix-architecture"},
		want:       matrixRecordsWant(wantAllowed()),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-source-the-project-lacks",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "acme/matrix-elsewhere"},
		want:       matrixRecordsWant(wantDenied("SOURCE_NOT_FOUND")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "a-repo-of-no-owner",
		targets: map[string]string{"project": matrixRecordsSourced}, policy: map[string]any{"repo": "matrix-no-owner"},
		want:       matrixRecordsWant(wantDenied("SOURCE_INPUT")),
		restricted: new(wantDenied("PROJECT_SCOPE"))},
	{tool: "dispatch_architecture_sync", state: "missing-project",
		targets: map[string]string{"project": "MXNONE"},
		want:    matrixRecordsWant(wantTargetNotReadable(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},

	{tool: "dispatch_handoff_write", state: "handoff",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "implement"},
		withheld: map[string]any{"body": `{"note": "The matrix's handoff."}`},
		want:     matrixRecordsWant(wantAllowed(), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "closed-issue",
		targets: map[string]string{"issue": matrixRecord(matrixClosedHandoffs)}, policy: map[string]any{"phase": "implement"},
		withheld: map[string]any{"body": `{"note": "A handoff on a closed issue."}`},
		want:     matrixRecordsWant(wantDenied("ISSUE_CLOSED"), matrixAtBrowser)},
	{tool: "dispatch_handoff_write", state: "body-of-no-object",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "implement", "body": "[1]"},
		want:       matrixRecordsWant(wantDenied("HANDOFF_INPUT"), matrixAtBrowser),
		restricted: matrixBodyBeforeTheTarget("HANDOFF_INPUT")},
	{tool: "dispatch_handoff_write", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixHandoffs)}, policy: map[string]any{"phase": "review", "actor": matrixOtherSession},
		withheld: map[string]any{"body": `{"note": "A handoff naming another session."}`},
		added:    map[string]any{"actor": matrixOtherSession},
		want:     matrixRecordsWant(wantAllowed(), matrixAtBrowser, matrixProvingSession)},

	{tool: "dispatch_lens", state: "on-the-spec",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "trade-off"},
		want: matrixRecordsWant(wantAllowed())},
	{tool: "dispatch_lens", state: "unknown-kind",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "matrix-no-such-kind"},
		want: matrixRecordsWant(wantDenied("INVALID_POINTER"))},
	{tool: "dispatch_lens", state: "missing-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": lensAddress(matrixMissingLens), "kind": "trade-off"},
		want: matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "missing-trigger",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "triggered_by": lensAddress(matrixMissingLens)},
		want:    matrixRecordsWant(wantTargetNotReadable())},
	{tool: "dispatch_lens", state: "gone-on",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": lensAddress(matrixGoneLens), "kind": "trade-off"},
		want: matrixRecordsWant(wantDenied("NODE_GONE"))},
	{tool: "dispatch_lens", state: "on-a-deleted-document",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixDeletedNotes, "kind": "trade-off"},
		want: matrixRecordsWant(wantDenied("ARTIFACT_DELETED"))},
	{tool: "dispatch_lens", state: "project-lens-on-an-author-only-lens",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": lensAddress(matrixAuthorLens), "kind": "inversion", "visibility": graphstore.VisibilityProject},
		want:    matrixRecordsWant(wantTargetNotReadable(), matrixLensAuthor),
		unseen:  &matrixUnseenTarget},
	{tool: "dispatch_lens", state: "author-only",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "botec", "visibility": graphstore.VisibilityAuthor},
		want:    matrixRecordsWant(wantAllowed(), map[string]matrixWant{"shared-agent": wantDenied("AUTHOR_NAMES_NOBODY")})},
	{tool: "dispatch_lens", state: "blank-finding",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)}, policy: map[string]any{"on": matrixLensSpec, "kind": "trade-off", "findings": []any{"   "}},
		want:       matrixRecordsWant(wantDenied("LENS_INPUT")),
		restricted: matrixBodyBeforeTheTarget("LENS_INPUT")},
	{tool: "dispatch_lens", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixRecord(matrixLenses)},
		policy:  map[string]any{"on": matrixLensSpec, "kind": "trade-off", "actor": matrixOtherSession},
		added:   map[string]any{"actor": matrixOtherSession},
		want:    matrixRecordsWant(wantAllowed(), matrixProvingSession)},
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{"dispatch_result/actor-of-another-session", "dispatch_result/carry-as-another-session",
		"dispatch_project/actor-of-another-session", "dispatch_handoff_write/actor-of-another-session", "dispatch_lens/actor-of-another-session"}},
	"api.checkIssueProject": {noFixture: "it refuses a check's issue that no row holds, and a check's issue is the issue a stored result " +
		"or a check block names, which no route of this server deletes"},
	"api.refuseRetractionOfUncoveredCheck": {noFixture: "the route's project scope refused a check of a private project the credential does not " +
		"name before the handler (projectOfRetractedCheck), and the check reads both on one snapshot, so only a project made private " +
		"between the write's two reads makes it refuse"},
	"api.server.refuseRetractionBy": {cases: []string{"dispatch_result/retract-a-recorded-result"}},
	"api.resultRetractionRefusal":   {cases: []string{"dispatch_result/setters-repeat", "dispatch_result/setters-repeat-without-the-reason"}},
	"api.server.resolveCheckRows": {cases: []string{"dispatch_result/unknown-check", "dispatch_result/a-check-its-private-parent-shares",
		"dispatch_result/carry-a-private-parents-check"}},
	"api.server.resolveCheckPin": {cases: []string{"dispatch_result/a-pin-past-the-newest-version"}},
	"api.ciResultRefusal": {cases: []string{"dispatch_result/a-pinned-check-ci-proves", "dispatch_result/an-unpinned-check-ci-proves-in-an-approved-verification",
		"dispatch_result/a-pinned-ci-check-with-an-ambiguous-commit", "dispatch_result/a-pinned-ci-check-scoped-to-one-commit-repository"}},
	"api.server.requireEventCIAbsence":    {cases: []string{"dispatch_result/a-pinned-ci-check-scoped-to-one-commit-repository"}},
	"api.server.requireListenerCIAbsence": {cases: []string{"dispatch_result/a-pinned-ci-check-with-no-listener-bucket"}},
	"cievents.Serving": {noFixture: "ci_lane_serving is a scalar SELECT of coalesce over its latest control, with no outer FROM, so it " +
		"always returns one boolean row even before any control exists; SQL failures other than no row map to no refusal"},
	"api.refuseResultOnClosedIssue": {cases: []string{"dispatch_result/a-pinned-result-on-a-closed-issue", "dispatch_result/carry-on-a-closed-issue",
		"dispatch_result/a-closed-issue-before-a-blank-pass-control", "dispatch_result/carry-on-a-closed-issue-before-a-blank-control"}},
	"api.refuseMissingNegativeControl": {cases: []string{"dispatch_result/a-pinned-pass-with-no-negative-control",
		"dispatch_result/an-after-merge-pass-with-no-negative-control", "dispatch_result/a-default-branch-pass-with-no-negative-control",
		"dispatch_result/carry-a-pass-with-no-negative-control"}},
	"api.server.refuseResultScreenshots": {cases: []string{"dispatch_result/a-pinned-result-with-a-screenshot-of-no-image",
		"dispatch_result/carry-with-a-screenshot-of-no-image"}},
	"api.carryCheckResultInput.resultWrite": {cases: []string{"dispatch_result/carry-with-no-reason", "dispatch_result/carry-with-a-multiline-reason",
		"dispatch_result/carry-from-the-same-commit", "dispatch_result/carry-from-an-invalid-commit"}},
	"api.server.prepareResultCarry": {cases: []string{"dispatch_result/carry-a-pinned-ci-check", "dispatch_result/carry-a-pinned-production-check",
		"dispatch_result/carry-a-pinned-graph-check", "dispatch_result/carry-with-no-standing-source-pass", "dispatch_result/carry-from-a-different-pull-request"}},
	"POST /api/v2/issues/{key}/result-carries refs.VersionTexts.BlockText": {noFixture: "it reads the pinned, newest and last-changed versions " +
		"of the check's document, whose rows resolveCheckPin bounds by the newest stored version; this server numbers versions consecutively " +
		"and deletes them only together, so each row stands on the check's snapshot, and corrupt versions map to no refusal"},
	"POST /api/v2/issues/{key}/result-carries docs.ReadStoredVersion": {cases: []string{"dispatch_result/carry-an-approved-check-a-newer-build-wrote"}},
	"POST /api/v2/issues/{key}/result-carries pmdoc.RenderWithBlockOffsets": {noFixture: "it renders an approved Verification version only " +
		"before its block index has been written, and every version of the filled template has been indexed before a case runs"},
	"POST /api/v2/issues/{key}/result-carries api.storedCheckVersionTree": {noFixture: "it misses only an approved document version with no row, " +
		"but a review names a stored version and this server refuses deleting a reviewed document; its remaining errors map to no refusal"},
	"api.issuesOpenForResult": {noFixture: "the route's sight reads the path's issue before the judge (sightPath), and resolveCheckRows " +
		"read the check's issue in the statement that found the check, so on the check's one snapshot both rows stand"},
	"POST /api/v2/issues/{key}/results refs.VersionTexts.BlockText": {noFixture: "it reads three versions of the check's document: " +
		"the pinned one, which resolveCheckPin holds to at most the newest before it reads, the newest, which resolveCheckRows read as " +
		"the highest stored number in the statement that found the check, and the one that last changed the check's indexed block. " +
		"The routes of this server number a document's next version one above its newest (docs.Ledger.NextVersion) and delete its " +
		"versions only all together (versions.DeleteVersionsOf), so on the check's one snapshot every version up to the newest has " +
		"its row: versions.Text answers no pgx.ErrNoRows, and its other errors, pgx's own and versions.ErrCorruptVersion, are ones " +
		"writeHandlerError maps none of"},
	"POST /api/v2/issues/{key}/results docs.ReadStoredVersion": {cases: []string{"dispatch_result/an-unpinned-check-in-an-approved-verification-a-newer-build-wrote"}},
	"POST /api/v2/issues/{key}/results pmdoc.RenderWithBlockOffsets": {noFixture: "it renders the tree of the approved Verification version only " +
		"where that version has no row of document_indexed_versions (stampChecksFromStoredVersion, gated by storedCheckVersionTree's indexed " +
		"answer), and a version has that row once the index pass after its write has run, which it has for every version of the filled template " +
		"before any case, as the state of api.blockIndexOwed says"},
	"POST /api/v2/issues/{key}/results api.storedCheckVersionTree": {noFixture: "its read misses only an approved version that no artifact_versions " +
		"row holds: the number is one a review of the same document recorded (docs.StandingDesignVersionSQL over artifact_reviews), and a review " +
		"names only a version its document holds; this server deletes a document's versions only together with its row (removeArtifact, " +
		"artifactRemovalClears, versions.DeleteVersionsOf), and removeArtifact refuses a document a review points at (artifactIsUntouched), so the " +
		"row stands; and a miss answers unreadableCheckVersion, which wraps no pgx.ErrNoRows, so writeHandlerError maps it to no refusal"},
	"api.refuseUncoveredCheck": {noFixture: "resolveCheckRows leaves out a check of a private project the credential does not name before " +
		"it counts, and the check reads both on one snapshot, so only a project made private between the write's two reads makes it refuse"},
	"api.refuseHiddenResultCheck": {noFixture: "it reads again the project of the check's issue, which resolveCheckRows read in the " +
		"statement that found the check, and asks of it what resolveCheckRows asked before it counted the check (seesAnswerProject on " +
		"a fresh viewer); the check reads both on one snapshot, so only another writer's change between the write's reads makes it refuse"},
	"api.refuseHiddenResultProject": {noFixture: "it asks seesAnswerProject, on a fresh viewer, of the project of a check that " +
		"resolveCheckRows kept only where seesAnswerProject on a fresh viewer saw that project; the check reads both on one snapshot, " +
		"so only another writer's change between the write's reads makes it refuse"},
	"api.seesAnswerProject": {cases: []string{"dispatch_result/a-check-its-private-parent-shares", "dispatch_result/carry-a-private-parents-check"}},
	"api.claimingSession": {noFixture: "it reads the claim of the issue a stored result names, which the result's foreign key holds " +
		"and no route of this server deletes, so its read always finds the row"},
	"api.standingRetraction": {noFixture: "it reads the retraction of a result that resultIsRetracted found standing under the check " +
		"issue's owner lock, or, past the write, the one the route found standing or wrote and committed, and no route of this server " +
		"deletes a retraction"},
	"api.DeployRecorderRows.refusal":      {cases: []string{"dispatch_deploy/ungranted-recorder-program"}},
	"api.projectDefaultAssigneeCandidate": {cases: []string{"dispatch_project/no-default-assignee"}},
	"api.projectDefaultAssigneeRefusal":   {cases: []string{"dispatch_project/assignee-not-allowed", "dispatch_project/restricted-assignee"}},
	"api.heldProjectKeyRefusal": {cases: []string{
		"dispatch_project/held-key", "dispatch_project/key-of-a-delivery-rank-setting",
		"dispatch_project/held-key-before-restricted-assignee", "dispatch_project/held-key-before-unknown-assignee",
	}},
	"api.projectSourcesRefusal": {cases: []string{"dispatch_architecture_sync/no-source"}},
	"api.sourceHeldRefusal":     {cases: []string{"dispatch_architecture_sync/a-source-the-project-lacks"}},
	"api.refuseClosed":          {cases: []string{"dispatch_handoff_write/closed-issue"}},
	"api.handoffCallerRefusal":  {cases: []string{"dispatch_handoff_write/handoff"}},
	"api.handoffStepSession": {noInput: "dispatch_handoff_write declares no step_session, so its binding of POST /api/v2/issues/{key}/handoffs " +
		"never sends the member that runs the rule"},
	"POST /api/v2/issues/{key}/handoffs api.artifactDeletedError": {noFixture: "a handoff's owner is its issue, never a document, " +
		"so the owner's read on this route reads no deleted mark"},
	"api.artifactDeletedError": {cases: []string{"dispatch_lens/on-a-deleted-document"}},
	"api.blockIndexOwed": {noFixture: "a version's block index is owed only until the index pass after its write runs, " +
		"which has run for every version of the filled template before any case"},
	"refs.OwedBlockNode": {noFixture: "it answers pgx.ErrNoRows, a block of a document whose block index is not owed, as owed " +
		"false with no error, so it returns no not-found, and its other errors are stored authors that do not decode"},
	"api.findWrittenNode": {cases: []string{"dispatch_lens/gone-on"}},
	"api.lensKindNamed":   {cases: []string{"dispatch_lens/unknown-kind"}},
	"api.refuseGoneNode": {noFixture: "it reads again, under the issue's owner lock, the parent of a lens that findWrittenNode found live, " +
		"and the check reads both on one snapshot, so only another writer taking it gone between the write's two reads makes it refuse"},
	"api.refuseDeletedStandingDocument": {cases: []string{"dispatch_lens/on-a-deleted-document"}},
	"api.refuseGoneFarEnds": {noFixture: "it reads again, under the issue's owner lock, the trigger that readLensInvocation found live, " +
		"and the check reads both on one snapshot, so only another writer taking it gone between the write's two reads makes it refuse"},
	"graphstore.VisibilityFor": {cases: []string{"dispatch_lens/author-only"}},
}
