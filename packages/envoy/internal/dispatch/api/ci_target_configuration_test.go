package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func targetConfigurationRows(t *testing.T) {
	t.Helper()
	for _, row := range []struct {
		name, reportConfig, selectionConfig, secondConfig, want string
		base, plainFailure, selected, twoLinks, noSelector      bool
	}{
		{name: "configuration exact race at head", reportConfig: "race", want: "pass"},
		{name: "configuration plain-only head does not prove race", want: "no_result"},
		{name: "configuration race pass cannot hide plain failure", reportConfig: "race", plainFailure: true, want: "fail"},
		{name: "configuration superset is not exact race", reportConfig: "race natslive", want: "no_result"},
		{name: "configuration race nonselection and race base", base: true, selectionConfig: "race", reportConfig: "race", want: "pass"},
		{name: "configuration plain base does not prove race", base: true, selectionConfig: "race", want: "no_result"},
		{name: "configuration plain nonselection cannot borrow race", base: true, reportConfig: "race", want: "no_result"},
		{name: "configuration row 8 two race links to race pass", base: true, twoLinks: true, selectionConfig: "race", secondConfig: "race", reportConfig: "race", want: "pass"},
		{name: "configuration row 9 two race links to plain-only pass", base: true, twoLinks: true, selectionConfig: "race", secondConfig: "race", want: "no_result"},
		{name: "configuration row 10 second link plain cannot borrow race", base: true, twoLinks: true, selectionConfig: "race", reportConfig: "race", want: "no_result"},
		{name: "configuration row 11 no selector preserves R1 plain pass", noSelector: true, want: "pass"},
		{name: "configuration held-back race target remains selected", base: true, selectionConfig: "race", reportConfig: "race", selected: true, want: "no_result"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newActionsResultsRig(t)
			selectors, wantSelector := `ci_config="race"`, "race"
			if row.noSelector {
				selectors, wantSelector = "", ""
			}
			issue := issueOfProject(t, rig.handler, actionsProject, "Exact declared configuration", ciCheckBlock("target", `ci_target="//example:checks_test" negative_control="Fail the configured target." `+selectors))
			writeHead(t, rig.database, actionsRepository, 1, actionsPullHead, "open", issue)
			post := func(commit, configuration, status string) {
				t.Helper()
				body := completeTargetReportBody(commit)
				body["configuration"] = configuration
				body["records"].([]any)[0].(map[string]any)["status"] = status
				body["summaries"].([]any)[0].(map[string]any)["status"] = status
				changes := []func(map[string]any){workflowRefs(actionsCIWorkflowPath)}
				if commit == actionsScheduleCommit {
					changes = []func(map[string]any){scheduledRun}
				}
				response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-targets", body, rig.actionsToken(t, actionsProbeOwnClaims, changes...))
				if response.Code != http.StatusCreated {
					t.Fatalf("write %q target at %s: %d %s", configuration, commit, response.Code, response.Body.String())
				}
			}
			commit := actionsPullHead
			if row.base {
				commit = actionsScheduleCommit
			}
			post(commit, row.reportConfig, "PASSED")
			if row.plainFailure {
				post(actionsPullHead, "", "FAILED")
			}
			if row.twoLinks {
				postTargetSelection(t, rig, targetLink{head: actionsPullHead, base: actionsQueueCommit, configuration: row.selectionConfig, tags: []string{}, checkRun: 146600000001})
				postTargetSelection(t, rig, targetLink{head: actionsQueueCommit, base: actionsScheduleCommit, configuration: row.secondConfig, tags: []string{}, checkRun: 146600000002})
			} else if row.base {
				rig.github.parents[actionsMergeCommit] = []string{actionsScheduleCommit, actionsPullHead}
				rig.github.compares["main..."+actionsScheduleCommit] = "behind"
				body := selectionBody(actionsPullHead, actionsMergeCommit, actionsScheduleCommit, "")
				body["configuration"] = row.selectionConfig
				if row.selected {
					body["reached"], body["not_selected"] = []string{"//example:checks_test"}, []string{}
				}
				token := targetChangesToken(t, rig, "pull_request", "refs/pull/7706/merge", actionsMergeCommit, actionsPullHead)
				response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/projects/"+actionsProject+"/ci-selections", body, token)
				if response.Code != http.StatusCreated {
					t.Fatalf("write configuration selection: %d %s", response.Code, response.Body.String())
				}
			}
			response := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil)
			if response.Code != http.StatusOK {
				t.Fatalf("read configured target: %d %s", response.Code, response.Body.String())
			}
			answer := decodeBody[issueCheckResults](t, response)
			if len(answer.Checks) != 1 || answer.Checks[0].CI == nil || answer.Checks[0].CI.State != row.want {
				t.Fatalf("configured result: %s, want %s", response.Body.String(), row.want)
			}
			check := answer.Checks[0]
			if check.CIConfig != wantSelector || !strings.Contains(check.CI.Line, actionsPullHead) {
				t.Fatalf("selector or current-head provenance lost: %s", response.Body.String())
			}
			if (check.PassStands.Answer == "yes") != (row.want == "pass") {
				t.Fatalf("configuration pass-stands disagrees: %s", response.Body.String())
			}
			if row.base && row.want == "pass" {
				immediate := actionsScheduleCommit
				if row.twoLinks {
					immediate = actionsQueueCommit
				}
				if check.CI.SelectionBase != immediate || check.CI.SourceCommit != actionsScheduleCommit ||
					!strings.Contains(check.CI.Line, immediate) || !strings.Contains(check.CI.Line, actionsScheduleCommit) {
					t.Fatalf("configured base provenance lost: %+v", check.CI)
				}
			}
		})
	}
}

func targetConfigurationCreationRows(t *testing.T) {
	t.Helper()
	t.Run("configuration row 12 reader release refuses configuration creation", func(t *testing.T) {
		handler, _, _ := newTestServer(t, testServerOptions{})
		issue := createInteractionIssue(t, handler, "CFG", "Reader-only configuration selector", "A spec\n")
		id := func() string {
			restore := pmdoc.CreateStagedForTest()
			defer restore()
			return uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciCheckBlock("target", `ci_target="//example:checks_test" negative_control="Fail the target."`)).Artifact.ID
		}()
		before := documentMarkdown(t, handler, id)
		configured := strings.Replace(before, `ci_target=`, `ci_config="race" ci_target=`, 1)
		// The replacement carries ci_target from the stored document, so ci_config is the one
		// selector it creates. A new document creates both, and the refusal names the first one the
		// check declares, ci_target.
		requireMarkdownRefused(t, uploadVerification(t, handler, issue.Key, configured), "configuration before creation is enabled", "ci_config")
		requireMarkdownRefused(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "configured.md", "content": configured,
		}, "alice"), "a new configured document before creation is enabled", "ci_target")
		if after := documentMarkdown(t, handler, id); after != before {
			t.Fatalf("reader-release refusal changed the document: %q, want %q", after, before)
		}
	})
}
