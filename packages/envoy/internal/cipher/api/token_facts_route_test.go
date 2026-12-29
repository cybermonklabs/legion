package api_test

import (
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const tokenFactsPath = "/v1/oauth/token-facts"

func (ts *testServer) factsToken(t *testing.T, session string, claims oauthwire.Claims) (remove func()) {
	t.Helper()
	claims.Session = session
	token, err := ts.deps.OAuth.MintGrantToken(testwait.Context(t), oauthstore.MintedGrant{
		ID: uuid.NewString(), Session: session, Principal: "facts-test", Subject: "facts-test", ExpiresAt: time.Now().Add(time.Hour), Claims: claims,
	}, "facts-test-key")
	if err != nil {
		t.Fatalf("issue a token of %s: %v", session, err)
	}
	return func() {
		t.Helper()
		if err := ts.sessions.DeleteAccessTokenSession(testwait.Context(t), batchSignature(token)); err != nil {
			t.Fatalf("delete the token of %s: %v", session, err)
		}
	}
}

func (ts *testServer) askFacts(t *testing.T, sessions ...string) oauthwire.TokenFacts {
	t.Helper()
	status, body := ts.ui(t, http.MethodPost, tokenFactsPath, oauthwire.TokenFactsRequest{Sessions: sessions})
	if status != http.StatusOK {
		t.Fatalf("POST %s for %q = %d %s, want 200", tokenFactsPath, sessions, status, body)
	}
	return decode[oauthwire.TokenFacts](t, body)
}

func namedFor(person string, projects ...string) oauthwire.Claims {
	return oauthwire.Claims{Person: person, ProjectScope: oauthwire.ProjectScopeNamed, Projects: projects}
}

func TestTheTokenFactsRouteAnswersEachNamedSession(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	asked := []string{"live", "gone", "both", "held", "old", "nobody", "live"}
	for _, before := range ts.askFacts(t, asked...).Sessions {
		if before.History != oauthwire.TokenHistoryUnknown || len(before.Uses) != 0 {
			t.Fatalf("before any token was issued, %s is answered %+v, want unknown", before.Session, before)
		}
	}
	started := time.Now().Add(-2 * time.Second)
	ts.factsToken(t, "live", namedFor("ada@example.com", "ACME", "BETA"))
	ts.factsToken(t, "gone", namedFor("ada@example.com", "ACME"))()
	ts.factsToken(t, "both", namedFor("ada@example.com", "ACME"))()
	ts.factsToken(t, "both", namedFor("grace@example.com", "BETA"))
	ts.factsToken(t, "held", oauthwire.Claims{Service: "example-service", HeldFor: "ada@example.com", ProjectScope: oauthwire.ProjectScopeNone, Projects: []string{}})
	if _, err := ts.Store.Pool.Exec(testwait.Context(t), `insert into sessions_before_token_facts values ('old', 'account:system:serviceaccount:example-ns:worker')`); err != nil {
		t.Fatal(err)
	}

	got := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+tokenFactsPath, jsonBody(t, oauthwire.TokenFactsRequest{Sessions: asked}),
		map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"}))
	if got.status != http.StatusOK || got.header.Get("Cache-Control") != "no-store" {
		t.Fatalf("POST %s = %d, Cache-Control %q: %s; want 200 and no-store", tokenFactsPath, got.status, got.header.Get("Cache-Control"), got.body)
	}
	for _, of := range decode[oauthwire.TokenFacts](t, got.body).Sessions {
		for _, use := range of.Uses {
			if use.FirstTokenAt == nil || use.FirstTokenAt.Before(started) || use.FirstTokenAt.After(time.Now()) {
				t.Errorf("the first token of %s is answered at %v, want when it was issued, after %s", of.Session, use.FirstTokenAt, started)
			}
		}
	}
	const issued = `"first_token_at":"<issued>"}`
	live := `{"session":"live","history":"recorded","uses":[{"person":"ada@example.com","service":"","held_for":null,"project_scope":"named","projects":["ACME","BETA"],` + issued + `],"principals":[]}`
	want := `{"sessions":[` + strings.Join([]string{
		live,
		`{"session":"gone","history":"recorded","uses":[{"person":"ada@example.com","service":"","held_for":null,"project_scope":"named","projects":["ACME"],` + issued + `],"principals":[]}`,
		`{"session":"both","history":"recorded","uses":[{"person":"ada@example.com","service":"","held_for":null,"project_scope":"named","projects":["ACME"],` + issued +
			`,{"person":"grace@example.com","service":"","held_for":null,"project_scope":"named","projects":["BETA"],` + issued + `],"principals":[]}`,
		`{"session":"held","history":"recorded","uses":[{"person":"","service":"example-service","held_for":"ada@example.com","project_scope":"none","projects":[],` + issued + `],"principals":[]}`,
		`{"session":"old","history":"before_records","uses":[],"principals":["account:system:serviceaccount:example-ns:worker"]}`,
		`{"session":"nobody","history":"unknown","uses":[],"principals":[]}`,
		live,
	}, ",") + "]}\n"
	if form := regexp.MustCompile(`"first_token_at":"[^"]+"`).ReplaceAllString(string(got.body), `"first_token_at":"<issued>"`); form != want {
		t.Errorf("the answer is\n%s\nwant\n%s", form, want)
	}
}

func TestNoCallerButDispatchReadsTokenFacts(t *testing.T) {
	t.Parallel()
	account := func(caller string) string { return "system:serviceaccount:example-ns:facts-" + caller }
	ts := newTestServerWith(t, func(d *api.Deps) {
		for _, caller := range api.KnownCallers() {
			d.APIAccounts[inCluster(account(caller))] = ciphertest.Caller(t, caller)
		}
	})
	ts.factsToken(t, "somebodys", namedFor("ada@example.com", "ACME"))
	ask := func(bearer, session string) string {
		t.Helper()
		headers := map[string]string{"Content-Type": "application/json"}
		if bearer != "" {
			headers["Authorization"] = "Bearer " + bearer
		}
		got := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+tokenFactsPath, jsonBody(t, oauthwire.TokenFactsRequest{Sessions: []string{session}}), headers))
		return fmt.Sprintf("%d %s", got.status, strings.ReplaceAll(string(got.body), got.id(), "<answer id>"))
	}
	refusals := map[string]string{
		"": `401 {"code":"ACCOUNT_TOKEN_INVALID"`,
		ts.accountToken(t, unlistedAccount, "", time.Hour): `403 {"code":"ACCOUNT_NOT_LISTED"`,
	}
	for _, caller := range api.KnownCallers() {
		token := ts.accountToken(t, account(caller), "", time.Hour)
		if caller == dispatchCaller {
			if got := ask(token, "somebodys"); !strings.HasPrefix(got, "200 ") || !strings.Contains(got, "ada@example.com") {
				t.Errorf("dispatch is answered %s, want 200 and the person", got)
			}
			continue
		}
		refusals[token] = `403 {"code":"ACCOUNT_LACKS_POWER","error":"the caller \"` + caller + `\" may not call POST /v1/oauth/token-facts"`
	}
	for token, want := range refusals {
		known, unknown := ask(token, "somebodys"), ask(token, "nobodys")
		if !strings.HasPrefix(known, want) || known != unknown {
			t.Errorf("a caller without the right is refused %s for a session with facts and %s for an unknown one, want %s… for both", known, unknown, want)
		}
	}
}

func TestTheTokenFactsRouteHoldsItsBounds(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	names := func(n int, name string) string {
		return `{"sessions":[` + strings.TrimSuffix(strings.Repeat(`"`+name+`",`, n), ",") + `]}`
	}
	longest := strings.Repeat("x", oauthwire.MaxTokenFactsSessionBytes)
	for _, c := range []struct {
		name, body string
		status     int
		code       string
	}{
		{"no name", names(0, ""), http.StatusBadRequest, "SESSIONS_INVALID"},
		{"no list", `{}`, http.StatusBadRequest, "SESSIONS_INVALID"},
		{"the most names", names(oauthwire.MaxTokenFactsSessions, "a-session"), http.StatusOK, ""},
		{"one name more", names(oauthwire.MaxTokenFactsSessions+1, "a-session"), http.StatusBadRequest, "SESSIONS_INVALID"},
		{"the longest name", names(1, longest), http.StatusOK, ""},
		{"a name one byte longer", names(1, longest+"x"), http.StatusBadRequest, "SESSIONS_INVALID"},
		{"an empty name", names(1, ""), http.StatusBadRequest, "SESSIONS_INVALID"},
		{"a name with a NUL", names(1, `a\u0000b`), http.StatusBadRequest, "SESSIONS_INVALID"},
		{"a null", `{"sessions":[null]}`, http.StatusBadRequest, "SESSIONS_INVALID"},
		{"a number", `{"sessions":[1]}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"another field", `{"sessions":["a-session"],"person":"ada@example.com"}`, http.StatusBadRequest, "INVALID_REQUEST"},
		{"a body past 1 MiB", names(oauthwire.MaxTokenFactsSessions, longest), http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := send(t, http.DefaultClient, request(t, http.MethodPost, ts.URL+tokenFactsPath, strings.NewReader(c.body),
				map[string]string{"Authorization": "Bearer " + ts.uiToken, "Content-Type": "application/json"}))
			if got.status != c.status {
				t.Fatalf("%s = %d %.200s, want %d", c.name, got.status, got.body, c.status)
			}
			if c.status != http.StatusOK {
				if code := decode[wireError](t, got.body).Code; code != c.code {
					t.Errorf("%s is refused %s, want %s", c.name, code, c.code)
				}
				return
			}
			if answered, asked := len(decode[oauthwire.TokenFacts](t, got.body).Sessions), strings.Count(c.body, `"`)/2-1; answered != asked {
				t.Errorf("%s is answered with %d items, want %d", c.name, answered, asked)
			}
		})
	}
}

//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestNoLineAndNoAuditRowNamesWhoUsedASession(t *testing.T) {
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(listenerAccount)] = ciphertest.Caller(t, listenerCaller)
	})
	ts.factsToken(t, "quiet-session", namedFor("quiet-person@example.com", "QUIET"))
	audited := func() string {
		return ts.column(t, `select count(*)::text from audit`)[0]
	}
	rows := audited()
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	call := func(bearer string, want int, sessions ...string) {
		t.Helper()
		status, body := ts.req(t, http.MethodPost, tokenFactsPath, map[string]string{"Authorization": "Bearer " + bearer}, oauthwire.TokenFactsRequest{Sessions: sessions})
		if status != want {
			t.Fatalf("POST %s = %d %s, want %d", tokenFactsPath, status, body, want)
		}
		if want != http.StatusOK && strings.Contains(strings.ToLower(string(body)), "quiet") {
			t.Errorf("the refusal %s names the session or who used it", body)
		}
	}
	call(ts.uiToken, http.StatusOK, "quiet-session")
	if lines := capture.Records(); len(lines) != 0 {
		t.Errorf("an answered read wrote %d lines, want none: %v", len(lines), lines)
	}
	call(ts.uiToken, http.StatusBadRequest, "quiet-session", strings.Repeat("quiet", 60))
	call(ts.accountToken(t, listenerAccount, "", time.Hour), http.StatusForbidden, "quiet-session")
	if _, err := ts.Store.Pool.Exec(testwait.Context(t), `alter table oauth_token_facts rename to moved`); err != nil {
		t.Fatal(err)
	}
	call(ts.uiToken, http.StatusServiceUnavailable, "quiet-session")

	var messages []string
	for _, record := range capture.Records() {
		messages = append(messages, record.Message)
		line := record.Message
		record.Attrs(func(a slog.Attr) bool {
			line += fmt.Sprintf(" %s=%v", a.Key, a.Value.Any())
			return true
		})
		if strings.Contains(strings.ToLower(line), "quiet") {
			t.Errorf("the line %q names the session or who used it", line)
		}
	}
	if want := []string{"broker: answer refused", "broker: answer refused", "broker: read token facts failed"}; !slices.Equal(messages, want) {
		t.Errorf("the lines are %q, want %q", messages, want)
	}
	if now := audited(); now != rows {
		t.Errorf("the audit table holds %s rows after the reads, want the %s from before", now, rows)
	}
}
