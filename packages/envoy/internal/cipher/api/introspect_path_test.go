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

	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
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
			return sessionpath.Standing{Path: "native", Problem: sessionpath.ProgramTooOld}, nil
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
		return fmt.Sprintf(`{"active":true,"session":%q,"person":"ada@example.com","project_scope":"person","projects":["ACME"],"exp":%d,"valid_for":8,"client_id":"dispatch-token-exchange","jkt":"path-test-key"`,
			session, expires.Unix())
	}
	use := func(session string) string {
		return fmt.Sprintf(`,"session_use":{"number":0,"kind":"use","session":%q,"principal":"ada@example.com","person":"ada@example.com","service":"","held_for":null,"project_scope":"person","projects":["ACME"],"first_token_at":null,"principals":[],"use_number":null,"own":null,"covered_by":[]}`,
			session)
	}
	for _, row := range []struct {
		name, session, asks string
		path                string
		questions           int64
	}{
		{name: "without the question", session: "session-plain"},
		{name: "with a question that this broker does not know", session: "session-later", asks: "example-later-question"},
		{name: "with the question", session: "session-asked", asks: "stored", questions: 1,
			path: `,"envoy_stored_path":"native","envoy_path_problem":"program_too_old","envoy_path_install":"` + install + `"`},
		{name: "with the question about a path that cannot be read", session: "session-unread", asks: "stored", questions: 1,
			path: `,"envoy_stored_path":"unknown","envoy_path_problem":"try_again"`},
	} {
		form := url.Values{"token": {mint(row.session)}}
		if row.asks != "" {
			form.Set("envoy_path", row.asks)
		}
		asked.Store(0)
		status, body := post("/v1/oauth/introspect", "application/x-www-form-urlencoded", form.Encode())
		if want := plain(row.session) + row.path + use(row.session) + "}\n"; status != http.StatusOK || body != want {
			t.Errorf("the introspection %s = %d %s, want 200 %s", row.name, status, body, want)
		}
		if got := asked.Load(); got != row.questions {
			t.Errorf("the introspection %s asked for the stored path %d times, want %d", row.name, got, row.questions)
		}
	}

	asked.Store(0)
	token := mint("session-batch")
	if status, body := post(introspectionBatchPath, "application/json", fmt.Sprintf(`{"tokens":[%q]}`, token)); status != http.StatusOK ||
		!strings.HasPrefix(body, `{"results":[{"answer":`+plain("session-batch")) || strings.Contains(body, `"envoy_`) || asked.Load() != 0 {
		t.Errorf("the batch route = %d %s after %d questions, want the answer without a path and no question", status, body, asked.Load())
	}
	if status, body := post(introspectionBatchPath, "application/json", fmt.Sprintf(`{"tokens":[%q],"envoy_path":"stored"}`, token)); status != http.StatusBadRequest ||
		!strings.Contains(body, "INVALID_REQUEST") {
		t.Errorf("the batch route asked for a path = %d %s, want 400 INVALID_REQUEST", status, body)
	}
}
