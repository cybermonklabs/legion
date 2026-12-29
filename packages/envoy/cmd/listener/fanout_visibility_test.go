package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

func TestSlackWaitsForAReadablePrivateList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		known bool
		age   time.Duration
		want  frameAction
	}{
		{"unreadable", false, 0, frameGiveBack},
		{"older_than_60_seconds", true, 61 * time.Second, frameGiveBack},
		{"current", true, 0, framePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			list := newPrivateProjects(nil, nil)
			now := time.Unix(1_800_000_000, 0)
			list.now = func() time.Time { return now }
			list.view.Store(&privateProjectsView{known: row.known, readAt: now.Add(-row.age), projects: []string{"PRIV"}})
			const subject = "notifications.slack.G01234567.message"
			data := []byte(`{"source":"slack","topic":"notifications.slack.G01234567.message","payload":"private channel text"}`)
			scope := messageScope("ses_reader", bus.SessionMessage{Subject: subject, Data: data})
			if projects, unread := privateFrameProjects(scope); unread != "" || len(projects) != 0 {
				t.Fatalf("Slack fixture names projects %v, %q; want no independently permitted project", projects, unread)
			}
			got := privateFrameVerdict(sessionScope{known: true, projects: []string{"INFRA"}}, list.current, scope)
			if got.action != row.want || got.reason != "" {
				t.Fatalf("Slack with %s private list: action %d, reason %q; want action %d without a refusal", row.name, got.action, got.reason, row.want)
			}
		})
	}
}

func TestRoleForwardUsesTheStoredClaim(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "legion-infra-infra-8633-reviewer"
	claimRoleWith(t, harness, "ses_holder", role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	for _, row := range []struct {
		name, subject, topic string
		want                 bool
	}{
		{"same", "notifications.role.INFRA." + role, "notifications.role.INFRA." + role, true},
		{"old_topic", "notifications.role.INFRA." + role, "notifications.role." + role, true},
		{"old_subject", "notifications.role." + role, "notifications.role.INFRA." + role, true},
		{"other_role", "notifications.role.INFRA.other", "notifications.role." + role, false},
		{"wrong_project", "notifications.role.PRIV." + role, "notifications.role." + role, false},
		{"agent_topic", "notifications.role.INFRA." + role, "notifications.agent.ses_holder", false},
		{"team_subject", "notifications.team.alerts", "notifications.role." + role, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := listenerTestEnvelope(row.topic, "stored-role-"+row.name)
			item.SourceSession = "ses_sender"
			before, _ := bodySeriesValue(metricsBody(t, harness), `test_messages_delivered{delivery_status="skipped"}`)
			got, ok := resolveRoleForward(harness.config, item, row.subject)
			if ok != row.want || ok && got.sessionID != "ses_holder" {
				t.Fatalf("stored claim %s with topic %s: forwarded to %q, %t; want allowed %t", row.subject, row.topic, got.sessionID, ok, row.want)
			}
			if !row.want {
				lines := linesIn(harness.logs.String(), "listener role lane refused a forged topic", map[string]any{
					"event_id": item.EventID, "subject": row.subject, "reason": "forged_topic",
				})
				after, _ := bodySeriesValue(metricsBody(t, harness), `test_messages_delivered{delivery_status="skipped"}`)
				if len(lines) != 1 || after-max(before, 0) != 1 {
					t.Fatalf("forged stored claim: logged %d, skipped %g; want one each", len(lines), after-max(before, 0))
				}
			}
		})
	}
}

func TestProjectRoleAndBareRoleNameDifferentClaims(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ role, project, key string }{
		{"PRIV.lead-reviewer", "PRIV", "PRIV.lead-reviewer"},
		{"lead-reviewer", "_", "lead-reviewer"},
	} {
		got, err := contracts.RoleClaimOf(row.role)
		if err != nil || got.Project != row.project || got.Key != row.key {
			t.Fatalf("RoleClaimOf(%q) = %+v, %v; want project %s, key %s", row.role, got, err, row.project, row.key)
		}
	}
}
