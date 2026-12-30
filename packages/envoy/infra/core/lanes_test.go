package core_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

var webhookListenerGrant func(machineID string) core.Permissions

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
	edge := func(projects ...string) func(string) core.Permissions {
		grant := edgePermissions(t, machine, projects...)
		return func(string) core.Permissions { return grant }
	}
	singleProjectEdge, multiProjectEdge := edge("PRIV"), edge("OTHER", "PRIV")
	for _, row := range []struct {
		name    string
		grant   func(string) core.Permissions
		subject string
		publish bool
	}{
		{"ListenerPermissions may not publish Dispatch's lane", core.ListenerPermissions, dispatch, false},
		{"ListenerPermissions may publish a role lane", core.ListenerPermissions, role, true},
		{"ListenerHostPermissions may not publish Dispatch's lane", core.ListenerHostPermissions, dispatch, false},
		{"ListenerHostPermissions may publish a role lane", core.ListenerHostPermissions, role, true},
		{"HostPermissions may not publish Dispatch's lane", core.HostPermissions, dispatch, false},
		{"HostPermissions may publish a role lane", core.HostPermissions, role, true},
		{"a single-project edge may not publish Dispatch's lane", singleProjectEdge, dispatch, false},
		{"a multi-project edge may not publish Dispatch's lane", multiProjectEdge, dispatch, false},
		{"DispatchPermissions may publish Dispatch's lane", core.DispatchPermissions, dispatch, true},
		{"the webhook listener's grant may publish GitHub's lane", webhookListenerGrant, github, true},
		{"the webhook listener's grant may not publish Dispatch's lane", webhookListenerGrant, dispatch, false},
		{"ListenerPermissions may not publish GitHub's lane", core.ListenerPermissions, github, false},
		{"ListenerHostPermissions may not publish GitHub's lane", core.ListenerHostPermissions, github, false},
		{"a single-project edge may not publish GitHub's lane", singleProjectEdge, github, false},
		{"a multi-project edge may not publish GitHub's lane", multiProjectEdge, github, false},
		{"DispatchPermissions may publish GitHub's lane, where it publishes its CI repair messages", core.DispatchPermissions, github, true},
		{"DispatchPermissions may publish a repository's CI repair subject", core.DispatchPermissions, repair, true},
		{"ListenerPermissions may not publish a repository's CI repair subject", core.ListenerPermissions, repair, false},
		{"HostPermissions may not publish a repository's CI repair subject", core.HostPermissions, repair, false},
		{"HostPermissions may not publish GitHub's lane", core.HostPermissions, github, false},
		{"DispatchPermissions may not publish the resume lane", core.DispatchPermissions, resume, false},
		{"DispatchPermissions may publish the kept lane, which Dispatch publishes", core.DispatchPermissions, kept, true},
		{"DispatchPermissions may publish the wake topic, which Dispatch publishes", core.DispatchPermissions, wake, true},
		{"DispatchPermissions may publish a session's agent subject, on which Dispatch queues a person's message", core.DispatchPermissions, agent, true},
		{"ListenerPermissions may publish the resume lane", core.ListenerPermissions, resume, true},
		{"ListenerPermissions may publish the kept lane", core.ListenerPermissions, kept, true},
		{"ListenerHostPermissions may publish the resume lane", core.ListenerHostPermissions, resume, true},
		{"ListenerHostPermissions may publish the kept lane", core.ListenerHostPermissions, kept, true},
		{"ListenerPermissions may not publish the CI lane", core.ListenerPermissions, ci, false},
		{"ListenerHostPermissions may not publish the CI lane", core.ListenerHostPermissions, ci, false},
		{"HostPermissions may not publish the CI lane", core.HostPermissions, ci, false},
		{"HostPermissions may not publish a public project's wake", core.HostPermissions, "notifications.legion.infra.wake", false},
		{"HostPermissions may not publish a private project's wake", core.HostPermissions, "private.INFRA.notifications.legion.infra.wake", false},
		{"HostPermissions may not publish the wake that a private project's daemon reads", core.HostPermissions, "private.INFRA.notifications.legion.wake", false},
		{"HostPermissions may publish the shared wake topic", core.HostPermissions, wake, true},
		{"ListenerPermissions may publish the wake that a private project's daemon reads", core.ListenerPermissions, "private.INFRA.notifications.legion.wake", true},
		{"ListenerPermissions may not publish a private project's events", core.ListenerPermissions, "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-1.comment.created", false},
		{"DispatchPermissions may publish the wake that a private project's daemon reads", core.DispatchPermissions, "private.INFRA.notifications.legion.wake", true},
		{"a multi-project edge may not publish the wake that a private project's daemon reads", multiProjectEdge, "private.PRIV.notifications.legion.wake", false},
		{"a single-project edge may not publish the CI lane", singleProjectEdge, ci, false},
		{"a multi-project edge may not publish the CI lane", multiProjectEdge, ci, false},
		{"DispatchPermissions may publish the CI lane, which its set keeps open", core.DispatchPermissions, ci, true},
		{"the webhook listener's grant may publish the CI lane", webhookListenerGrant, ci, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.grant == nil {
				t.Fatal("core has no grant for the listener that receives GitHub's webhook")
			}
			rules := row.grant(machine).Publish
			if got := publishes(rules, row.subject); got != row.publish {
				t.Fatalf("publishes %s = %t, want %t (publish deny %q)", row.subject, got, row.publish, rules.Deny)
			}
		})
	}
}
