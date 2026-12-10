package api

import (
	"net/http"
	"strconv"
	"testing"
)

const targetChangesCheckRun int64 = 146500009991

func targetChangesToken(t *testing.T, rig *actionsResultsRig, event, ref, testedTree, head string) string {
	t.Helper()
	workflow := rig.github.workflows[testedTree][actionsCIWorkflowPath]
	rig.github.workflows[testedTree][actionsCIWorkflowPath] = workflow + "\n  changes:\n    runs-on: ubuntu-latest\n    steps:\n      - run: bazel/bazel-select.sh answer\n"
	rig.github.checkRuns[targetChangesCheckRun] = specCheckRunAnswer{name: "changes", headSHA: head}
	changes := []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}
	if event != "pull_request" {
		changes = []func(map[string]any){eventRun(event, ref, testedTree, targetChangesCheckRun)}
	}
	changes = append(changes, func(claims map[string]any) { claims["check_run_id"] = strconv.FormatInt(targetChangesCheckRun, 10) })
	return rig.actionsToken(t, actionsProbeOwnClaims, changes...)
}

func selectionBody(commit, tree, base, comparison string) map[string]any {
	return map[string]any{"commit": commit, "tested_tree": tree, "base": base, "comparison_head": comparison, "configuration": "ci", "universe": []any{map[string]any{"label": "//example:checks_test", "tags": []string{}}}, "reached": []string{}, "not_selected": []string{"//example:checks_test"}}
}

func selectionRecordedComparisonRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, event string
		want        int
		change      func(map[string]any, *actionsResultsRig)
	}{
		{name: "A1 exact tested first parent", event: "pull_request", want: http.StatusCreated},
		{name: "A1 caller-selected head", event: "pull_request", want: http.StatusForbidden, change: func(body map[string]any, _ *actionsResultsRig) { body["commit"] = actionsOtherCommit }},
		{name: "A1 caller-selected tested tree", event: "pull_request", want: http.StatusForbidden, change: func(body map[string]any, _ *actionsResultsRig) { body["tested_tree"] = actionsOtherCommit }},
		{name: "A1 older ancestor is not the PR comparison", event: "pull_request", want: http.StatusForbidden, change: func(body map[string]any, _ *actionsResultsRig) { body["base"] = actionsOtherCommit }},
		{name: "A2 recorded merge-group comparison", event: "merge_group", want: http.StatusCreated},
		{name: "A2 wrong comparison history", event: "merge_group", want: http.StatusForbidden, change: func(_ map[string]any, rig *actionsResultsRig) {
			rig.github.compares["main..."+actionsOtherCommit] = "diverged"
		}},
		{name: "A2 wrong merge base despite valid history", event: "merge_group", want: http.StatusForbidden, change: func(body map[string]any, _ *actionsResultsRig) { body["base"] = actionsReviewMainCommit }},
		{name: "A2 missing recorded comparison", event: "merge_group", want: http.StatusBadRequest, change: func(body map[string]any, _ *actionsResultsRig) { body["comparison_head"] = "" }},
		{name: "A4 unadmitted branch dispatch sends no selection", event: "workflow_dispatch", want: http.StatusForbidden},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			head, tree, ref := actionsPullHead, actionsMergeCommit, "refs/pull/7706/merge"
			comparison := ""
			if row.event != "pull_request" {
				head, tree, ref = actionsQueueCommit, actionsQueueCommit, actionsQueueRef
				comparison = actionsOtherCommit
			}
			if row.event == "workflow_dispatch" {
				ref = "refs/heads/feature"
			}
			rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
			rig.github.compares["main..."+actionsScheduleCommit] = "behind"
			rig.github.compares["main..."+actionsOtherCommit] = "behind"
			rig.github.compares[actionsOtherCommit+"..."+tree] = "ahead"
			rig.github.mergeBases = map[string]string{actionsOtherCommit + "..." + tree: actionsScheduleCommit}
			body := selectionBody(head, tree, actionsScheduleCommit, comparison)
			if row.change != nil {
				row.change(body, rig)
			}
			token := targetChangesToken(t, rig, row.event, ref, tree, head)
			response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
			if response.Code != row.want {
				t.Fatalf("selection status=%d body=%s, want %d", response.Code, response.Body.String(), row.want)
			}
			var rows int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from ci_selection_reports`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			wantRows := 0
			if row.want == http.StatusCreated {
				wantRows = 1
			}
			if rows != wantRows {
				t.Fatalf("refused selection left %d headers, want %d", rows, wantRows)
			}
			if row.want == http.StatusCreated {
				var storedHead, storedTree, storedBase, storedComparison string
				var selected bool
				err := rig.database.Pool.QueryRow(t.Context(), `select h.commit_sha,h.header->>'tested_tree',h.base_sha,coalesce(h.header->>'comparison_head',''),r.selected from ci_selection_reports h join ci_selection_rows r on r.report_id=h.id`).Scan(&storedHead, &storedTree, &storedBase, &storedComparison, &selected)
				if err != nil {
					t.Fatal(err)
				}
				if storedHead != head || storedTree != tree || storedBase != actionsScheduleCommit || storedComparison != comparison || selected {
					t.Fatalf("comparison provenance changed: head=%s tree=%s base=%s comparison=%s selected=%t", storedHead, storedTree, storedBase, storedComparison, selected)
				}
			}
		})
	}
}
