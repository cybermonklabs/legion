package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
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
			if projects, err := privateFrameProjects(scope); err != nil || len(projects) != 0 {
				t.Fatalf("Slack fixture names projects %v, %v; want no independently permitted project", projects, err)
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
	client := setupPublishTestClient(t)
	state := withPublishRoute(t, budgetRouteDeps(t, client, clocktest.New(time.Now()), "ses_sender"))
	const role = "legion-infra-infra-8633-reviewer"
	claimRoleFor(t, state.registry, state.sessions, "ses_holder", role, nil)
	for _, row := range []struct {
		name, subject, topic string
		want                 bool
	}{
		{"same", "notifications.role.INFRA." + role, "notifications.role.INFRA." + role, true},
		{"old_topic", "notifications.role.INFRA." + role, "notifications.role." + role, true},
		{"old_subject", "notifications.role." + role, "notifications.role.INFRA." + role, true},
		{"other_role", "notifications.role.INFRA.other", "notifications.role." + role, false},
		{"wrong_project", "notifications.role.PRIV." + role, "notifications.role." + role, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			item := listenerTestEnvelope(row.topic, "stored-role-"+row.name)
			item.SourceSession = "ses_sender"
			got, ok := resolveRoleForward(*state.delivery, item, row.subject)
			if ok != row.want || ok && got.sessionID != "ses_holder" {
				t.Fatalf("stored claim %s with topic %s: forwarded to %q, %t; want allowed %t", row.subject, row.topic, got.sessionID, ok, row.want)
			}
		})
	}
}
