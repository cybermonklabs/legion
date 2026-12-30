package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheIntrospectionRouteAnswersTheStoredPathOnlyWhereItIsAsked(t *testing.T) {
	t.Parallel()
	const install = "example-program 1.2.3 or later"
	var asked atomic.Int64
	ts := newTestServerWith(t, withProvider(t, func(c *oauth.Config) {
		c.Paths = oauth.PathSettings{Install: install, Stored: func(_ context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
			asked.Add(1)
			if l.Session == "session-unread" {
				return sessionpath.Standing{}, errors.New("the table of the paths cannot be read")
			}
			return sessionpath.Standing{Path: "native", Place: new(int64(1)), Problem: sessionpath.ProgramTooOld}, nil
		}}
	}))
	expires := time.Now().Add(time.Hour).Truncate(time.Second)
	mint := func(session string) string {
		t.Helper()
		token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), oauthstore.MintedGrant{
			ID: session, Session: session, Principal: "ada@example.com", Subject: "ada@example.com", ExpiresAt: expires,
			Claims: oauthwire.Claims{Session: session, Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"},
				Path: "native", PathProblem: "program_too_old", Programs: []string{"legacy"}},
		}, "path-test-key")
		if err != nil {
			t.Fatalf("mint a token of %s: %v", session, err)
		}
		return token
	}
	post := func(path, contentType, body string) (int, string) {
		t.Helper()
		request, err := http.NewRequest(http.MethodPost, ts.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("Authorization", "Bearer "+ts.uiToken)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, string(raw)
	}
	plain := func(session string) string {
		return fmt.Sprintf(`{"active":true,"session":%q,"person":"ada@example.com","project_scope":"person","projects":["ACME"],"exp":%d,"valid_for":6,"client_id":"dispatch-token-exchange","jkt":"path-test-key"`,
			session, expires.Unix())
	}
	for _, row := range []struct {
		name, session, asks string
		path                string
		questions           int64
	}{
		{name: "without the question", session: "session-plain"},
		{name: "with a question that this broker does not know", session: "session-later", asks: "example-later-question"},
		{name: "with the question", session: "session-asked", asks: "stored", questions: 1,
			path: `,"envoy_stored_path":"native","envoy_stored_path_place":1,"envoy_path_problem":"program_too_old","envoy_path_install":"` + install + `"`},
		{name: "with the question about a path that cannot be read", session: "session-unread", asks: "stored", questions: 1,
			path: `,"envoy_stored_path":"unknown","envoy_path_problem":"try_again"`},
	} {
		form := url.Values{"token": {mint(row.session)}}
		if row.asks != "" {
			form.Set("envoy_path", row.asks)
		}
		asked.Store(0)
		status, body := post("/v1/oauth/introspect", "application/x-www-form-urlencoded", form.Encode())
		if want := plain(row.session) + row.path + "}\n"; status != http.StatusOK || body != want {
			t.Errorf("the introspection %s = %d %s, want 200 %s", row.name, status, body, want)
		}
		if got := asked.Load(); got != row.questions {
			t.Errorf("the introspection %s asked for the stored path %d times, want %d", row.name, got, row.questions)
		}
	}

	asked.Store(0)
	token := mint("session-batch")
	if status, body := post(introspectionBatchPath, "application/json", fmt.Sprintf(`{"tokens":[%q]}`, token)); status != http.StatusOK ||
		body != `{"results":[{"answer":`+plain("session-batch")+"}}]}\n" || asked.Load() != 0 {
		t.Errorf("the batch route = %d %s after %d questions, want the answer without a path and no question", status, body, asked.Load())
	}
	if status, body := post(introspectionBatchPath, "application/json", fmt.Sprintf(`{"tokens":[%q],"envoy_path":"stored"}`, token)); status != http.StatusBadRequest ||
		!strings.Contains(body, "INVALID_REQUEST") {
		t.Errorf("the batch route asked for a path = %d %s, want 400 INVALID_REQUEST", status, body)
	}
}

func TestOnlyAListenerSaysThatItServesASession(t *testing.T) {
	t.Parallel()
	const readerAccount = "system:serviceaccount:example-ns:example-token-reader"
	var asked, served atomic.Int64
	answers := func(count *atomic.Int64, path string) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
		return func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			count.Add(1)
			return sessionpath.Standing{Path: path, Place: new(int64(0))}, nil
		}
	}
	provider := withProvider(t, func(c *oauth.Config) {
		c.Paths = oauth.PathSettings{Stored: answers(&asked, "none"), Serves: answers(&served, "legacy")}
	})
	ts := newTestServerWith(t, func(d *api.Deps) {
		provider(d)
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
		d.APIAccounts[inCluster(readerAccount)] = ciphertest.Caller(t, "token-reader")
	})
	token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), oauthstore.MintedGrant{
		ID: "session-served", Session: "session-served", Principal: "ada@example.com", Subject: "ada@example.com", ExpiresAt: time.Now().Add(time.Hour),
		Claims: oauthwire.Claims{Session: "session-served", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"}},
	}, "serves-test-key")
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	const stored, word = "envoy_path=stored", "envoy_serves=legacy"
	for _, row := range []struct {
		name, account, form string
		status              int
		answer              string
		asked, served       int64
	}{
		{"a-listener-that-serves", listenerAccount, stored + "&" + word, http.StatusOK, `"envoy_stored_path":"legacy"`, 0, 1},
		{"a-listener-that-asks", listenerAccount, stored, http.StatusOK, `"envoy_stored_path":"none"`, 1, 0},
		{"dispatch-that-serves", dispatchAccount, stored + "&" + word, http.StatusForbidden, "ACCOUNT_LACKS_POWER", 0, 0},
		{"dispatch-that-asks", dispatchAccount, stored, http.StatusOK, `"envoy_stored_path":"none"`, 1, 0},
		{"a-reader-that-serves", readerAccount, stored + "&" + word, http.StatusForbidden, "ACCOUNT_LACKS_POWER", 0, 0},
		{"a-reader-that-asks", readerAccount, stored, http.StatusOK, `"envoy_stored_path":"none"`, 1, 0},
		{"the-word-alone", listenerAccount, word, http.StatusBadRequest, "INVALID_REQUEST", 0, 0},
		{"another-path", listenerAccount, stored + "&envoy_serves=native", http.StatusBadRequest, "INVALID_REQUEST", 0, 0},
		{"no-path", listenerAccount, stored + "&envoy_serves=", http.StatusBadRequest, "INVALID_REQUEST", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			asked.Store(0)
			served.Store(0)
			status, body := ts.raw(t, http.MethodPost, "/v1/oauth/introspect", map[string]string{
				"Content-Type": "application/x-www-form-urlencoded", "Authorization": "Bearer " + ts.accountToken(t, row.account, "", time.Hour),
			}, strings.NewReader("token="+url.QueryEscape(token)+"&"+row.form))
			if status != row.status || !strings.Contains(string(body), row.answer) {
				t.Errorf("the introspection = %d %s, want %d with %s", status, body, row.status, row.answer)
			}
			if asked.Load() != row.asked || served.Load() != row.served {
				t.Errorf("it asked for the path %d times and told the store %d times that the session is served, want %d and %d", asked.Load(), served.Load(), row.asked, row.served)
			}
		})
	}
}

func TestTheOnlyPathIsNamedWhereThePathsCannotBeRead(t *testing.T) {
	t.Parallel()
	stands := func(path string) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
		return func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{Path: path, Place: new(int64(0))}, nil
		}
	}
	fails := func(err error) func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
		return func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{}, err
		}
	}
	answers := map[string]func(context.Context, sessionpath.Login) (sessionpath.Standing, error){
		"away": fails(errors.New("the database of the paths refuses the connection")),
		"slow": func(ctx context.Context, _ sessionpath.Login) (sessionpath.Standing, error) {
			<-ctx.Done()
			return sessionpath.Standing{}, ctx.Err()
		},
		"restoring": func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Store{}.Stored(ctx, sessionpath.Rules{Offer: sessionpath.Restoring}, l)
		},
		"later": fails(sessionpath.ErrUnknownPath), "legacy": stands("legacy"), "native": stands("native"), "none": stands("none"),
	}
	dispatch := projectaccesstest.NewServer(t, nil, map[string]string{heldAda: projectaccess.MemberFull, servedBob: projectaccess.MemberFull})
	dispatch.SetHeld(heldAda, true)
	serve := func(install string) *testServer {
		return newTestServerWith(t, func(d *api.Deps) {
			access := projectaccess.New(dispatch.URL, &brokerAccount{bearer: dispatch.Token}, nil)
			access.Keep(d.Enroll.Store, nil, nil)
			ask := func(ctx context.Context, l sessionpath.Login) (sessionpath.Standing, error) {
				database, _, _ := strings.Cut(l.Session, "-")
				return answers[database](ctx, l)
			}
			withProvider(t, func(c *oauth.Config) {
				c.Exchange.Hold = hold.New(hold.Config{Access: access})
				c.Paths = oauth.PathSettings{Install: install, Stored: ask, Serves: ask, Hub: identity.Account{Kind: "nats", Address: "auth"},
					ListDiffers: func(context.Context, string, sessionlist.List) ([]string, error) { return nil, nil }}
			})(d)
			d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
		})
	}
	servers := map[string]*testServer{"never_offered": serve(""), "offered": serve("example-program 1.2.3 or later")}
	told := func(path, problem string) func(*oauthstore.MintedGrant) {
		return func(g *oauthstore.MintedGrant) { g.Claims.Path, g.Claims.PathProblem = path, problem }
	}
	const (
		only    = `{"envoy_only_path":"legacy","envoy_path_problem":"try_again","envoy_stored_path":"unknown"}`
		unknown = `{"envoy_path_problem":"try_again","envoy_stored_path":"unknown"}`
	)
	for _, row := range []struct {
		stack, database, token string
		change                 func(*oauthstore.MintedGrant)
		want                   string
	}{
		{"never_offered", "away", "told_legacy", told("legacy", ""), only},
		{"never_offered", "away", "told_nothing", told("", ""), only},
		{"never_offered", "away", "told_to_try_again", told("", "try_again"), only},
		{"never_offered", "away", "that_leaves_the_hub_out", func(g *oauthstore.MintedGrant) {
			g.Claims.Introspectors = []string{"kubernetes:" + listenerAccount}
		}, only},
		{"never_offered", "slow", "told_legacy", told("legacy", ""), only},
		{"never_offered", "restoring", "told_legacy", told("legacy", ""), only},
		{"offered", "away", "told_legacy", told("legacy", ""), unknown},
		{"offered", "slow", "told_legacy", told("legacy", ""), unknown},
		{"offered", "restoring", "told_legacy", told("legacy", ""), unknown},
		{"never_offered", "later", "told_legacy", told("legacy", ""), unknown},
		{"never_offered", "away", "told_native", told("native", ""), unknown},
		{"never_offered", "away", "that_only_reads", func(g *oauthstore.MintedGrant) {
			g.Scopes = []string{oauthwire.ScopeRead}
			g.Claims.Person, g.Claims.Service, g.Claims.ProjectScope, g.Claims.Projects = "", "example-reader", oauthwire.ProjectScopeNone, []string{}
		}, unknown},
		{"never_offered", "away", "of_a_held_person", func(g *oauthstore.MintedGrant) {
			g.Subject, g.Principal, g.Claims.Person = heldAda, heldAda, heldAda
		}, unknown},
		{"never_offered", "legacy", "told_legacy", told("legacy", ""), `{"envoy_stored_path":"legacy","envoy_stored_path_place":0}`},
		{"never_offered", "native", "told_legacy", told("legacy", ""), `{"envoy_stored_path":"native","envoy_stored_path_place":0}`},
		{"never_offered", "none", "told_legacy", told("legacy", ""), `{"envoy_stored_path":"none","envoy_stored_path_place":0}`},
	} {
		t.Run(row.stack+"/"+row.database+"/"+row.token, func(t *testing.T) {
			t.Parallel()
			ts, session := servers[row.stack], row.database+"-"+row.token
			grant := oauthstore.MintedGrant{ID: session, Session: session, Principal: servedBob, Subject: servedBob, ExpiresAt: time.Now().Add(time.Hour),
				Claims: oauthwire.Claims{Session: session, Person: servedBob, ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"}}}
			row.change(&grant)
			grant.Claims.Session = session
			token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), grant, "only-path-test-key")
			if err != nil {
				t.Fatalf("mint a token: %v", err)
			}
			for _, question := range []struct{ name, form, want string }{
				{"that asks for the path", "&envoy_path=stored", row.want},
				{"that serves the session", "&envoy_path=stored&envoy_serves=legacy", row.want},
				{"that does not ask for the path", "", "{}"},
			} {
				status, body := ts.raw(t, http.MethodPost, "/v1/oauth/introspect", map[string]string{
					"Content-Type": "application/x-www-form-urlencoded", "Authorization": "Bearer " + ts.accountToken(t, listenerAccount, "", time.Hour),
				}, strings.NewReader("token="+url.QueryEscape(token)+question.form))
				var answer map[string]any
				if err := json.Unmarshal(body, &answer); err != nil || status != http.StatusOK || answer["active"] != true {
					t.Errorf("the question %s is answered %d %s, %v; want the live token", question.name, status, body, err)
					continue
				}
				maps.DeleteFunc(answer, func(member string, _ any) bool { return !strings.HasPrefix(member, "envoy_") })
				if path, err := json.Marshal(answer); err != nil || string(path) != question.want {
					t.Errorf("the question %s is answered %s, %v; want %s", question.name, path, err, question.want)
				}
			}
		})
	}
}
