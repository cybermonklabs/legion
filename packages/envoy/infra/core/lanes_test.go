package core_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

func publishes(r core.Rules, subject string) bool {
	matches := func(patterns []string) bool {
		return slices.ContainsFunc(patterns, func(pattern string) bool { return bus.SubjectContains(pattern, subject) })
	}
	return matches(r.Allow) && !matches(r.Deny)
}

func TestOnlyDispatchMayPublishItsLane(t *testing.T) {
	t.Parallel()
	const (
		machine  = "example-host-a"
		dispatch = "notifications.dispatch.issue.X"
		github   = "notifications.github.X"
		ci       = "notifications.ci.acme.widgets.workflow_job"
		role     = "notifications.role.X"
		resume   = "notifications.envoy.resume.X"
		kept     = "notifications.envoy.kept.role.X"
		wake     = "notifications.legion.wake"
		agent    = "notifications.agent.ses_X"
		repair   = "notifications.github.octo-org.octo-repo.ci.repair"
	)
	hubListener := func(id string) core.Permissions { return rendered(t, core.KindListener, id, false) }
	for _, row := range []struct {
		name    string
		grant   func(string) core.Permissions
		subject string
		publish bool
	}{
		{"ListenerPermissions may not publish Dispatch's lane", core.ListenerPermissions, dispatch, false},
		{"ListenerPermissions may publish a role lane", core.ListenerPermissions, role, true},
		{"HostPermissions may not publish Dispatch's lane", core.HostPermissions, dispatch, false},
		{"HostPermissions may publish a role lane", core.HostPermissions, role, true},
		{"DispatchPermissions may publish Dispatch's lane", core.DispatchPermissions, dispatch, true},
		{"the webhook listener's grant may publish GitHub's lane", core.WebhookListenerPermissions, github, true},
		{"the webhook listener's grant may not publish Dispatch's lane", core.WebhookListenerPermissions, dispatch, false},
		{"ListenerPermissions may not publish GitHub's lane", core.ListenerPermissions, github, false},
		{"DispatchPermissions may publish GitHub's lane, where it publishes its CI repair messages", core.DispatchPermissions, github, true},
		{"DispatchPermissions may publish a repository's CI repair subject", core.DispatchPermissions, repair, true},
		{"ListenerPermissions may not publish a repository's CI repair subject", core.ListenerPermissions, repair, false},
		{"HostPermissions may not publish a repository's CI repair subject", core.HostPermissions, repair, false},
		{"HostPermissions may not publish GitHub's lane", core.HostPermissions, github, false},
		{"DispatchPermissions may not publish the resume lane", core.DispatchPermissions, resume, false},
		{"DispatchPermissions may publish the kept lane, which Dispatch publishes", core.DispatchPermissions, kept, true},
		{"DispatchPermissions may publish the wake topic, which Dispatch publishes", core.DispatchPermissions, wake, true},
		{"DispatchPermissions may publish a session's agent subject, on which Dispatch queues a person's message", core.DispatchPermissions, agent, true},
		{"a hub's listener may publish a role lane", hubListener, role, true},
		{"a hub's listener may not publish the resume lane", hubListener, resume, false},
		{"a hub's listener may not publish the kept lane", hubListener, kept, false},
		{"ListenerPermissions may not publish the CI lane", core.ListenerPermissions, ci, false},
		{"HostPermissions may not publish the CI lane", core.HostPermissions, ci, false},
		{"HostPermissions may not publish a public project's wake", core.HostPermissions, "notifications.legion.infra.wake", false},
		{"HostPermissions may not publish a private project's wake", core.HostPermissions, "private.INFRA.notifications.legion.wake", false},
		{"HostPermissions may publish the shared wake topic", core.HostPermissions, wake, true},
		{"DispatchPermissions may publish the CI lane, which its set keeps open", core.DispatchPermissions, ci, true},
		{"the webhook listener's grant may publish the CI lane", core.WebhookListenerPermissions, ci, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rules := row.grant(machine).Publish
			if got := publishes(rules, row.subject); got != row.publish {
				t.Fatalf("publishes %s = %t, want %t (publish deny %q)", row.subject, got, row.publish, rules.Deny)
			}
		})
	}
}
