package api

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

// The check runs of a selection's two jobs in the probe's run, targetProbeRun, at attempt 1: the
// changes job's, which wrote the snapshot, and the selection-report job's, which sends it.
const (
	targetChangesCheckRun int64 = 146500009991
	targetRelayCheckRun   int64 = 146500009992
)

// selectionRelayJobs is the two jobs of ci.yaml a selection passes through, as the tested tree's
// copy of the file holds them: changes writes and uploads the snapshot, and selection-report sends
// it.
const selectionRelayJobs = "\n  changes:\n    runs-on: ubuntu-latest\n    steps:\n      - run: bazel/bazel-select.sh report-selection\n" +
	"  selection-report:\n    needs: changes\n    runs-on: ubuntu-latest\n    steps:\n      - uses: ./.github/actions/dispatch-results\n"

// targetRelayToken is the token of ci.yaml's selection-report job in a run event started on ref at
// testedTree, whose check runs GitHub names for head, with GitHub recording the changes job's
// check run, targetChangesCheckRun, as a job of the same run and attempt.
func targetRelayToken(t *testing.T, rig *actionsResultsRig, event, ref, testedTree, head string) string {
	t.Helper()
	return selectionTokenOf(t, rig, "selection-report", event, ref, testedTree, head)
}

// selectionTokenOf is targetRelayToken for the job of ci.yaml whose check run is named sender.
func selectionTokenOf(t *testing.T, rig *actionsResultsRig, sender, event, ref, testedTree, head string) string {
	t.Helper()
	workflow := rig.github.workflows[testedTree][actionsCIWorkflowPath]
	if workflow == "" {
		workflow = actionsCIWorkflow
	}
	rig.github.workflows[testedTree][actionsCIWorkflowPath] = workflow + selectionRelayJobs
	producerName := "changes"
	if event == "pull_request_review" {
		sender, producerName = "approval / "+sender, "approval / changes"
	}
	rig.github.checkRuns[targetRelayCheckRun] = specCheckRunAnswer{name: sender, headSHA: head}
	rig.github.jobs[targetChangesCheckRun] = specJobAnswer{runID: targetProbeRun, attempt: 1, checkRun: targetChangesCheckRun, name: producerName, headSHA: head}
	changes := []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}
	if event != "pull_request" {
		changes = []func(map[string]any){eventRun(event, ref, testedTree, targetRelayCheckRun)}
	}
	if event == "pull_request_review" {
		changes = append(changes, func(claims map[string]any) {
			claims["workflow_ref"] = actionsRepository + "/" + actionsReviewWorkflowPath + "@" + ref
		})
	}
	changes = append(changes, func(claims map[string]any) { claims["check_run_id"] = strconv.FormatInt(targetRelayCheckRun, 10) })
	return rig.actionsToken(t, actionsProbeOwnClaims, changes...)
}

// relayProducer is a snapshot's producer as ci.yaml's changes job writes it in the probe's run at
// attempt 1, its check run checkRun.
func relayProducer(checkRun int64) map[string]any {
	return map[string]any{"job": "changes", "check_run_id": checkRun, "run_id": targetProbeRun, "run_attempt": 1}
}

func selectionBody(commit, tree, base, comparison string) map[string]any {
	return map[string]any{"commit": commit, "tested_tree": tree, "base": base, "comparison_head": comparison, "configuration": "ci", "universe": []any{map[string]any{"label": "//example:checks_test", "tags": []string{}}}, "reached": []string{}, "not_selected": []string{"//example:checks_test"}, "producer": relayProducer(targetChangesCheckRun)}
}

// selectionRecordedComparisonRows holds who may send a selection, and the comparison it records:
// ci.yaml's selection-report job alone, sending the snapshot whose producer GitHub records as
// the changes job of the relay's own run and attempt at its head, read from GitHub and never
// from the snapshot's words; a report from another job of ci.yaml, the changes job among them,
// and a snapshot of another run, attempt, head or job are each refused with a reason naming the
// cause, and store nothing.
func selectionRecordedComparisonRows(t *testing.T) {
	t.Helper()
	changesJob := func(change func(*specJobAnswer)) func(map[string]any, *actionsResultsRig) {
		return func(_ map[string]any, rig *actionsResultsRig) {
			job := rig.github.jobs[targetChangesCheckRun]
			change(&job)
			rig.github.jobs[targetChangesCheckRun] = job
		}
	}
	for _, row := range []struct {
		name, event, sender, code string
		want                      int
		change                    func(map[string]any, *actionsResultsRig)
	}{
		{name: "A1 exact tested first parent", event: "pull_request", want: http.StatusCreated},
		{name: "R3 called relay with matching called changes check run", event: "pull_request_review", want: http.StatusCreated, change: func(body map[string]any, _ *actionsResultsRig) {
			body["producer"] = map[string]any{"job": "not-changes", "check_run_id": targetChangesCheckRun, "run_id": targetProbeRun + 1, "run_attempt": 2}
		}},
		{name: "R3 called changes job cannot send", event: "pull_request_review", sender: "changes", want: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS"},
		{name: "A1 caller-selected head", event: "pull_request", want: http.StatusForbidden, code: "COMMIT_NOT_THE_CHECK_RUNS", change: func(body map[string]any, _ *actionsResultsRig) { body["commit"] = actionsOtherCommit }},
		{name: "A1 caller-selected tested tree", event: "pull_request", want: http.StatusForbidden, code: "COMMIT_NOT_THE_RUNS", change: func(body map[string]any, _ *actionsResultsRig) { body["tested_tree"] = actionsOtherCommit }},
		{name: "A1 older ancestor is not the PR comparison", event: "pull_request", want: http.StatusForbidden, code: "TESTED_BASE_NOT_DEFAULT", change: func(body map[string]any, _ *actionsResultsRig) { body["base"] = actionsOtherCommit }},
		{name: "A2 recorded merge-group comparison", event: "merge_group", want: http.StatusCreated},
		{name: "A2 wrong comparison history", event: "merge_group", want: http.StatusForbidden, code: "TESTED_BASE_NOT_DEFAULT", change: func(_ map[string]any, rig *actionsResultsRig) {
			rig.github.compares["main..."+actionsOtherCommit] = "diverged"
		}},
		{name: "A2 wrong merge base despite valid history", event: "merge_group", want: http.StatusForbidden, code: "TESTED_BASE_NOT_DEFAULT", change: func(body map[string]any, _ *actionsResultsRig) { body["base"] = actionsReviewMainCommit }},
		{name: "A2 missing recorded comparison", event: "merge_group", want: http.StatusBadRequest, code: "RESULT_INPUT", change: func(body map[string]any, _ *actionsResultsRig) { body["comparison_head"] = "" }},
		{name: "A4 unadmitted branch dispatch sends no selection", event: "workflow_dispatch", want: http.StatusForbidden, code: "RUN_EVENT_REFUSED"},
		// Only the relay sends: the changes job that wrote the snapshot, and any other job of ci.yaml,
		// is refused, whatever the snapshot it sends.
		{name: "R3 the changes job's own report", event: "pull_request", sender: "changes", want: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS"},
		{name: "R3 another job of ci.yaml", event: "merge_group", sender: "go-checks", want: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS"},
		// The producer as GitHub records the check run the snapshot names.
		{name: "R3 a snapshot of another run", event: "pull_request", want: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS", change: changesJob(func(job *specJobAnswer) { job.runID = targetProbeRun + 1 })},
		{name: "R3 a snapshot of another attempt of the same run", event: "merge_group", want: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS", change: changesJob(func(job *specJobAnswer) { job.attempt = 2 })},
		{name: "R3 a snapshot of another head", event: "pull_request", want: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS", change: changesJob(func(job *specJobAnswer) { job.headSHA = actionsOtherCommit })},
		{name: "R3 a job whose check_run_url names another check run", event: "pull_request", want: http.StatusForbidden, code: "CHECK_RUN_NOT_THE_RUNS", change: changesJob(func(job *specJobAnswer) { job.checkRun = targetRelayCheckRun })},
		{name: "R3 a check run GitHub records no job of", event: "pull_request", want: http.StatusForbidden, code: "CHECK_RUN_NOT_SHOWN", change: func(_ map[string]any, rig *actionsResultsRig) {
			delete(rig.github.jobs, targetChangesCheckRun)
		}},
		{name: "R3 a snapshot that names another job", event: "pull_request", want: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS", change: func(body map[string]any, rig *actionsResultsRig) {
			rig.github.jobs[actionsOwnCheckRun] = specJobAnswer{runID: targetProbeRun, attempt: 1, checkRun: actionsOwnCheckRun, name: "go-checks", headSHA: actionsPullHead}
			body["producer"] = map[string]any{"job": "go-checks", "check_run_id": actionsOwnCheckRun, "run_id": targetProbeRun, "run_attempt": 1}
		}},
		{name: "R3 a snapshot whose words name changes while GitHub records another job", event: "merge_group", want: http.StatusConflict, code: "CHECK_NOT_THIS_JOBS", change: changesJob(func(job *specJobAnswer) { job.name = "go-checks" })},
		{name: "R3 a snapshot whose producer names no check run", event: "pull_request", want: http.StatusBadRequest, code: "RESULT_INPUT", change: func(body map[string]any, _ *actionsResultsRig) {
			body["producer"] = map[string]any{"job": "changes", "run_id": targetProbeRun, "run_attempt": 1}
		}},
		{name: "R3 a snapshot that names no producer", event: "pull_request", want: http.StatusBadRequest, code: "RESULT_INPUT", change: func(body map[string]any, _ *actionsResultsRig) {
			delete(body, "producer")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			head, tree, ref := actionsPullHead, actionsMergeCommit, "refs/pull/7706/merge"
			comparison := ""
			if row.event == "merge_group" || row.event == "workflow_dispatch" {
				head, tree, ref = actionsQueueCommit, actionsQueueCommit, actionsQueueRef
				comparison = actionsOtherCommit
			} else if row.event == "pull_request_review" {
				head, tree, ref = actionsReviewHead, actionsReviewMerge, "refs/pull/7753/merge"
			}
			if row.event == "workflow_dispatch" {
				ref = "refs/heads/feature"
			}
			rig.github.parents[tree] = []string{actionsScheduleCommit, head}
			rig.github.compares["main..."+actionsScheduleCommit] = "behind"
			rig.github.compares["main..."+actionsOtherCommit] = "behind"
			rig.github.compares[actionsOtherCommit+"..."+tree] = "ahead"
			rig.github.mergeBases = map[string]string{actionsOtherCommit + "..." + tree: actionsScheduleCommit}
			sender := row.sender
			if sender == "" {
				sender = "selection-report"
			}
			token := selectionTokenOf(t, rig, sender, row.event, ref, tree, head)
			body := selectionBody(head, tree, actionsScheduleCommit, comparison)
			if row.change != nil {
				row.change(body, rig)
			}
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
			if response.Code != row.want {
				t.Fatalf("selection status=%d body=%s, want %d", response.Code, response.Body.String(), row.want)
			}
			if row.code != "" {
				if code, _ := refusalOf(t, response); code != row.code {
					t.Fatalf("refusal code=%q, want %q: %s", code, row.code, response.Body.String())
				}
			}
			rows := countRows(t, rig.database, "select count(*) from ci_selection_reports")
			wantRows := int64(0)
			if row.want == http.StatusCreated {
				wantRows = 1
			}
			if rows != wantRows {
				t.Fatalf("refused selection left %d headers, want %d", rows, wantRows)
			}
			if row.want == http.StatusCreated {
				var storedHead, storedTree, storedBase, storedComparison string
				var encoded []byte
				var selected bool
				err := rig.database.Pool.QueryRow(t.Context(), `select h.commit_sha,h.header->>'tested_tree',h.base_sha,coalesce(h.header->>'comparison_head',''),r.selected,h.header from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id`).Scan(&storedHead, &storedTree, &storedBase, &storedComparison, &selected, &encoded)
				if err != nil {
					t.Fatal(err)
				}
				if storedHead != head || storedTree != tree || storedBase != actionsScheduleCommit || storedComparison != comparison || selected {
					t.Fatalf("comparison provenance changed: head=%s tree=%s base=%s comparison=%s selected=%t", storedHead, storedTree, storedBase, storedComparison, selected)
				}
				var header citarget.Header
				if err := json.Unmarshal(encoded, &header); err != nil {
					t.Fatal(err)
				}
				relay := rig.github.checkRuns[targetRelayCheckRun]
				producer := rig.github.jobs[targetChangesCheckRun]
				if header.Job != selectionRelayJob || header.JobName != relay.name || header.CheckRunID != targetRelayCheckRun ||
					header.ProducerJob != selectionProducerJob || header.ProducerCheckRunID != producer.checkRun ||
					header.RunID != targetProbeRun || header.RunID != producer.runID || header.RunAttempt != 1 || header.RunAttempt != producer.attempt {
					t.Fatalf("verified relay or producer identity lost: %s, want relay mapped job=%q GitHub name=%q check_run_id=%d, producer mapped job=%q (GitHub name %q) check_run_id=%d, shared run=%d attempt=%d",
						encoded, selectionRelayJob, relay.name, targetRelayCheckRun, selectionProducerJob, producer.name, producer.checkRun, producer.runID, producer.attempt)
				}
			}
		})
	}
}
