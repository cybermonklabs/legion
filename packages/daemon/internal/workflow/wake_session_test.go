package workflow

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
)

func TestAMessageStartsARootArchitectWhoseSessionEnded(t *testing.T) {
	t.Parallel()
	const session = "session-architect"
	token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
	role := intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: token}
	for _, tc := range []struct {
		name         string
		report       intake.ListenerWake
		rootTo       string
		state        string
		session      string
		kind, detail string
	}{
		{name: "a role message", report: role, state: "queued", session: session, kind: pods.WakeRoleMessage, detail: token},
		{name: "a message to its session", report: intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: session},
			state: "queued", session: session, kind: pods.WakeAgentMessage, detail: session},
		{name: "a message on a topic it follows", report: intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: session, Topic: "notifications.legion.followed"},
			state: "queued", session: session, kind: pods.WakeFollowedTopic, detail: "notifications.legion.followed"},
		{name: "control: the root moved to backlog", report: role, rootTo: "backlog", state: "queued", session: session},
		{name: "control: the tree lingers after its close", report: role, rootTo: "done", state: "queued", session: session},
		{name: "control: an architect that never launched", report: role, state: "queued"},
		{name: "control: an architect that runs", report: role, state: "working", session: session},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.engine.cfg.Pods = wakePods(t, r.pool)
			r.root(t, phase.Implementing)
			if tc.rootTo != "" {
				r.person(t, "LEGION-208", tc.rootTo)
			}
			if tc.rootTo == "done" {
				lingering(t, r.pool, "LEGION-208")
			}
			seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, tc.state, tc.session)

			mark := lastOutboxID(t, r.pool)
			report := tc.report
			report.At, report.Report = r.clock.now, "report-1"
			r.apply("message-1", report)
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if tc.kind == "" {
				if len(starts) != 0 {
					t.Fatalf("starts of the root after the message = %+v, want none", starts)
				}
				return
			}
			if len(starts) != 1 {
				t.Fatalf("starts of the root after the message = %+v, want the one wake of its architect", starts)
			}
			wake := starts[0]
			if wake.Role != claim.RoleArchitect || wake.WakeKind != tc.kind || wake.WakeDetail != tc.detail || wake.Phase != "" || wake.RetroWake ||
				wake.Task != SessionWakeTask(tc.kind, tc.detail) || !strings.Contains(wake.Task, "Your session ended") || !strings.Contains(wake.Task, tc.detail) {
				t.Fatalf("the wake of the root architect = %+v, want its architect's start of kind %s naming %s, no phase, its task saying the session ended and naming %s",
					wake, tc.kind, tc.detail, tc.detail)
			}

			report.Report = "report-2"
			r.apply("message-2", report)
			if again := startsSince(t, r.pool, "LEGION-208", mark); len(again) != 1 {
				t.Fatalf("starts of the root after a second message while the wake is queued = %+v, want the first wake alone", again)
			}
		})
	}
}
