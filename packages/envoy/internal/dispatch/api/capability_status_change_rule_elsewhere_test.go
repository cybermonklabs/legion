package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestAStatusChangeOutsideTheRulesProjects asks the capability route about a close with
// include_children of a parent and its child in brokerTestProject, and makes the call: with the
// parent-status rule in no project, and with it in privateTestProject alone, where the call
// cannot meet the rule. Each verdict must be one the call decides.
func TestAStatusChangeOutsideTheRulesProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		projects []string
	}{
		{"the rule in no project", nil},
		{"the rule in another project", []string{privateTestProject}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCapabilityRig(t, testServerOptions{parentStatusRuleProjects: row.projects})
			writer := rig.class(t, "person-broker")
			for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
				response := httptest.NewRecorder()
				twin.handler.ServeHTTP(response, writer.request(t, http.MethodPatch, "/api/v2/issues/"+capabilityPriorityTwo,
					map[string]any{"parent": capabilityTitled}))
				if response.Code != http.StatusOK {
					t.Fatalf("file %s under %s: %d %s", capabilityPriorityTwo, capabilityTitled, response.Code, response.Body)
				}
			}
			targets, policy := map[string]string{"issue": capabilityTitled}, map[string]any{"status": "done", "include_children": true}
			step := oneStep(t, row.name, rig.ask(t, writer, "dispatch_issue_update", targets, policy).answer)
			t.Logf("%s: the step is %+v", row.name, step)
			call := rig.makeCall(t, writer, "dispatch_issue_update", callArguments(targets, policy), nil)
			t.Logf("%s: the call answered %d %s", row.name, call.status, call.body)
			requirePairedWithCall(t, row.name, step, call)
		})
	}
}
