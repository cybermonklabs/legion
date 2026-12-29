//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
