package oauth_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestNoDevboxTokenListsAPrivateProject checks that a developer box can trade for a public
// project, but neither mint nor renew a token naming it while it is closing or private.
// The same box can still trade for another project. A trade that waits to store a token until
// its project answer is too old must roll back, and a new trade with a fresh answer succeeds.
func TestNoDevboxTokenListsAPrivateProject(t *testing.T) {
	const closedRefusal = "The token names the project PRIV, which is private or turning private, and a developer box gets no token of such a project: work on it in a session of the project's own namespace."
	access := newFakeAccess()
	f := newSignInFixtureWith(t, func(c *oauth.Config) { c.Exchange.Projects = access })
	key, signInKey := newKey(t), newKey(t)
	holderKey := newKey(t)
	machine := f.devBoxToken(t, key, person)
	machineForm := func(session, projects string) url.Values {
		return withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, session), projects)
	}
	renewal := machineForm("ada-devbox", "PRIV")
	f.introspectsProjects(t, f.exchanged(t, renewal, key), oauthwire.ProjectScopePerson, []string{"PRIV"})

	tokenRows := func(t *testing.T) [2]int {
		t.Helper()
		return [2]int{f.count(t, "oauth_access_tokens"), f.count(t, "oauth_narrowed_access_tokens")}
	}
	unchanged := func(t *testing.T, before [2]int) {
		t.Helper()
		if after := tokenRows(t); after != before {
			t.Fatalf("rows in oauth_access_tokens and oauth_narrowed_access_tokens = %v, want %v", after, before)
		}
	}

	for _, state := range []struct {
		name    string
		private bool
		closed  bool
	}{
		{name: "public"},
		{name: "closing", closed: true},
		{name: "private", private: true, closed: true},
	} {
		t.Run(state.name, func(t *testing.T) {
			access.set(func(a *fakeAccess) { a.private["PRIV"], a.closed["PRIV"] = state.private, state.closed })
			for _, trade := range []struct {
				name      string
				request   func(*testing.T) narrowingTrade
				scope     string
				wantScope string
				projects  []string
			}{
				{"machine-login", func(*testing.T) narrowingTrade {
					return narrowingTrade{form: machineForm("ada-box-"+state.name, "PRIV"), key: key}
				}, "", oauthwire.ProjectScopePerson, []string{"PRIV"}},
				{"renewal", func(*testing.T) narrowingTrade {
					return narrowingTrade{form: renewal, key: key}
				}, "", oauthwire.ProjectScopePerson, []string{"PRIV"}},
				{"project-list", func(*testing.T) narrowingTrade {
					return narrowingTrade{form: machineForm("ada-devbox-list", project+" PRIV"), key: key, holder: holderKey}
				}, oauthwire.ScopeRead, oauthwire.ProjectScopeReadPerson, []string{project, "PRIV"}},
				{"person-sign-in", func(t *testing.T) narrowingTrade {
					return narrowingTrade{form: withProjects(f.personTrade(t, "ada-sign-in"), "PRIV"), key: signInKey}
				}, "", oauthwire.ProjectScopePerson, []string{"PRIV"}},
			} {
				t.Run(trade.name, func(t *testing.T) {
					before := tokenRows(t)
					status, body := f.send(t, trade.request(t), trade.scope, "")
					if state.closed {
						refusedSaying(t, status, body, http.StatusBadRequest, "invalid_target", closedRefusal)
						unchanged(t, before)
						return
					}
					f.introspectsProjects(t, accessTokenOf(t, status, body), trade.wantScope, trade.projects)
				})
			}
			if state.closed {
				f.introspectsProjects(t, f.exchanged(t, machineForm("ada-devbox", project), key), oauthwire.ProjectScopePerson, []string{project})
			}
		})
	}

	t.Run("answer ages before storage", func(t *testing.T) {
		const slack = 5 * time.Second
		access.set(func(a *fakeAccess) {
			a.private["PRIV"], a.closed["PRIV"] = false, false
			a.askedAt = func() time.Time { return time.Now().Add(-projectaccess.CacheTTL + slack) }
		})
		before := tokenRows(t)
		ctx := t.Context()
		holder, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer holder.Rollback(ctx)
		if _, err := holder.Exec(ctx, `lock table oauth_access_tokens in share mode`); err != nil {
			t.Fatalf("hold oauth_access_tokens: %v", err)
		}
		endpoint := f.url + "/token"
		proof := dpopProof(t, key, endpoint)
		exchanged := make(chan tokenAnswer, 1)
		go func() { exchanged <- postToken(endpoint, renewal, proof) }()
		waitForBlocked(t, f.pool, holder.Conn().PgConn().PID(), "insert into oauth_access_tokens%")
		access.mu.Lock()
		aged := access.lastAsked.Add(projectaccess.CacheTTL)
		access.mu.Unlock()
		time.Sleep(time.Until(aged))
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("release oauth_access_tokens: %v", err)
		}
		answer := testwait.Receive(t, "the held token trade", exchanged)
		if answer.err != nil {
			t.Fatalf("post the trade: %v", answer.err)
		}
		refusedSaying(t, answer.status, answer.body, http.StatusServiceUnavailable, "temporarily_unavailable",
			"Dispatch's answer about the token's projects aged out before the token was stored; try again.")
		unchanged(t, before)

		f.introspectsProjects(t, f.exchanged(t, renewal, key), oauthwire.ProjectScopePerson, []string{"PRIV"})
	})
}
