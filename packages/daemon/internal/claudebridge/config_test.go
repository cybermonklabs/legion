package claudebridge

import (
	"strings"
	"testing"
)

func TestAFreshSessionIsTitledByTheRoleAndTheIssueItWorks(t *testing.T) {
	const fresh = "1f0c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	for _, tc := range []struct{ name, role, issue, title, refusal string }{
		{name: "a phase worker", role: "tester", issue: "ACME-2", title: "Legion tester · ACME-2"},
		{name: "a role an issue's plan defines", role: "prober", issue: "ACME-2", title: "Legion prober · ACME-2"},
		{name: "the controller, which works no issue", role: "controller", title: "Legion controller"},
		{name: "a phase worker with no issue", role: "tester", refusal: "LEGION_ROLE and LEGION_ISSUE"},
		{name: "a session with no role", issue: "ACME-2", refusal: "LEGION_ROLE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := []string{"LEGION_ROLE=" + tc.role, "LEGION_ISSUE=" + tc.issue}
			cfg, err := Configure([]string{"claude", "-p", "--session-id=" + fresh}, env)
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("Configure = %+v, %v; want a refusal naming %s", cfg, err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("Configure: %v", err)
			}
			if !cfg.Seed || cfg.Title != tc.title {
				t.Errorf("Configure titled the session %q (fresh %t), want %q", cfg.Title, cfg.Seed, tc.title)
			}
		})
	}
}
