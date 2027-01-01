//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type ManagementProject struct {
	Name    string
	Serving TestServerOptions
}

var (
	ListedProject = ManagementProject{Name: "a project the parent-status rule lists, with issue-create enforcement off",
		Serving: TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject}, IssueCreateScope: false}}
	UnlistedProject = ManagementProject{Name: "a project the parent-status rule does not list, with issue-create enforcement off",
		Serving: TestServerOptions{IssueCreateScope: false}}
	ManagementProjects = []ManagementProject{ListedProject, UnlistedProject}
)

func UnprovenArchitect(rig *LegionStatusRig) apitest.ManagementWriter {
	return apitest.ManagementWriter{Name: "an unproven session naming the architect on the shared token",
		As: apitest.LegionCredential{Send: rig.Bearer("agent-token", map[string]any{"kind": "session", "id": apitest.ChildStatusArchitect})}}
}

func (rig RuleRig) RequireStatusRights(t *testing.T, key string) {
	t.Helper()
	var marked bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(payload->'status_rights' = 'true'::jsonb, false)
		from events where issue_key = $1 and type in ('issue.updated', 'issue.closed') order by seq desc limit 1`, key).Scan(&marked); err != nil {
		t.Fatalf("read the last status event of %s: %v", key, err)
	}
	if !marked {
		t.Errorf("the status event of %s has no status_rights", key)
	}
}
