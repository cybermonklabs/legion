package oauth_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// TestNoRestrictedDevboxTokenListsAPrivateProject: a restricted member's machine login is a
// developer box's machine login too (dispatch://INFRA-6182/spec#b-r1, "a machine login's trade
// naming it" in check c-t5-devbox-refusal), and its token is of the project scope person, with
// exchange.RestrictedLifetime (exchange.Set.Machine). While PRIV is public, its trade naming PRIV
// is answered and the broker's count of PRIV's live developer-box tokens counts that token, so a
// switch to private waits for it. A restricted member's Dispatch sign-in is a developer box's
// too: while PRIV is public its trade naming PRIV is answered, and the count counts that token as
// well. While Dispatch answers PRIV closed to developer boxes, in its closing state and while
// private, each of the two trades is refused invalid_target naming PRIV and stores nothing.
func TestNoRestrictedDevboxTokenListsAPrivateProject(t *testing.T) {
	t.Parallel()
	const closedRefusal = "The token names the project PRIV, which is private or turning private, and a developer box gets no token of such a project: work on it in a session of the project's own namespace."
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.Exchange.Projects = access
		c.DispatchSignIn = true
	})
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	signInKey := newKey(t)
	signIn := f.signInToken(t, signInKey, person, []string{oauthwire.ScopePerson})
	signInTrade := func(t *testing.T) (int, map[string]any) {
		t.Helper()
		return f.exchange(t, withProjects(exchangeForm(signIn, oauthwire.SubjectTokenTypeAccessToken, "ada-signin"), "PRIV"), signInKey)
	}

	t.Run("public", func(t *testing.T) {
		status, body := f.machineTrade(t, machine, "PRIV", key)
		f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopePerson, []string{"PRIV"})
		live, err := (&store.Store{Pool: f.pool}).LiveDeveloperBoxTokens(t.Context(), "PRIV")
		if err != nil {
			t.Fatalf("count PRIV's live developer-box tokens: %v", err)
		}
		if live.Live != 1 {
			t.Errorf("the broker counts %d live developer-box tokens of PRIV, want 1: the restricted member's machine-login token lists PRIV", live.Live)
		}
		status, body = signInTrade(t)
		f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopeConsented, []string{"PRIV"})
		live, err = (&store.Store{Pool: f.pool}).LiveDeveloperBoxTokens(t.Context(), "PRIV")
		if err != nil {
			t.Fatalf("count PRIV's live developer-box tokens: %v", err)
		}
		if live.Live != 2 {
			t.Errorf("the broker counts %d live developer-box tokens of PRIV, want 2: the restricted member's Dispatch sign-in token lists PRIV too", live.Live)
		}
	})
	for _, state := range []struct {
		name    string
		private bool
	}{{"closing", false}, {"private", true}} {
		t.Run(state.name, func(t *testing.T) {
			access.set(func(a *fakeAccess) { a.private["PRIV"], a.closed["PRIV"] = state.private, true })
			for _, trade := range []struct {
				name string
				run  func(*testing.T) (int, map[string]any)
			}{
				{"machine login", func(t *testing.T) (int, map[string]any) { return f.machineTrade(t, machine, "PRIV", key) }},
				{"Dispatch sign-in", signInTrade},
			} {
				before := f.count(t, "oauth_access_tokens")
				status, body := trade.run(t)
				refusedSaying(t, status, body, http.StatusBadRequest, "invalid_target", closedRefusal)
				if after := f.count(t, "oauth_access_tokens"); after != before {
					t.Fatalf("%s: token rows after the refused trade = %d, want %d", trade.name, after, before)
				}
			}
		})
	}
}
