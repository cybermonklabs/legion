//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAReopenThatReadsWhatANewerBuildWroteIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	browser, session := rig.class(t, "browser"), rig.class(t, "person-broker")
	newer := matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: "DOC_NEWER_CONTENT", status: http.StatusConflict}
	for _, row := range []struct {
		name                       string
		approved, requested, newer bool
		want                       matrixWant
	}{
		{name: "an approved document that a newer build then wrote", approved: true, newer: true, want: newer},
		{name: "a document whose approval is asked for, that a newer build then wrote", requested: true, newer: true, want: newer},
		{name: "an approved document that this build then wrote", approved: true, want: wantAllowed()},
		{name: "a document that a newer build wrote and nobody approved", newer: true, want: wantAllowed()},
	} {
		var key string
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			serve := func(what string, class credentialClass, method, path string, body any, status int) *httptest.ResponseRecorder {
				t.Helper()
				response := twin.serve(class.request(t, method, path, body))
				requireTaken(t, row.name+": "+what, response, status)
				return response
			}
			issue := createdIssue(t, row.name, serve("file the issue", browser, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": brokerTestProject, "title": row.name, "spec": "The first text.\n", "force": true}, http.StatusCreated))
			key = issue.Key
			if row.approved {
				serve("approve its document", browser, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
					map[string]any{"state": "approved"}, http.StatusCreated)
			}
			if row.requested {
				serve("ask for its document's approval", session, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
					map[string]any{"summary": "The first text is ready."}, http.StatusCreated)
			}
			serve("close it", browser, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
			insertDeclaredVersion(t, twin.database, issue.PrimaryArtifactID, 2, "The second text.\n", declaredVariant{name: row.name, unknown: row.newer})
		}
		targets, policy := map[string]string{"issue": key}, map[string]any{"status": "todo"}
		step := oneStep(t, row.name, rig.ask(t, session, "dispatch_issue_update", targets, policy).answer)
		if step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code {
			t.Errorf("%s: the check answered %+v, want %s", row.name, step, row.want)
		}
		requireStepAsCall(t, row.name, step, rig.makeCall(t, session, "dispatch_issue_update", callArguments(targets, policy), nil), row.want)
	}
}

func TestAnApprovalBesideAPlanThatANewerBuildWroteIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		newer bool
		want  matrixWant
	}{
		{name: "a plan that a newer build wrote", newer: true, want: wantRuleAtCallAnswering("DOC_NEWER_CONTENT", http.StatusConflict)},
		{name: "a plan that this build wrote", want: wantAllowed()},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			seedExec(t, rig.database, "the spec's approval gate", `update projects set gated_steps = $2 where key = $1`,
				legionProjectOf(rig.issue.Key), []string{model.GatedStepSpec})
			plan := uploadIssueDocument(t, rig.handler, rig.issue.Key, "workflow.md", "The selected plan.\n\n:::plan_task{#work}\nCarry out the work.\n:::\n")
			notes := uploadIssueDocument(t, rig.handler, rig.issue.Key, "notes.md", "Notes that a person approves.")
			wantStatus(t, "select the plan", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
				map[string]any{"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": 1,
					"tasks": []map[string]any{graphTask("work")}}), http.StatusOK)
			if row.newer {
				seedExec(t, rig.database, "the plan as a newer build wrote it", `update artifact_versions set markdown = markdown || $2 where artifact_id = $1 and number = 1`,
					plan.ID, declaredNewerElement)
			}
			step, call := rig.judgedStep(t, rig.class("a session", rig.worker(t, "session-asks")), "POST /api/v2/artifacts/{id}/approval-requests", notes.ID,
				map[string]any{"summary": "The notes are ready."})
			if step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code {
				t.Fatalf("the step is %+v, want %s; its call answered %d %s", step, row.want, call.status, call.body)
			}
			requireStepAsCall(t, row.name, step, call, row.want)
		})
	}
}
