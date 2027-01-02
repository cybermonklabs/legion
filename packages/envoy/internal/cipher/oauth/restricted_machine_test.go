package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const edgeLiveCheck = 20*time.Second + oauthwire.MaxValidFor

// If this test fails because it is brittle, delete it.
func TestARestrictedTokenEndsWithinTheBound(t *testing.T) {
	t.Parallel()
	if sum := projectaccess.CacheTTL + exchange.RestrictedLifetime + edgeLiveCheck; sum > 328*time.Second {
		t.Fatalf("the cache (%s), the restricted lifetime (%s) and the edge's check (%s) sum to %s, want at most 5m28s",
			projectaccess.CacheTTL, exchange.RestrictedLifetime, edgeLiveCheck, sum)
	}
}

const oneProjectRule = "a restricted member's machine login names exactly one project"

func (f *exchangeFixture) machineTrade(t *testing.T, machine, raw string, key *ecdsa.PrivateKey) (int, map[string]any) {
	t.Helper()
	return f.exchange(t, withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), raw), key)
}

func (f *exchangeFixture) tokensOf(t *testing.T, session string) int {
	t.Helper()
	var stored int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from oauth_access_tokens where request #>> '{session,extra,session}' = $1`, session).Scan(&stored); err != nil {
		t.Fatalf("count the tokens of %s: %v", session, err)
	}
	return stored
}

func expiresIn(t *testing.T, body map[string]any) time.Duration {
	t.Helper()
	seconds, ok := body["expires_in"].(float64)
	if !ok || seconds <= 0 {
		t.Fatalf("the token answer %v names no expires_in", body)
	}
	return time.Duration(seconds) * time.Second
}

func (f *exchangeFixture) introspectedLifetime(t *testing.T, token string) time.Duration {
	t.Helper()
	answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
	if err != nil || !answer.Active || answer.ExpiresAt == 0 {
		t.Fatalf("Introspect = %+v, %v; want a live token with an exp", answer, err)
	}
	return time.Until(time.Unix(answer.ExpiresAt, 0))
}

// If this test fails because it is brittle, delete it.
func TestARestrictedMembersMachineTradeIsNamedToItsOneProject(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		lifetime time.Duration
		want     time.Duration
	}{
		{"BROKER_ACCESS_TOKEN_SECONDS at 3600", time.Hour, exchange.RestrictedLifetime},
		{"BROKER_ACCESS_TOKEN_SECONDS at 30", 30 * time.Second, 30 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			access := newFakeAccess()
			access.kinds[person] = projectaccess.MemberRestricted
			access.public = []string{project}
			f := newExchangeFixture(t, func(cfg *oauth.Config) {
				cfg.Exchange.Projects = access
				cfg.AccessLifetime = c.lifetime
			})
			key := newKey(t)
			machine := f.devBoxToken(t, key, person)

			status, body := f.machineTrade(t, machine, project, key)
			token := accessTokenOf(t, status, body)
			answer, err := f.provider.IntrospectAs(context.Background(), token, testReader)
			if err != nil || !answer.Active || answer.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(answer.Projects, []string{project}) {
				t.Fatalf("a restricted member's trade asking for %s introspects as %+v (%v), want project scope %s naming exactly [%s]",
					project, answer, err, oauthwire.ProjectScopeNamed, project)
			}
			if answer.Person != person || answer.Session != "ada-devbox" {
				t.Fatalf("Introspect = %+v, want the session ada-devbox acting for %s", answer, person)
			}
			if got := expiresIn(t, body); got > c.want {
				t.Fatalf("the trade's expires_in is %s, want at most %s", got, c.want)
			}
			if got := f.introspectedLifetime(t, token); got > c.want {
				t.Fatalf("the token's introspected exp is %s away, want at most %s", got, c.want)
			}

			for _, asked := range []string{"", "PRIV " + project} {
				status, body := f.machineTrade(t, machine, asked, key)
				refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", oneProjectRule)
				if description, _ := body["error_description"].(string); !strings.Contains(description, "AGENT_SECRETS_PROJECTS") {
					t.Fatalf("the refusal of a trade asking for %q reads %q, want it to say how to name the one project", asked, description)
				}
			}
			status, body = f.machineTrade(t, machine, "SECRET", key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names a project its person cannot see: SECRET.")
			status, body = f.machineTrade(t, machine, "PRIV", key)
			refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", "The token names the private project PRIV, and a restricted member's machine login names a public one")
		})
	}
}

func TestARestrictedTokensLifetimeCountsFromItsProjectCheck(t *testing.T) {
	t.Parallel()
	const hold = 5 * time.Second
	fake := clocktest.Held()
	fake.Set(fake.Now().Add(-hold))
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	access.public = []string{project}
	f := newExchangeFixture(t, func(cfg *oauth.Config) {
		cfg.Exchange.Projects = access
		cfg.Exchange.Clock = fake
		cfg.AccessLifetime = time.Hour
	})
	key := newKey(t)
	credential := f.newCredential(t)
	machine := f.devBoxTokenOf(t, key, person, credential)
	ctx := context.Background()

	holder, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `select 1 from launcher_credentials where id = $1 for no key update`, credential); err != nil {
		t.Fatalf("hold the launcher credential's row lock: %v", err)
	}
	request, err := http.NewRequest(http.MethodPost, f.url+"/token",
		strings.NewReader(withProjects(exchangeForm(machine, oauthwire.SubjectTokenTypeAccessToken, "ada-devbox"), project).Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("DPoP", dpopProof(t, key, f.url+"/token"))
	type answer struct {
		status int
		body   map[string]any
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		var body map[string]any
		err = json.NewDecoder(response.Body).Decode(&body)
		answered <- answer{status: response.StatusCode, body: body, err: err}
	}()

	testwait.Until(t, "the trade to wait on its launcher credential's row lock", func() (int, bool) {
		var n int
		if err := f.pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and `+lockwaittest.Waiting+`
			and query like '%from launcher_credentials%'`).Scan(&n); err != nil {
			t.Fatalf("read whether the trade waits on the lock: %v", err)
		}
		return n, n > 0
	})
	checked := fake.Now()
	fake.Advance(hold)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the trade's answer", answered)
	if result.err != nil {
		t.Fatalf("the trade: %v", result.err)
	}
	token := accessTokenOf(t, result.status, result.body)
	introspected, err := f.provider.IntrospectAs(ctx, token, testReader)
	if err != nil || !introspected.Active {
		t.Fatalf("Introspect = %+v, %v; want a live token", introspected, err)
	}
	if latest := checked.Add(exchange.RestrictedLifetime).Unix(); introspected.ExpiresAt > latest {
		t.Fatalf("the token expires %s after its trade was seen waiting past its project check, want at most %s",
			time.Unix(introspected.ExpiresAt, 0).Sub(checked).Round(time.Second), exchange.RestrictedLifetime)
	}
	if got, want := expiresIn(t, result.body), exchange.RestrictedLifetime-hold+time.Second; got > want {
		t.Fatalf("the trade's expires_in is %s, want at most %s, the lifetime less the %s it waited", got, want, hold)
	}
}

func TestARestrictedMembersMachineLoginNamesAPublicProjectByAFreshAnswerAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what       string
		change     func(*projectaccesstest.Server)
		status     int
		code, says string
	}{
		{"nothing has changed", func(*projectaccesstest.Server) {}, http.StatusOK, "", ""},
		{"the project has turned private", func(d *projectaccesstest.Server) { d.SetRow("OPEN", privateFor(servedBob)) },
			http.StatusBadRequest, "invalid_request", "The token names the private project OPEN"},
		{"Dispatch does not answer about projects", func(d *projectaccesstest.Server) { d.SetProjectsDown(true) },
			http.StatusServiceUnavailable, "temporarily_unavailable", "Dispatch could not be asked whether the token's person sees the projects it names"},
	} {
		t.Run(row.what, func(t *testing.T) {
			t.Parallel()
			f, d := newLoginsFixture(t)
			bob := f.machineLogin(t, servedBob, "bob-box")
			status, body := bob.trade(t, f, "OPEN")
			f.requireNames(t, status, body, oauthwire.ProjectScopeNamed, []string{"OPEN"}, `{}`)
			row.change(d.standIn)
			before := f.count(t, "oauth_access_tokens")
			status, body = bob.trade(t, f, "OPEN")
			expectTrade(t, "the renewal while the broker still remembers that OPEN is public", status, body, row.status, row.code, row.says)
			if row.status != http.StatusOK {
				expectNothingMinted(t, f.exchangeFixture, "the renewal", before)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAMachineTradeOfAPersonNotRestrictedKeepsThePersonScope(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{projectaccess.MemberFull, projectaccess.MemberNone} {
		t.Run(kind, func(t *testing.T) {
			access := newFakeAccess()
			access.kinds[person] = kind
			access.public = []string{project}
			f := newExchangeFixture(t, func(cfg *oauth.Config) {
				cfg.Exchange.Projects = access
				cfg.AccessLifetime = time.Hour
			})
			key := newKey(t)
			machine := f.devBoxToken(t, key, person)
			for _, c := range []struct {
				asked string
				want  []string
			}{
				{"", nil},
				{project, []string{project}},
				{"PRIV " + project, []string{project}},
			} {
				status, body := f.machineTrade(t, machine, c.asked, key)
				token := accessTokenOf(t, status, body)
				f.introspectsProjects(t, token, oauthwire.ProjectScopePerson, c.want)
				if got := expiresIn(t, body); got <= exchange.RestrictedLifetime {
					t.Fatalf("a %s member's trade asking for %q expires_in %s, want the broker's own hour", kind, c.asked, got)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARestrictedMembersTradeIsRefusedWhenDispatchRefusesOrNamesAnUnknownKind(t *testing.T) {
	t.Parallel()
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	access.public = []string{project}
	f := newExchangeFixture(t, func(cfg *oauth.Config) { cfg.Exchange.Projects = access })
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)

	access.set(func(a *fakeAccess) { a.refused = true })
	status, body := f.machineTrade(t, machine, project, key)
	refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", "BROKER_PROJECT_ACCESS_TOKEN_FILE")
	access.set(func(a *fakeAccess) { a.refused, a.kinds[person] = false, "guest" })
	status, body = f.machineTrade(t, machine, project, key)
	refusedSaying(t, status, body, http.StatusInternalServerError, "server_error", "a member kind this broker does not know")

	if stored := f.tokensOf(t, "ada-devbox"); stored != 0 {
		t.Fatalf("the refused trades stored %d tokens, want none", stored)
	}
	access.set(func(a *fakeAccess) { a.kinds[person] = projectaccess.MemberRestricted })
	status, body = f.machineTrade(t, machine, project, key)
	f.introspectsProjects(t, accessTokenOf(t, status, body), oauthwire.ProjectScopeNamed, []string{project})
	if stored := f.tokensOf(t, "ada-devbox"); stored != 1 {
		t.Fatalf("the trade answered once Dispatch answers again stored %d tokens, want 1", stored)
	}
}

func TestASelectedAccessClockKeepsTheRestrictedLifetimeClamp(t *testing.T) {
	t.Parallel()
	selected := clocktest.New(time.Now().UTC().Truncate(time.Second).Add(2 * time.Hour))
	access := newFakeAccess()
	access.kinds[person] = projectaccess.MemberRestricted
	access.public = []string{project}
	f := newExchangeFixture(t, func(c *oauth.Config) {
		c.AccessLifetime = time.Hour
		c.AccessTokenNow, c.IntrospectionNow = selected.Now, selected.Now
		c.Exchange.Clock = clocktest.WithNow(clock.Real(), selected.Now)
		c.Exchange.Projects = access
	})
	key := newKey(t)
	machine := f.devBoxToken(t, key, person)
	status, body := f.machineTrade(t, machine, project, key)
	token := accessTokenOf(t, status, body)
	f.requireAccessExpiry(t, token, body, selected.Now().Add(270*time.Second), 270)
}
