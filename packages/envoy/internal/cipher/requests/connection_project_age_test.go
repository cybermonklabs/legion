package requests

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
)

// TestAConnectionTellsWhenItsProjectsWereAskedFor: the proxy ends an open call by the age of the last answer
// about a project, so each connection read gives that time, for a public project as well, and gives none for
// a secret of no project.
func TestAConnectionTellsWhenItsProjectsWereAskedFor(t *testing.T) {
	t.Parallel()
	const plain = "PLAIN_TOKEN"
	private := privateTeam(fixtureOperator)
	private.SlackChannels = []string{"C0TEAMONE"}
	for state, team := range map[string]projectaccesstest.Row{"public": publicTeam, "private": private} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			m, enr, key, dispatch := newProjectFixture(t, bound(rule("TEAM_TOKEN", "example"), rule(slackToken, "slack"), rule(plain, "example")), team)
			retag(t, m, policytest.Secret(plain, policy.OwnerShared, policy.TierAgent, "plain-v1"))
			handSignIn(t, m, enr)
			nameProjects(t, m, enr, teamProject)
			pass := askThroughOneClient(m, dispatch)
			_, grantID := grantOf(t, m, enr, key, "read it", "TEAM_TOKEN", slackToken, plain)
			if _, err := m.Values(t.Context(), grantID, enr, ReleaseCall{}); err != nil {
				t.Fatalf("Values: %v", err)
			}
			placeholder := placeholderRows(t, m, grantID)["TEAM_TOKEN/"+SlotValue]
			read := func() map[string]AirlockGrantName {
				t.Helper()
				connection, err := m.AirlockConnection(t.Context(), placeholder)
				if err != nil || len(connection.Names) != 3 {
					t.Fatalf("AirlockConnection = %+v, %v; want the grant's three names", connection.Names, err)
				}
				return connection.Names
			}

			first := read()
			pass(projectaccess.CacheTTL)
			second := read()
			for _, name := range []string{"TEAM_TOKEN", slackToken} {
				if asked := first[name].ProjectAsked; asked.IsZero() || second[name].ProjectAsked.Sub(asked) != projectaccess.CacheTTL {
					t.Errorf("%s was asked for at %v and then at %v; want two times %s apart", name, asked, second[name].ProjectAsked, projectaccess.CacheTTL)
				}
			}
			if asked := second[plain].ProjectAsked; !asked.IsZero() {
				t.Errorf("%s, of no project, was asked for at %v; want no time", plain, asked)
			}
		})
	}
}
