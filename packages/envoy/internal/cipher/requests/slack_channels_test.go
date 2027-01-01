package requests

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity/kubernetes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proxyrules"
)

// slackToken is the Legion Slack bot token as a private project's agent would ask for it: shared,
// agent tier, behind the airlock, carrying project-channels=slack and no dispatch-project tag.
const slackToken = "SLACK_TOKEN"

// slackFixture is newProjectFixture, which serves slackToken beside the project secrets, with
// PRIV_KEY and slackToken both behind the airlock and Dispatch answering rows.
func slackFixture(t *testing.T, rows map[string]projectaccesstest.Row) (*Machine, string, *projectaccesstest.Server, func(names ...string) (map[string]AirlockGrantName, int)) {
	t.Helper()
	rules := bound(rule(slackToken, "slack"), rule("PRIV_KEY", "example"))
	m, enr, key, _ := newProjectFixture(t, rules, publicTeam)
	dispatch := answerFrom(t, m, rows)
	connect := func(names ...string) (map[string]AirlockGrantName, int) {
		t.Helper()
		fresh := answerFrom(t, m, rows)
		_, grantID := grantOf(t, m, enr, key, "post the release notes", names...)
		return connectionOf(t, m, enr, grantID).Names, fresh.ProjectCalls()
	}
	return m, enr, dispatch, connect
}

// passwordOf is the proxy password that enrollmentID's session is released grantID with.
func passwordOf(t *testing.T, m *Machine, enrollmentID, grantID string) string {
	t.Helper()
	release, err := m.Values(t.Context(), grantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Airlock == nil {
		t.Fatalf("Values(%s) = %+v, %v; want its names held back behind the airlock", grantID, release, err)
	}
	return release.Airlock.ProxyPassword
}

// connectionOf is a connection that the session opens with that password.
func connectionOf(t *testing.T, m *Machine, enrollmentID, grantID string) AirlockConnection {
	t.Helper()
	connection, err := m.AirlockConnection(t.Context(), passwordOf(t, m, enrollmentID, grantID))
	if err != nil {
		t.Fatalf("AirlockConnection(grant %s): %v", grantID, err)
	}
	return connection
}

// slackRows is Dispatch holding PRIV, private with the fixture's operator on its list and the
// channels channels named by its owner, and TEAM as team.
func slackRows(priv projectaccesstest.Row, team projectaccesstest.Row) map[string]projectaccesstest.Row {
	priv.Visibility, priv.Owner = "private", otherPerson
	if priv.Listed == nil {
		priv.Listed = []string{fixtureOperator, insider}
	}
	return map[string]projectaccesstest.Row{privProject: priv, teamProject: team}
}

// TestAPrivateProjectsSlackGrantCarriesItsOwnersChannels: a connection of a grant that holds a
// project-channels name, for a credential that names a private project, carries Limited and the
// channels that project's owner named, and asks Dispatch no more than a connection for that
// project's own secret does. Every case where Dispatch's answer names no channel, or the projects
// share none, is Limited with an empty list, never unlimited; a credential that names no project is
// unlimited and asks Dispatch nothing.
// If this test fails because it is brittle, delete it.
func TestAPrivateProjectsSlackGrantCarriesItsOwnersChannels(t *testing.T) {
	t.Parallel()
	limitedTo := func(t *testing.T, names map[string]AirlockGrantName, want []string) {
		t.Helper()
		got := names[slackToken]
		if !got.Limited || got.Channels == nil || !slices.Equal(got.Channels, want) {
			t.Fatalf("a connection carries %s with Limited=%v Channels=%#v; want Limited and %#v", slackToken, got.Limited, got.Channels, want)
		}
	}

	t.Run("limited, with the owner's channels, at the cost of the project's own secret", func(t *testing.T) {
		m, enr, _, connect := slackFixture(t, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1", "C0ALLOWED2"}}, publicTeam))
		nameProjects(t, m, enr, privProject)
		names, calls := connect(slackToken)
		limitedTo(t, names, []string{"C0ALLOWED1", "C0ALLOWED2"})
		_, ownCalls := connect("PRIV_KEY")
		if calls != ownCalls {
			t.Fatalf("a connection for %s took %d calls to Dispatch, and one for PRIV's own secret %d; want the same", slackToken, calls, ownCalls)
		}
	})

	for _, c := range []struct {
		name  string
		rows  map[string]projectaccesstest.Row
		names []string
	}{
		{"the owner named no channel", slackRows(projectaccesstest.Row{}, publicTeam), []string{privProject}},
		{"two private projects share no channel", slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}},
			projectaccesstest.Row{Visibility: "private", Owner: otherPerson, Listed: []string{fixtureOperator}, SlackChannels: []string{"C0TEAMONLY"}}),
			[]string{privProject, teamProject}},
		{"Dispatch answered no slack_channels key", slackRows(projectaccesstest.Row{OmitSlackChannels: true}, publicTeam), []string{privProject}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, enr, _, connect := slackFixture(t, c.rows)
			nameProjects(t, m, enr, c.names...)
			names, _ := connect(slackToken)
			limitedTo(t, names, []string{})
		})
	}

	t.Run("a person who loses the project stays limited, to no channel", func(t *testing.T) {
		rows := slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam)
		m, enr, _, connect := slackFixture(t, rows)
		nameProjects(t, m, enr, privProject)
		names, _ := connect(slackToken)
		limitedTo(t, names, []string{"C0ALLOWED1"})
		priv := rows[privProject]
		priv.Listed = []string{insider}
		rows[privProject] = priv
		names, _ = connect(slackToken)
		limitedTo(t, names, []string{})
	})

	t.Run("a credential naming no project is unlimited and asks Dispatch nothing of a project", func(t *testing.T) {
		_, _, _, connect := slackFixture(t, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam))
		names, calls := connect(slackToken)
		if got := names[slackToken]; got.Limited || got.Channels != nil {
			t.Fatalf("%s for a session naming no project = Limited %v Channels %#v; want unlimited", slackToken, got.Limited, got.Channels)
		}
		if calls != 0 {
			t.Fatalf("a session naming no project made %d calls to Dispatch's project route for %s; want none", calls, slackToken)
		}
	})
}

// TestAJobPodsSlackTokenIsLimitedByItsList: a job entry's pod names its entry's list and no
// person, and the project-channels rule reads that list as it reads every credential's
// (policy.Requester.ListsPrivate). A list naming a private project limits the Slack token to no
// channel, whatever channels the project's owner named, since the pod sees no private project, and
// asks Dispatch nothing about a person; where no proxy profile serves the token, the pod is denied
// it project-channels-need-airlock. A list of public projects alone leaves it unlimited, as for a
// person's pod of a public project.
// If this test fails because it is brittle, delete it.
func TestAJobPodsSlackTokenIsLimitedByItsList(t *testing.T) {
	t.Parallel()
	privateLists := []string{privProject, "public," + privProject}
	released := func(t *testing.T, m *Machine, pod jobPod) AirlockGrantName {
		t.Helper()
		_, grantID := grantOf(t, m, pod.enrollmentID, pod.key, "post the release notes", slackToken)
		return connectionOf(t, m, pod.enrollmentID, grantID).Names[slackToken]
	}

	t.Run("a list naming a private project is limited to no channel, and Dispatch is asked nothing about a person", func(t *testing.T) {
		m, _, _, _ := slackFixture(t, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam))
		asked := &askLog{inner: m.Projects}
		m.Projects = asked
		for _, pod := range jobPods(t, m, privateLists...) {
			if got := released(t, m, pod); !got.Limited || got.Channels == nil || len(got.Channels) != 0 {
				t.Errorf("%s released to the pod of the job list %s = Limited %v Channels %#v; want Limited to no channel", slackToken, pod.list, got.Limited, got.Channels)
			}
		}
		if about := asked.askedAbout(); len(about) != 0 {
			t.Errorf("the job pods' releases asked Dispatch's access route about %q; want no access question, since their credentials name no person", about)
		}
		questions := asked.questions()
		for _, q := range questions {
			if !strings.HasPrefix(q, "states of ") {
				t.Errorf("the job pods' releases asked Dispatch %q (they asked %v); want the listed projects' visibility and nothing else", q, questions)
			}
		}
	})

	t.Run("a list of public projects alone is unlimited", func(t *testing.T) {
		m, _, _, _ := slackFixture(t, slackRows(projectaccesstest.Row{SlackChannels: []string{"C0ALLOWED1"}}, publicTeam))
		for _, pod := range jobPods(t, m, teamProject, "public,"+teamProject, "public") {
			if got := released(t, m, pod); got.Limited || got.Channels != nil {
				t.Errorf("%s released to the pod of the job list %s = Limited %v Channels %#v; want unlimited, as for a person's pod of a public project", slackToken, pod.list, got.Limited, got.Channels)
			}
		}
	})

	t.Run("with no proxy profile a list naming a private project is denied project-channels-need-airlock", func(t *testing.T) {
		m, _, _, _ := newProjectFixture(t, proxyrules.Rules{}, publicTeam)
		for _, pod := range jobPods(t, m, privateLists...) {
			request, err := m.Create(t.Context(), fixturePrincipal(t, m, pod.enrollmentID), signRequest(t, m, pod.key, "post the release notes", slackToken), "")
			deniedFor(t, "a request for "+slackToken+", which no proxy profile serves, from the pod of the job list "+pod.list, request, err, slackToken, policy.ReasonProjectChannelsNeedAirlock)
		}
	})
}

// TestTheSlackTokenOfAPodOnABrokerWithNoProjectAccessIsServedAsBefore is R9 for the Slack limit,
// the same class as the judge's (TestTheJudgeOfAPodWithAProjectAndNoProjectAccessDecidesAsBefore):
// a broker with no project-access client loads no dispatch-project secret and cannot know any
// project is private, so a project-channels secret asked for by a pod whose exchange entry names a
// project is granted and released with no refusal and no limit, though every pod's entry names a
// project.
// If this test fails because it is brittle, delete it.
func TestTheSlackTokenOfAPodOnABrokerWithNoProjectAccessIsServedAsBefore(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newProjectFixture(t, bound(rule(slackToken, "slack")), publicTeam)
	set, err := kubernetesPolicy([]kubernetes.AccountEntry{{Account: fixtureSubject, Project: teamProject, Person: insider}})
	if err != nil {
		t.Fatalf("exchange.NewSet: %v", err)
	}
	m.Exchange = set
	m.Projects = nil
	pod, podKey := newServiceEnrollment(t, m.Store, fixtureService, fixtureSubject, "pod-team-"+t.Name())
	_, grantID := grantOf(t, m, pod, podKey, "post the release notes", slackToken)
	if got := connectionOf(t, m, pod, grantID).Names[slackToken]; got.Limited || got.Channels != nil {
		t.Fatalf("%s for a pod mapped to TEAM on a broker with no project access = Limited %v Channels %#v; want unlimited", slackToken, got.Limited, got.Channels)
	}
}
