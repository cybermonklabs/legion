package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

// A default-branch run topic is one whose every subject is a workflow run's default-branch copy:
// one such subject, and a wildcard over them alone. A workflow's own subject, a wildcard over
// those, a topic that also matches other events, a whole repository's or one with a wildcard where
// the family is named, and every other GitHub family, are not.
func TestADefaultBranchRunTopicNamesThatFamilyAlone(t *testing.T) {
	t.Parallel()
	for topic, want := range map[string]bool{
		controllerWatchedRun: true,
		controllerAllRuns:    true,
		"notifications.github.*.*.default_branch.workflow.>":                           true,
		"notifications.github.acme.*.default_branch.workflow.nightly_yaml.completed.*": true,
		controllerCIRun:                                     false,
		"notifications.github.*.*.workflow.>":               false,
		"notifications.github.acme.widgets.workflow.>":      false,
		"notifications.github.acme.widgets.>":               false,
		"notifications.github.acme.widgets.*.workflow.>":    false,
		"notifications.github.>":                            false,
		controllerLockPush:                                  false,
		"notifications.github.acme.widgets.job.7.completed": false,
		"notifications.github.acme.widgets.pr.42":           false,
		"notifications.dispatch.issue.ACME.ACME-7.>":        false,
	} {
		if got := defaultBranchRunTopic(topic); got != want {
			t.Errorf("defaultBranchRunTopic(%q) = %t, want %t", topic, got, want)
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

// A registration that names no role topics (nil): a plan with no default-branch run topic reads no
// role and is left as it is, a workflow's own subject among its topics. One with such a topic
// whose roles cannot be read is left whole too, and what the hold decided names the read's error
// and the topic it kept; one of a session that holds no controller role is left as it is; and a
// controller's plan loses each default-branch run topic, which the plan's Withheld names beside
// what an earlier hold withheld.
func TestWithholdingControllerRunsReadsRolesOnlyForADefaultBranchRun(t *testing.T) {
	t.Parallel()
	plain := store.InterestPlan{Topics: []string{controllerCIRun, controllerLockPush}}
	roles := &rolesAnswer{err: errors.New("the role claim view cannot be served")}
	if got, held := withholdControllerRuns(roles, "ses_c", plain, nil); held.role != "" || len(held.topics) != 0 || held.unread != nil || !slices.Equal(got.Topics, plain.Topics) || roles.reads != 0 {
		t.Fatalf("a plan with no default-branch run topic: %+v, %+v after %d role reads; want it as it was, with no read", got, held, roles.reads)
	}
	runs := store.InterestPlan{Topics: []string{controllerCIRun, controllerLockPush, controllerWatchedRun}, Withheld: []string{"notifications.github.other.repo.pr.1"}}
	got, held := withholdControllerRuns(roles, "ses_c", runs, nil)
	if !errors.Is(held.unread, roles.err) || !slices.Equal(held.topics, []string{controllerWatchedRun}) || len(held.withheld()) != 0 ||
		!slices.Equal(got.Topics, runs.Topics) || !slices.Equal(got.Withheld, runs.Withheld) {
		t.Fatalf("a plan whose roles cannot be read: %+v, %+v; want it whole, with the read's error and %s kept", got, held, controllerWatchedRun)
	}
	roles = &rolesAnswer{roles: []string{"legion-acme-acme-7-architect"}}
	if got, held := withholdControllerRuns(roles, "ses_c", runs, nil); held.role != "" || len(held.topics) != 0 || held.unread != nil || !slices.Equal(got.Topics, runs.Topics) || roles.reads != 1 {
		t.Fatalf("an architect's plan: %+v, %+v after %d role reads; want it as it was, after one read", got, held, roles.reads)
	}
	roles = &rolesAnswer{roles: []string{"legion-acme-controller"}}
	got, held = withholdControllerRuns(roles, "ses_c", runs, nil)
	if held.unread != nil || held.role != "legion-acme-controller" || !slices.Equal(held.withheld(), []string{controllerWatchedRun}) {
		t.Fatalf("a controller's plan: %+v; want %s withheld for legion-acme-controller", held, controllerWatchedRun)
	}
	if !slices.Equal(got.Topics, []string{controllerCIRun, controllerLockPush}) || !slices.Equal(got.Withheld, []string{"notifications.github.other.repo.pr.1", controllerWatchedRun}) {
		t.Fatalf("a controller's plan is %+v, want topics [%s %s] and the earlier hold's withheld topic kept", got, controllerCIRun, controllerLockPush)
	}
	if !slices.Equal(runs.Topics, []string{controllerCIRun, controllerLockPush, controllerWatchedRun}) || len(runs.Withheld) != 1 {
		t.Fatalf("the plan handed in changed to %+v, want it untouched", runs)
	}
}

// A registration that names its role topics: a default-branch run topic goes only where they name
// it, so a controller's own default-branch subject stays, and a plan whose role topics name none of
// its default-branch run topics, an empty list among them, reads no role and is left as it is.
func TestWithholdingControllerRunsTakesOnlyTheRunsItsClientNamesAsTheRoles(t *testing.T) {
	t.Parallel()
	plan := store.InterestPlan{Topics: []string{controllerWatchedRun, controllerOwnRun, controllerLockPush}}
	for _, roleTopics := range [][]string{{}, {controllerLockPush}} {
		roles := &rolesAnswer{roles: []string{"legion-acme-controller"}}
		if got, held := withholdControllerRuns(roles, "ses_c", plan, roleTopics); len(held.topics) != 0 || !slices.Equal(got.Topics, plan.Topics) || roles.reads != 0 {
			t.Fatalf("role topics %q: %+v, %+v after %d role reads; want the plan as it was, with no read", roleTopics, got, held, roles.reads)
		}
	}
	roles := &rolesAnswer{roles: []string{"legion-acme-controller"}}
	got, held := withholdControllerRuns(roles, "ses_c", plan, []string{controllerWatchedRun, controllerLockPush})
	if !slices.Equal(held.withheld(), []string{controllerWatchedRun}) || !slices.Equal(got.Topics, []string{controllerOwnRun, controllerLockPush}) ||
		!slices.Equal(got.Withheld, []string{controllerWatchedRun}) {
		t.Fatalf("a controller's plan whose role topics name %s: %+v, %+v; want it alone withheld and %s kept", controllerWatchedRun, got, held, controllerOwnRun)
	}
}

// The GitHub topics the rows below register: a watched workflow's default-branch subject, the one
// a Legion controller of an earlier release follows for its role when its daemon names watched
// workflows; another workflow's default-branch subject, which a row has the session subscribe to
// itself; a topic over every default-branch workflow of a repository; a workflow's own subject,
// which carries a default-branch run too; and a push to a branch, which is no workflow run.
var (
	controllerWatchedRun = contracts.GithubDefaultBranchWorkflowSubject("acme", "widgets", "nightly.yaml", "completed", "schedule")
	controllerOwnRun     = contracts.GithubDefaultBranchWorkflowSubject("acme", "widgets", "release.yml", "completed", "push")
	controllerCIRun      = contracts.GithubWorkflowSubject("acme", "widgets", "ci.yaml", "completed")
	controllerAllRuns    = contracts.GithubRepositoryPrefix("acme", "widgets") + ".default_branch.workflow.>"
	controllerLockPush   = contracts.GithubRepositoryPrefix("acme", "widgets") + ".push.branch.spec-locks"
)

// workflowRunTopics are the workflow run topics among them, and defaultBranchRunTopics the
// default-branch ones, which the listener keeps from a controller.
var (
	workflowRunTopics      = []string{controllerWatchedRun, controllerCIRun, controllerAllRuns}
	defaultBranchRunTopics = []string{controllerWatchedRun, controllerAllRuns}
)

// requireWarnedOf fails the test unless warnings name each of withheld, and none names a topic of
// kept.
func requireWarnedOf(t *testing.T, warnings []string, withheld []string, kept ...string) {
	t.Helper()
	for _, topic := range withheld {
		if !slices.ContainsFunc(warnings, func(warning string) bool { return strings.HasPrefix(warning, topic+" ") }) {
			t.Errorf("warnings %q name no withheld topic %s", warnings, topic)
		}
	}
	for _, topic := range kept {
		if slices.ContainsFunc(warnings, func(warning string) bool { return strings.HasPrefix(warning, topic+" ") }) {
			t.Errorf("warnings %q name %s, which the session still follows", warnings, topic)
		}
	}
}

// markedRegistration is consumerRegistration with role_topics: the topics of topics the session
// follows only because of a role it holds, as a plugin that names them sends it. An empty
// roleTopics is sent as an empty list, which says the session follows none of its topics for a
// role.
func markedRegistration(sessionID, epoch string, roleTopics []string, topics ...string) string {
	body, err := json.Marshal(map[string]any{
		"session_id":      sessionID,
		"self_subscribed": true,
		"topics":          append([]string{}, topics...),
		"role_topics":     append([]string{}, roleTopics...),
		"delivery":        map[string]any{"consumer": true, "epoch": epoch},
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// A controller whose plugin names the topics it follows only for its role (role_topics) keeps
// every default-branch run subject it subscribed to itself, and loses each one its plugin names
// as the role's: the role's leaves the consumer filter and the stored row and the answer names
// it, while a run on the session's own subject reaches it. A registration whose list is empty
// keeps every default-branch subject it names.
func TestAControllerWhosePluginNamesItsRoleTopicsKeepsItsOwnDefaultBranchRuns(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const marked, unmarked = "ses_controller_marked", "ses_controller_marks_none"
	claimRoles(t, rig.harness.registry, marked, "legion-acme-controller")
	claimRoles(t, rig.harness.registry, unmarked, "legion-bet-controller")
	requireFollows := func(t *testing.T, sessionID string, followed, withheld []string) {
		t.Helper()
		filters := rig.filters(t, sessionID)
		stored, err := rig.harness.registry.Get(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("read the stored interest row of %s: %v", sessionID, err)
		}
		for _, topic := range followed {
			if !slices.Contains(filters, topic) || !slices.Contains(stored.Topics, topic) {
				t.Errorf("%s: consumer filters %v and stored topics %v, want %s in both", sessionID, filters, stored.Topics, topic)
			}
		}
		for _, topic := range withheld {
			if slices.Contains(filters, topic) || slices.Contains(stored.Topics, topic) {
				t.Errorf("%s: consumer filters %v and stored topics %v, want %s in neither", sessionID, filters, stored.Topics, topic)
			}
		}
		// A followed topic withheld leaves awaitPending below nothing to find until its give-up.
		if t.Failed() {
			t.FailNow()
		}
	}

	answer := rig.subscribe(t, markedRegistration(marked, "e", []string{controllerWatchedRun}, controllerWatchedRun, controllerOwnRun, controllerLockPush))
	requireFollows(t, marked, []string{controllerOwnRun, controllerLockPush}, []string{controllerWatchedRun})
	requireWarnedOf(t, answer.Warnings, []string{controllerWatchedRun}, controllerOwnRun, controllerLockPush)

	answer = rig.subscribe(t, markedRegistration(unmarked, "e", nil, controllerWatchedRun, controllerOwnRun))
	requireFollows(t, unmarked, []string{controllerWatchedRun, controllerOwnRun}, nil)
	requireWarnedOf(t, answer.Warnings, nil, controllerWatchedRun, controllerOwnRun)

	rig.store(t, controllerWatchedRun)
	rig.store(t, controllerOwnRun)
	rig.store(t, controllerLockPush)
	rig.awaitPending(t, marked, 2)
	rig.awaitPending(t, unmarked, 2)
}

// A registration that names no role topics, as a client that predates the field sends, gives the
// listener no word on which topics the session subscribed to itself. A session that holds a
// Legion controller role, in either form of its name, then follows every topic it registers but a
// workflow run's default-branch subject: the listener keeps a watched workflow's default-branch
// subject, which a plugin of an earlier release follows for the controller role while its daemon
// names watched workflows, and a wildcard over such subjects, out of the session's consumer filter
// and its stored row, and its answer names each. A workflow's own subject, which the controller
// subscribed to itself, and a push to a branch are followed, and the answer names neither: a run
// published on its workflow's own subject reaches the controller, and one published on a
// default-branch subject does not.
func TestARegistrationNamingNoRoleTopicsKeepsEveryDefaultBranchRunFromAController(t *testing.T) {
	t.Parallel()
	for _, role := range []string{"legion-acme-controller", "ACME.legion-acme-controller"} {
		t.Run(role, func(t *testing.T) {
			t.Parallel()
			rig := newSessionConsumerRig(t)
			const sessionID = "ses_controller_runs"
			claimRoles(t, rig.harness.registry, sessionID, role)

			answer := rig.subscribe(t, consumerRegistration(sessionID, "e", append(slices.Clone(workflowRunTopics), controllerLockPush)...))

			want := []string{"notifications.agent.*." + sessionID, contracts.LegacyAgentSubject(sessionID), controllerCIRun, controllerLockPush}
			slices.Sort(want)
			if got := rig.filters(t, sessionID); !slices.Equal(got, want) {
				t.Fatalf("consumer filters %v, want %v: a controller follows its own workflow run topic and no default-branch run", got, want)
			}
			stored, err := rig.harness.registry.Get(context.Background(), sessionID)
			if err != nil {
				t.Fatalf("read the stored interest row: %v", err)
			}
			if slices.ContainsFunc(stored.Topics, func(topic string) bool { return slices.Contains(defaultBranchRunTopics, topic) }) ||
				!slices.Contains(stored.Topics, controllerCIRun) || !slices.Contains(stored.Topics, controllerLockPush) {
				t.Fatalf("stored topics %v, want %s and %s and no default-branch run topic", stored.Topics, controllerCIRun, controllerLockPush)
			}
			requireWarnedOf(t, answer.Warnings, defaultBranchRunTopics, controllerCIRun, controllerLockPush)

			rig.store(t, controllerWatchedRun)
			rig.store(t, controllerCIRun)
			rig.store(t, controllerLockPush)
			rig.awaitPending(t, sessionID, 2)
		})
	}
}

// A registration whose role claim view cannot answer is registered whole. A failed read says
// nothing of whether the session holds a Legion controller role, so the listener keeps every topic
// the session registered, a default-branch run subject among them: a refusal would cost the
// session every topic it follows, and a hold would take the subject from a session that may hold
// no controller role. The session's next registration whose view answers withholds the subject
// and cleans it from the row. The session holds the controller role, the hard case: the view's
// copy names it, so only the view's refusal keeps the hold from reading it.
func TestARegistrationWhoseRoleClaimViewCannotAnswerIsRegisteredWhole(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	const sessionID = "ses_controller_view_refused"
	claimRoles(t, rig.harness.registry, sessionID, "legion-acme-controller")
	viewAnswers := refuseRoleClaimView(t, rig.harness.registry)
	if _, err := rig.harness.registry.RolesHeldBy(sessionID); !errors.Is(err, store.ErrRoleViewNotReady) {
		t.Fatalf("RolesHeldBy(%s) answered %v, want ErrRoleViewNotReady: the case is a view that cannot answer", sessionID, err)
	}
	requireFollowed := func(t *testing.T, answer subscribeAnswer, watched bool) {
		t.Helper()
		filters := rig.filters(t, sessionID)
		stored, err := rig.harness.registry.Get(context.Background(), sessionID)
		if err != nil {
			t.Fatalf("read the stored interest row: %v", err)
		}
		if slices.Contains(filters, controllerWatchedRun) != watched || slices.Contains(stored.Topics, controllerWatchedRun) != watched ||
			!slices.Contains(filters, controllerLockPush) || !slices.Contains(stored.Topics, controllerLockPush) {
			t.Fatalf("consumer filters %v and stored topics %v, want %s in both and %s in both %t", filters, stored.Topics, controllerLockPush, controllerWatchedRun, watched)
		}
		if watched {
			requireWarnedOf(t, answer.Warnings, nil, controllerWatchedRun, controllerLockPush)
		} else {
			requireWarnedOf(t, answer.Warnings, []string{controllerWatchedRun}, controllerLockPush)
		}
	}

	requireFollowed(t, rig.subscribe(t, consumerRegistration(sessionID, "e", controllerWatchedRun, controllerLockPush)), true)

	viewAnswers()
	requireFollowed(t, rig.subscribe(t, consumerRegistration(sessionID, "e", controllerWatchedRun, controllerLockPush)), false)
}

// A heartbeat takes the unchanged path only while the hold of a controller's default-branch run
// topics decides as the full registration it repeats decided. A controller whose last full
// registration kept such a topic, because its role claim view could not answer, loses it at the
// first heartbeat after the view answers again, which takes the full path. A heartbeat whose
// role_topics alone changed, to name such a topic as the role's, takes the full path and loses it
// too. Each heartbeat after that takes the unchanged path, still withholds the topic and names it
// in its answer, as the full registration did.
func TestAnUnchangedHeartbeatWithholdsAControllersRunTopicAsTheFullPathDoes(t *testing.T) {
	t.Parallel()
	requireWithheld := func(t *testing.T, c *causeCase, s *causeSession, answer subscribeAnswer, withheld bool) {
		t.Helper()
		filters := c.a.filters(t, s.id)
		stored, err := c.a.harness.registry.Get(context.Background(), s.id)
		if err != nil {
			t.Fatalf("read the stored interest row of %s: %v", s.id, err)
		}
		if slices.Contains(filters, controllerWatchedRun) == withheld || slices.Contains(stored.Topics, controllerWatchedRun) == withheld ||
			!slices.Contains(filters, controllerLockPush) || !slices.Contains(stored.Topics, controllerLockPush) {
			t.Fatalf("consumer filters %v and stored topics %v, want %s in both and %s in both %t", filters, stored.Topics, controllerLockPush, controllerWatchedRun, !withheld)
		}
		if withheld {
			requireWarnedOf(t, answer.Warnings, []string{controllerWatchedRun}, controllerLockPush)
		} else {
			requireWarnedOf(t, answer.Warnings, nil, controllerWatchedRun, controllerLockPush)
		}
	}

	t.Run("the role claim view answers again", func(t *testing.T) {
		t.Parallel()
		c := newCauseCase(t, causeRigConfig{})
		s := newCauseSession(t, "controller_view", controllerWatchedRun, controllerLockPush)
		claimRoles(t, c.a.harness.registry, s.id, "legion-acme-controller")
		viewAnswers := refuseRoleClaimView(t, c.a.harness.registry)
		c.keep(t, s)
		requireWithheld(t, c, s, c.register(t, s, "a heartbeat while the view still cannot answer", wantUnchangedPath), false)

		viewAnswers()
		requireWithheld(t, c, s, c.register(t, s, "the first heartbeat once the view answers", wantFullPath), true)
		requireWithheld(t, c, s, c.register(t, s, "the heartbeat after it", wantUnchangedPath), true)
	})

	t.Run("role_topics names the topic as the role's", func(t *testing.T) {
		t.Parallel()
		c := newCauseCase(t, causeRigConfig{})
		s := newCauseSession(t, "controller_marks", controllerWatchedRun, controllerLockPush)
		s.body = s.body.with("role_topics", []string{})
		claimRoles(t, c.a.harness.registry, s.id, "legion-acme-controller")
		c.keep(t, s)
		requireWithheld(t, c, s, c.register(t, s, "a heartbeat whose empty role_topics keeps every topic", wantUnchangedPath), false)

		s.body = s.body.with("role_topics", []string{controllerWatchedRun})
		requireWithheld(t, c, s, c.register(t, s, "the heartbeat whose role_topics names the topic", wantFullPath), true)
		requireWithheld(t, c, s, c.register(t, s, "the heartbeat after it", wantUnchangedPath), true)
	})
}

// A plugin sends every topic it follows again at each heartbeat. A controller's registration logs
// no line for a workflow run topic it keeps, and one line for a default-branch run subject it
// withholds, however often the session registers it; each answer still names that subject.
func TestAControllersHeartbeatsLogAWithheldRunTopicOnceAndAKeptOneNever(t *testing.T) {
	t.Parallel()
	rig := newSessionConsumerRig(t)
	// The session is this run's own, so no line an earlier run in this process logged for it
	// stands in for this run's.
	sessionID := "ses_controller_heartbeats_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	claimRoles(t, rig.harness.registry, sessionID, "legion-acme-controller")
	before := rig.harness.logs.Len()

	for range 3 {
		answer := rig.subscribe(t, consumerRegistration(sessionID, "e", controllerCIRun, controllerWatchedRun))
		requireWarnedOf(t, answer.Warnings, []string{controllerWatchedRun}, controllerCIRun)
	}

	logged := rig.harness.logs.String()[before:]
	for topic, want := range map[string]int{controllerCIRun: 0, controllerWatchedRun: 1} {
		if got := sessionWarnsNaming(t, logged, sessionID, topic); got != want {
			t.Errorf("three registrations of %s logged %d WARN lines naming %s, want %d", sessionID, got, topic, want)
		}
	}
}

// sessionWarnsNaming is how many WARN lines of logged, a listener's JSON log, are sessionID's and
// name topic in any attribute.
func sessionWarnsNaming(t *testing.T, logged, sessionID, topic string) int {
	t.Helper()
	count := 0
	for _, line := range edgeSessionLogLines(logged, "WARN", "", sessionID) {
		encoded, err := json.Marshal(line)
		if err != nil {
			t.Fatalf("encode the log line %v again: %v", line, err)
		}
		if strings.Contains(string(encoded), topic) {
			count++
		}
	}
	return count
}

// A controller's stored row that already holds a default-branch run topic, which a registration
// made before the session held the role stored, loses it at the session's first registration once
// it holds the role, a heartbeat whose body names the topic no more among them: a resumed
// controller's row is cleaned as its own body is.
func TestAControllersStoredDefaultBranchRunTopicIsDroppedAtItsNextRegistration(t *testing.T) {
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
