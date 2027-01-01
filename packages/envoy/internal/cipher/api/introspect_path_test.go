package api_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
		token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
			ID: session, Session: session, Principal: "ada@example.com", Subject: "ada@example.com", ExpiresAt: expires,
			Claims: oauthwire.Claims{Session: session, Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"},
				Path: "native", PathProblem: "program_too_old", Programs: []string{"legacy"}},
		}), "path-test-key")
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
	const authority = `,"authority":{"scope":"person","read_only":false,"approve_only":false,"projects":["ACME"],"binding_generation":0,"on_behalf_of":"person:ada@example.com"}`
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
		if want := plain(row.session) + row.path + authority + "}\n"; status != http.StatusOK || body != want {
			t.Errorf("the introspection %s = %d %s, want 200 %s", row.name, status, body, want)
		}
		if got := asked.Load(); got != row.questions {
			t.Errorf("the introspection %s asked for the stored path %d times, want %d", row.name, got, row.questions)
		}
	}

	asked.Store(0)
	token := mint("session-batch")
	if status, body := post(introspectionBatchPath, "application/json", fmt.Sprintf(`{"tokens":[%q]}`, token)); status != http.StatusOK ||
		body != `{"results":[{"answer":`+plain("session-batch")+authority+"}}]}\n" || asked.Load() != 0 {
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
	token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), storetest.Grant(t, ts.sessions, oauthstore.MintedGrant{
		ID: "session-served", Session: "session-served", Principal: "ada@example.com", Subject: "ada@example.com", ExpiresAt: time.Now().Add(time.Hour),
		Claims: oauthwire.Claims{Session: "session-served", Person: "ada@example.com", ProjectScope: oauthwire.ProjectScopePerson, Projects: []string{"ACME"}},
	}), "serves-test-key")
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
