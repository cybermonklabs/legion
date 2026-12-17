package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

// A workflow run topic is one whose every subject is a run's: a run's own subject in either
// family, and a wildcard over runs alone. A topic that also matches other events, a whole
// repository's or one with a wildcard where the family is named, and every other GitHub family,
// are not.
func TestAWorkflowRunTopicNamesRunsAlone(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]bool{
		controllerWatchedRun:                  true,
		controllerCIRun:                       true,
		controllerAllRuns:                     true,
		"notifications.github.*.*.workflow.>": true,
		"notifications.github.acme.*.default_branch.workflow.nightly_yaml.completed.*": true,
		"notifications.github.acme.widgets.>":                                          false,
		"notifications.github.acme.widgets.*.workflow.>":                               false,
		"notifications.github.>":                                                       false,
		controllerLockPush:                                                             false,
		"notifications.github.acme.widgets.job.7.completed":                            false,
		"notifications.github.acme.widgets.pr.42":                                      false,
		"notifications.dispatch.issue.ACME.ACME-7.>":                                   false,
	} {
		if got := workflowRunTopic(topic); got != want {
			t.Errorf("workflowRunTopic(%q) = %t, want %t", topic, got, want)
		}
	}
}

// A Legion controller role is read from a role claim key in either form; an issue role, a lead
// role and a role that only ends like a controller's are none.
func TestAHeldControllerRoleIsReadInEitherForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		held []string
		want string
	}{
		{[]string{"legion-acme-controller"}, "legion-acme-controller"},
		{[]string{"ACME.legion-acme-controller"}, "legion-acme-controller"},
		{[]string{"lead-reviewer", "legion-acme-acme-7-architect", "legion-bet-controller"}, "legion-bet-controller"},
		{[]string{"legion-acme-acme-7-architect", "lead-reviewer", "PRIV.ops-controller", "legion--controller"}, ""},
		{nil, ""},
	} {
		if got := heldControllerRole(tc.held); got != tc.want {
			t.Errorf("heldControllerRole(%q) = %q, want %q", tc.held, got, tc.want)
		}
	}
}

// rolesAnswer answers RolesHeldBy with roles and err, and counts the reads.
type rolesAnswer struct {
	roles []string
	err   error
	reads int
}

func (r *rolesAnswer) RolesHeldBy(string) ([]string, error) {
	r.reads++
	return r.roles, r.err
}

// A plan with no workflow run topic reads no role and is left as it is; one with such a topic,
// whose roles cannot be read, is the read's error rather than a plan stored with the topic; and a
// controller's plan loses each run topic, which the plan's Withheld names beside what an earlier
// hold withheld.
func TestWithholdingControllerRunsReadsRolesOnlyForARunTopic(t *testing.T) {
	t.Parallel()
	plain := store.InterestPlan{Topics: []string{controllerLockPush}}
	roles := &rolesAnswer{err: errors.New("the role claim view cannot be served")}
	if got, held, err := withholdControllerRuns(roles, "ses_c", plain); err != nil || held.role != "" || !slices.Equal(got.Topics, plain.Topics) || roles.reads != 0 {
		t.Fatalf("a plan with no run topic: %+v, %+v, %v after %d role reads; want it as it was, with no read", got, held, err, roles.reads)
	}
	runs := store.InterestPlan{Topics: []string{controllerCIRun, controllerLockPush}, Withheld: []string{"notifications.github.other.repo.pr.1"}}
	if _, _, err := withholdControllerRuns(roles, "ses_c", runs); err == nil || !errors.Is(err, roles.err) {
		t.Fatalf("a plan with a run topic whose roles cannot be read answered %v, want the read's error", err)
	}
	roles = &rolesAnswer{roles: []string{"legion-acme-controller"}}
	got, held, err := withholdControllerRuns(roles, "ses_c", runs)
	if err != nil || held.role != "legion-acme-controller" || !slices.Equal(held.topics, []string{controllerCIRun}) {
		t.Fatalf("a controller's plan: %+v, %v; want %s withheld for legion-acme-controller", held, err, controllerCIRun)
	}
	if !slices.Equal(got.Topics, []string{controllerLockPush}) || !slices.Equal(got.Withheld, []string{"notifications.github.other.repo.pr.1", controllerCIRun}) {
		t.Fatalf("a controller's plan is %+v, want topics [%s] and the earlier hold's withheld topic kept", got, controllerLockPush)
	}
	if !slices.Equal(runs.Topics, []string{controllerCIRun, controllerLockPush}) || len(runs.Withheld) != 1 {
		t.Fatalf("the plan handed in changed to %+v, want it untouched", runs)
	}
}

// The GitHub topics the rows below register: a watched workflow's default-branch subject, the one
// a Legion controller of an earlier release follows for its role when its daemon names watched
// workflows; a workflow's own subject; a topic over every default-branch workflow of a
// repository; and a push to a branch, which is no workflow run.
var (
	controllerWatchedRun = contracts.GithubDefaultBranchWorkflowSubject("acme", "widgets", "nightly.yaml", "completed", "schedule")
	controllerCIRun      = contracts.GithubWorkflowSubject("acme", "widgets", "ci.yaml", "completed")
	controllerAllRuns    = contracts.GithubRepositoryPrefix("acme", "widgets") + ".default_branch.workflow.>"
	controllerLockPush   = contracts.GithubRepositoryPrefix("acme", "widgets") + ".push.branch.spec-locks"
)

// workflowRunTopics are the workflow run topics among them.
var workflowRunTopics = []string{controllerWatchedRun, controllerCIRun, controllerAllRuns}

// requireWarnedOf fails the test unless warnings name each of withheld, and none names kept.
func requireWarnedOf(t *testing.T, warnings []string, withheld []string, kept string) {
	t.Helper()
	for _, topic := range withheld {
		if !slices.ContainsFunc(warnings, func(warning string) bool { return strings.HasPrefix(warning, topic+" ") }) {
			t.Errorf("warnings %q name no withheld topic %s", warnings, topic)
		}
	}
	if slices.ContainsFunc(warnings, func(warning string) bool { return strings.HasPrefix(warning, kept+" ") }) {
		t.Errorf("warnings %q name %s, which the session still follows", warnings, kept)
	}
}

// A session that holds a Legion controller role, in either form of its name, follows no GitHub
// workflow run topic: the listener keeps each out of the session's consumer filter and its stored
// row, and its answer names each, so a run published there reaches the controller on no path. A
// push to a branch the session registered beside them is followed. This holds whoever put the
// topic on the registration: a plugin of an earlier release that follows a watched workflow for
// the controller role, which a daemon before the alert route still names to it, a deployment's
// role topics, or the session's own subscription.
func TestASessionHoldingAControllerRoleFollowsNoGitHubWorkflowRun(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"legion-acme-controller", "ACME.legion-acme-controller"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			const sessionID = "ses_controller_runs"
			claimRoles(t, rig.harness.registry, sessionID, role)

			answer := rig.subscribe(t, consumerRegistration(sessionID, "e", append(slices.Clone(workflowRunTopics), controllerLockPush)...))

			want := []string{"notifications.agent.*." + sessionID, contracts.LegacyAgentSubject(sessionID), controllerLockPush}
			slices.Sort(want)
			if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
				t.Fatalf("consumer filters %v, want %v: a controller follows no workflow run", got, want)
			}
			stored, err := rig.harness.registry.Get(context.Background(), sessionID)
			if err != nil {
				t.Fatalf("read the stored interest row: %v", err)
			}
			if slices.ContainsFunc(stored.Topics, func(topic string) bool { return slices.Contains(workflowRunTopics, topic) }) || !slices.Contains(stored.Topics, controllerLockPush) {
				t.Fatalf("stored topics %v, want %s and no workflow run topic", stored.Topics, controllerLockPush)
			}
			requireWarnedOf(t, answer.Warnings, workflowRunTopics, controllerLockPush)

			rig.store(t, controllerWatchedRun)
			rig.store(t, controllerCIRun)
			rig.store(t, controllerLockPush)
			rig.awaitPending(t, sessionID, 1)
		})
	}
}

// A controller's stored row that already holds a workflow run topic, which a registration made
// before the session held the role stored, loses it at the session's first registration once it
// holds the role, a heartbeat whose body names the topic no more among them: a resumed
// controller's row is cleaned as its own body is.
func TestAControllersStoredWorkflowRunTopicIsDroppedAtItsNextRegistration(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_controller_stored_run"
	rig.subscribe(t, consumerRegistration(sessionID, "e", controllerWatchedRun, controllerLockPush))
	if got := rig.filters(t, sessionID); !slices.Contains(got, controllerWatchedRun) {
		t.Fatalf("consumer filters %v before the claim, want %s: a session that holds no controller role follows it", got, controllerWatchedRun)
	}
	claimRoles(t, rig.harness.registry, sessionID, "legion-acme-controller")

	answer := rig.subscribe(t, consumerRegistration(sessionID, "e", controllerLockPush))

	if got := rig.filters(t, sessionID); slices.Contains(got, controllerWatchedRun) || !slices.Contains(got, controllerLockPush) {
		t.Fatalf("consumer filters %v, want %s and not %s", got, controllerLockPush, controllerWatchedRun)
	}
	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row: %v", err)
	}
	if slices.Contains(stored.Topics, controllerWatchedRun) {
		t.Fatalf("stored topics %v, want the row cleaned of %s", stored.Topics, controllerWatchedRun)
	}
	requireWarnedOf(t, answer.Warnings, []string{controllerWatchedRun}, controllerLockPush)
	rig.store(t, controllerWatchedRun)
	rig.store(t, controllerLockPush)
	rig.awaitPending(t, sessionID, 1)
}

// Control: a session that holds a role that is no controller's, an issue architect's, follows
// every workflow run topic it registers, and its answer names none of them.
func TestASessionHoldingNoControllerRoleFollowsTheWorkflowRunsItRegisters(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_architect_runs"
	claimRoles(t, rig.harness.registry, sessionID, "legion-acme-acme-7-architect")

	answer := rig.subscribe(t, consumerRegistration(sessionID, "e", append(slices.Clone(workflowRunTopics), controllerLockPush)...))

	stored, err := rig.harness.registry.Get(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("read the stored interest row: %v", err)
	}
	for _, topic := range append(slices.Clone(workflowRunTopics), controllerLockPush) {
		if !slices.Contains(stored.Topics, topic) {
			t.Fatalf("stored topics %v, want %s", stored.Topics, topic)
		}
	}
	for _, warning := range answer.Warnings {
		if slices.ContainsFunc(workflowRunTopics, func(topic string) bool { return strings.HasPrefix(warning, topic+" ") }) {
			t.Fatalf("warning %q names a workflow run topic of a session that holds no controller role", warning)
		}
	}
	rig.store(t, controllerWatchedRun)
	rig.store(t, controllerCIRun)
	rig.store(t, controllerLockPush)
	rig.awaitPending(t, sessionID, 3)
}
