//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"testing"
)

// B6: a parent's team may not start a child again while something open holds it, whether or not the team sees what holds it.
func TestIndependentAHiddenOpenBlockerHoldsAResumedChild(t *testing.T) {
	told := map[bool]map[string]string{false: {}, true: {}}
	for _, private := range []bool{false, true} {
		rig := provenSessionsRigOn(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject}})
		requireTaken(t, "create PRIV", rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}), http.StatusCreated)
		if private {
			makeProjectPrivateTo(t, rig.database, rig.deps.Events, "PRIV", brokerTestPerson)
		}
		architect := rig.provenSession(t, childStatusArchitect)
		for _, route := range childStatusRoutes {
			root := rig.issue(t, []string{"legion"}, "", "in_progress")
			rig.publishRoles(t, root, architectOf(childStatusArchitect))
			child := rig.issue(t, nil, root, "in_progress")
			holds := createdIssue(t, "file the blocker", rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": "PRIV", "title": "Quartz work", "force": true})).Key
			seedExec(t, rig.database, "the blocker", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, child, holds)
			if parked := route.write(t, rig, architect, child, "backlog", false); parked.Code != http.StatusOK {
				t.Logf("SKIPPED %s: the architect may not park here: %d %.200s", route.name, parked.Code, parked.Body)
				continue
			}
			resumed := route.write(t, rig, architect, child, "todo", false)
			answer := strings.ReplaceAll(resumed.Body.String(), child, "CHILD")
			if resumed.Code != http.StatusForbidden || !strings.Contains(answer, "open dependency") {
				t.Errorf("private %t, %s: the team starts the held child: %d %.300s, want 403 for its open dependency", private, route.name, resumed.Code, answer)
			}
			if private && (strings.Contains(answer, holds) || strings.Contains(answer, "Quartz")) {
				t.Errorf("LEAK %s: %.300s", route.name, answer)
			}
			told[private][route.name] = answer
			seedExec(t, rig.database, "the blocker ends", `update issues set status = 'done', closed_at = now() where key = $1`, holds)
			if freed := route.write(t, rig, architect, child, "todo", false); freed.Code != http.StatusOK {
				t.Errorf("private %t, %s: once the blocker is done the team may not start the child: %d %.300s", private, route.name, freed.Code, freed.Body)
			}
		}
	}
	if len(told[false]) == 0 {
		t.Fatal("VACUOUS: no route let the architect park a child")
	}
	for name, open := range told[false] {
		if told[true][name] != open {
			t.Errorf("%s: %s with the blocker public, %s with it hidden", name, open, told[true][name])
		}
	}
	t.Logf("RESUME %d routes, public and hidden: %v", len(told[false]), told[false])
}
