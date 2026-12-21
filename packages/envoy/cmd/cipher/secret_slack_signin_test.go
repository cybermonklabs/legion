package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The stand-in Slack's sign-in and the code the form trades for it. None is a credential, and no
// output of a form may hold one.
const (
	slackTestClientID = "4242424242.1717171717"
	slackTestCode     = "4724469134.4644010092847.code-not-a-secret"
	slackTestAccess   = "xoxp-access-not-a-secret"
	slackTestRefresh  = "xoxe-1-refresh-not-a-secret"
	// slackTestTeam is the workspace slackRotatingAnswer's sign-in is made in, which each test
	// broker of a Slack sign-in serves (slackSettings).
	slackTestTeam = "T012345"
)

// slackSettings is settings with the workspace slackRotatingAnswer's sign-in is made in as the one
// the broker serves a Slack sign-in made in (Settings.SlackTeams).
func slackSettings(settings Settings) Settings {
	settings.SlackTeams = []string{slackTestTeam}
	return settings
}

// onEachSlackStore is onEachStore with a broker that serves a sign-in made in slackTestTeam.
func onEachSlackStore(t *testing.T, test func(t *testing.T, store typeStore, broker *secretBroker)) {
	onEachStoreRig(t, func(t *testing.T, rig storeRig) {
		test(t, rig.store, startSecretBrokerWith(t, slackSettings(rig.settings), rig.answer))
	})
}

// slackTestAuthorize is the authorization endpoint the Slack MCP server's metadata names
// (https://mcp.slack.com/.well-known/oauth-authorization-server), which the form's link opens.
const slackTestAuthorize = "https://slack.com/oauth/v2_user/authorize"

// slackRotatingAnswer is oauth.v2.user.access's answer for an app that rotates its tokens: the
// fields of Slack's own example (https://docs.slack.dev/reference/methods/oauth.v2.user.access),
// and the refresh token and expiry that rotation adds.
const slackRotatingAnswer = `{"ok": true, "access_token": "` + slackTestAccess + `", "token_type": "Bearer", "scope": "chat:write", "user_id": "U12345", "app_id": "A12345", "team": {"id": "T012345", "name": "Example Workspace"}, "enterprise": null, "is_enterprise_install": false, "refresh_token": "` + slackTestRefresh + `", "expires_in": 43200}`

// slackRevokedAnswer is auth.revoke's answer to a revoke it made, Slack's own example
// (https://docs.slack.dev/reference/methods/auth.revoke).
const slackRevokedAnswer = `{"ok": true, "revoked": true}`

// slackTestScopes is what the fake's protected-resource metadata advertises, as
// https://mcp.slack.com/.well-known/oauth-protected-resource does.
var slackTestScopes = []string{"channels:history", "search:read.public", "users:read"}

// slackFake stands in for Slack's oauth.v2.user.access, recording each exchange's form and
// answering each with answer, for the Slack MCP server's protected-resource metadata, and for
// Slack's auth.revoke, which revoke answers.
type slackFake struct {
	answer string
	mu     sync.Mutex
	forms  []url.Values
	// late, where set, runs as the fake answers each exchange, before the answer goes out.
	late   func()
	revoke http.HandlerFunc
	// others is each request the fake took at another path than the exchange's and the
	// metadata's, in order: the revokes, and any request a redirect of one sent on.
	others []slackCall
}

// slackCall is a request the fake took: its method and path, and its Authorization header.
type slackCall struct{ request, authorization string }

// useSlackFake serves a slackFake as slackTokenURL, slackResourceMetadataURL and slackRevokeURL
// for the rest of t, answering each revoke as Slack answers one it made. The form never fetches
// the authorization endpoint, so nothing stands in for it.
func useSlackFake(t *testing.T, answer string) *slackFake {
	t.Helper()
	fake := &slackFake{answer: answer, revoke: slackAnswering(http.StatusOK, slackRevokedAnswer)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/.well-known/oauth-protected-resource":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"resource": "https://mcp.slack.com", "scopes_supported": slackTestScopes})
		case r.Method == http.MethodPost && r.URL.Path == "/api/oauth.v2.user.access":
			if r.ParseForm() != nil {
				http.NotFound(w, r)
				return
			}
			fake.mu.Lock()
			fake.forms = append(fake.forms, r.PostForm)
			late := fake.late
			fake.mu.Unlock()
			if late != nil {
				late()
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, fake.answer)
		default:
			fake.mu.Lock()
			fake.others = append(fake.others, slackCall{r.Method + " " + r.URL.Path, r.Header.Get("Authorization")})
			revoke := fake.revoke
			fake.mu.Unlock()
			if r.Method == http.MethodPost && r.URL.Path == "/api/auth.revoke" {
				revoke(w, r)
				return
			}
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	restoreToken, restoreMetadata, restoreRevoke := slackTokenURL, slackResourceMetadataURL, slackRevokeURL
	slackTokenURL = server.URL + "/api/oauth.v2.user.access"
	slackResourceMetadataURL = server.URL + "/.well-known/oauth-protected-resource"
	slackRevokeURL = server.URL + "/api/auth.revoke"
	t.Cleanup(func() {
		slackTokenURL, slackResourceMetadataURL, slackRevokeURL = restoreToken, restoreMetadata, restoreRevoke
	})
	return fake
}

// slackAnswering answers status and body, as JSON, as a method of Slack's answers.
func slackAnswering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// answerLate makes late run as the fake answers each exchange, before the answer goes out.
func (f *slackFake) answerLate(late func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.late = late
}

// answerRevokes makes revoke answer each auth.revoke.
func (f *slackFake) answerRevokes(revoke http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.revoke = revoke
}

// calls is each request the fake took at another path than the exchange's and the metadata's,
// in order.
func (f *slackFake) calls() []slackCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.others)
}

// exchanges is the form of each exchange the fake was sent, in order.
func (f *slackFake) exchanges() []url.Values {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.forms)
}

// slackRun is a secret form run on a goroutine of its own, as a person runs it: the test reads its
// standard error as it writes it, and pastes into its standard input (paste).
type slackRun struct {
	paste  *io.PipeWriter
	stderr *logtest.Buffer
	done   chan slackRunEnd
	ended  *slackRunEnd
}

type slackRunEnd struct {
	stdout string
	code   int
}

// startSlackRun runs `agent-secrets secret <args>` on stores, with a pipe as its standard input
// that the rest of t keeps open.
func startSlackRun(t *testing.T, stores *testStores, args ...string) *slackRun {
	t.Helper()
	stdin, paste := io.Pipe()
	restore := secretStdin
	secretStdin = stdin
	t.Cleanup(func() {
		_ = paste.Close()
		secretStdin = restore
	})
	run := &slackRun{paste: paste, stderr: &logtest.Buffer{}, done: make(chan slackRunEnd, 1)}
	go func() {
		var stdout bytes.Buffer
		code := runSecretForms(stores.env(), args, &stdout, run.stderr)
		run.done <- slackRunEnd{stdout.String(), code}
	}()
	return run
}

// link waits for the authorize link the form prints on its own line and answers its query; it
// fails t when the form ends without one.
func (r *slackRun) link(t *testing.T) url.Values {
	t.Helper()
	line := testwait.Until(t, "the Slack authorize link on the form's standard error", func() (string, bool) {
		if r.ended == nil {
			select {
			case end := <-r.done:
				r.ended = &end
			default:
			}
		}
		for line := range strings.Lines(r.stderr.String()) {
			if strings.HasPrefix(line, slackTestAuthorize+"?") {
				return strings.TrimSpace(line), true
			}
		}
		return "", r.ended != nil
	})
	if line == "" {
		t.Fatalf("the form ended with no link to %s: exit %d, stdout %q, stderr %q", slackTestAuthorize, r.ended.code, r.ended.stdout, r.stderr.String())
	}
	link, err := url.Parse(line)
	if err != nil {
		t.Fatalf("the link %q does not parse: %v", line, err)
	}
	return link.Query()
}

// send pastes line into the form's standard input.
func (r *slackRun) send(t *testing.T, line string) {
	t.Helper()
	if _, err := io.WriteString(r.paste, line); err != nil {
		t.Fatalf("paste into the form: %v", err)
	}
}

// wait waits for the form's end.
func (r *slackRun) wait(t *testing.T) slackRunEnd {
	t.Helper()
	if r.ended == nil {
		end := testwait.Receive(t, "the form's end", r.done)
		r.ended = &end
	}
	return *r.ended
}

// output is everything the form printed, on both streams.
func (r *slackRun) output() string {
	if r.ended == nil {
		return r.stderr.String()
	}
	return r.ended.stdout + r.stderr.String()
}

// refusedRedirect is a redirect address at a port this test holds and no listener can take
// (testport.Refused), so the form's listen fails and the paste is the only way back, and held,
// the address the form fails to listen at.
func refusedRedirect(t *testing.T) (redirect, held string) {
	t.Helper()
	held = testport.Refused(t)
	_, port, err := net.SplitHostPort(held)
	if err != nil {
		t.Fatal(err)
	}
	return "http://localhost:" + port + "/callback", held
}

// slackCreateArgs is a create of the slack-login secret SLACK_LOGIN that signs in with Slack's
// redirect to redirect.
func slackCreateArgs(redirect string) []string {
	return []string{"create", "SLACK_LOGIN", "--owner", "ada@example.com", "--tier", policy.TierAgent, "--type", policy.TypeSlackLogin, "--slack-client-id", slackTestClientID, "--slack-redirect-uri", redirect}
}

// redirected is the address a browser is sent to at redirect with query, as a person pastes it.
func redirected(redirect string, query url.Values) string {
	return redirect + "?" + query.Encode() + "\n"
}

// requireAuthorizeLink fails t unless link, an authorize link's query, asks Slack for a code for
// the test's client back at redirect, under an S256 PKCE challenge and a state, for the Slack MCP
// server's resource and the scopes its protected-resource metadata advertises, as omp's own
// sign-in asks for them.
func requireAuthorizeLink(t *testing.T, link url.Values, redirect string) {
	t.Helper()
	for key, want := range map[string]string{"response_type": "code", "client_id": slackTestClientID, "redirect_uri": redirect, "code_challenge_method": "S256", "resource": "https://mcp.slack.com", "scope": strings.Join(slackTestScopes, " ")} {
		if got := link.Get(key); got != want {
			t.Errorf("the link's %s = %q, want %q (link %v)", key, got, want, link)
		}
	}
	if link.Get("state") == "" || link.Get("code_challenge") == "" {
		t.Errorf("the link %v; want a state and a code_challenge", link)
	}
}

// requireExchange fails t unless form, the one exchange Slack was sent, trades slackTestCode for
// the test's client at redirect with the resource the link named, and a verifier of 32 random
// bytes whose S256 is challenge, the link's. It answers the verifier.
func requireExchange(t *testing.T, forms []url.Values, redirect, challenge string) string {
	t.Helper()
	if len(forms) != 1 {
		t.Fatalf("Slack was sent %d exchanges: %v; want one", len(forms), forms)
	}
	form := forms[0]
	for key, want := range map[string]string{"grant_type": "authorization_code", "code": slackTestCode, "redirect_uri": redirect, "client_id": slackTestClientID, "resource": "https://mcp.slack.com"} {
		if got := form.Get(key); got != want {
			t.Errorf("the exchange's %s = %q, want %q", key, got, want)
		}
	}
	if form.Has("client_secret") {
		t.Errorf("the exchange sends a client_secret; a PKCE sign-in has none")
	}
	verifier := form.Get("code_verifier")
	raw, err := base64.RawURLEncoding.DecodeString(verifier)
	sum := sha256.Sum256([]byte(verifier))
	if err != nil || len(raw) != 32 || base64.RawURLEncoding.EncodeToString(sum[:]) != challenge {
		t.Errorf("the exchange's code_verifier %q: decodes %v to %d bytes, S256 %q; want 32 base64url bytes whose S256 is the link's challenge %q", verifier, err, len(raw), base64.RawURLEncoding.EncodeToString(sum[:]), challenge)
	}
	return verifier
}

// requireStoredSignIn fails t unless value is the slack-login value of the stand-in's sign-in,
// exchanged at a moment from before to after: its two tokens, the test's client and no client
// secret, the Slack method the broker refreshes at, the resource the link asked for, and an expiry
// of expires_in seconds from the exchange, to the second.
func requireStoredSignIn(t *testing.T, value string, before, after time.Time) {
	t.Helper()
	decoded, err := secrets.ParseValue(policy.TypeSlackLogin, value)
	if err != nil {
		t.Fatalf("the stored value is no slack-login value: %v", err)
	}
	got := decoded.SlackLogin
	expires := got.Expires
	got.Expires = time.Time{}
	want := secrets.SlackLoginValue{ClientID: slackTestClientID, TokenURL: "https://slack.com/api/oauth.v2.user.access", Resource: "https://mcp.slack.com", RefreshToken: slackTestRefresh, AccessToken: slackTestAccess, TeamID: slackTestTeam, UserID: "U12345"}
	if got != want {
		t.Fatalf("the stored sign-in = %+v, want %+v", got, want)
	}
	if earliest, latest := before.Add(12*time.Hour).Truncate(time.Second), after.Add(12*time.Hour); expires.Before(earliest) || expires.After(latest) {
		t.Fatalf("the stored access token expires at %s; want 43200 s after the exchange, from %s to %s", expires, earliest, latest)
	}
}

// requireNoCredential fails t when output holds a token of the sign-in, its code or, where the
// exchange was made, its verifier.
func requireNoCredential(t *testing.T, output string, verifier string) {
	t.Helper()
	for _, credential := range []string{slackTestAccess, slackTestRefresh, slackTestCode, verifier} {
		if credential != "" && strings.Contains(output, credential) {
			t.Fatalf("the form printed %q: %q", credential, output)
		}
	}
}

// TestASlackSignInPastedBackIsStoredAsASlackLogin: `secret create --type slack-login
// --slack-client-id` reads no value. It prints a link to Slack's authorization with a PKCE S256
// challenge, and takes back the address the browser was sent to, pasted into standard input, here
// because the redirect's port is held so its listen fails, which it says. It trades the code for
// the sign-in at oauth.v2.user.access with the verifier of the link's challenge and the same
// redirect, and stores the sign-in as the slack-login value the broker refreshes from, on each
// store, with the broker's reread after it, and revokes nothing. No output holds a token, the code
// or the verifier.
//
// The production changes that fail it: a verifier the challenge is not drawn from, a redirect_uri
// in the exchange other than the link's, a stored value with the test server's URL in place of
// Slack's method or without the resource, an expiry not counted from the exchange, a create that
// reads standard input as the value, and a revoke of a sign-in that came back in time.
func TestASlackSignInPastedBackIsStoredAsASlackLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	onEachSlackStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		fake := useSlackFake(t, slackRotatingAnswer)
		redirect, held := refusedRedirect(t)
		run := startSlackRun(t, store.stores(), slackCreateArgs(redirect)...)
		link := run.link(t)
		requireAuthorizeLink(t, link, redirect)
		before := time.Now()
		run.send(t, redirected(redirect, url.Values{"code": {slackTestCode}, "state": {link.Get("state")}}))
		end := run.wait(t)
		after := time.Now()
		if end.code != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0", end.code, end.stdout, run.stderr.String())
		}
		verifier := requireExchange(t, fake.exchanges(), redirect, link.Get("code_challenge"))
		requireStoredSignIn(t, store.value(t, "SLACK_LOGIN"), before, after)
		if got := store.tags(t, "SLACK_LOGIN")[policy.TagType]; got != policy.TypeSlackLogin {
			t.Fatalf("SLACK_LOGIN's type tag = %q, want %s", got, policy.TypeSlackLogin)
		}
		if rereads, _ := broker.recorded(); !slices.Equal(rereads, []string{"SLACK_LOGIN"}) {
			t.Fatalf("rereads %v; want SLACK_LOGIN once", rereads)
		}
		if !strings.Contains(run.stderr.String(), held) {
			t.Fatalf("stderr %q does not say the listen at %s failed", run.stderr.String(), held)
		}
		if calls := fake.calls(); len(calls) != 0 {
			t.Fatalf("Slack was sent %v beside the exchange; a sign-in that came back in time revokes nothing", calls)
		}
		requireNoCredential(t, run.output(), verifier)
		if says := "Signed in to Slack as the user U12345, in the workspace " + slackTestTeam + "."; !strings.Contains(run.stderr.String(), says) {
			t.Fatalf("stderr %q does not name the Slack user and workspace: want %q", run.stderr.String(), says)
		}
		// secret show names whose Slack account the secret spends, read from its value, and
		// prints nothing else of it.
		shown, stderr, code := runSecretOn(t, store.stores(), "show", "SLACK_LOGIN")
		if code != 0 || !strings.Contains(shown, "slack_user: U12345\nslack_team: "+slackTestTeam+"\n") {
			t.Fatalf("secret show: exit %d, stdout %q, stderr %q; want the Slack user and workspace", code, shown, stderr)
		}
		requireNoCredential(t, shown+stderr, verifier)
	})
}

// TestSecretSetSignsInToSlackOverASlackLogin: `secret set NAME --slack-client-id` on a slack-login
// secret runs the same sign-in and stores the new sign-in over the one the secret held, with the
// broker's reread after it.
//
// The production change that fails it: a set that reads standard input, or keeps the value it
// held, when --slack-client-id is given.
func TestSecretSetSignsInToSlackOverASlackLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	onEachSlackStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		fake := useSlackFake(t, slackRotatingAnswer)
		putSecret(t, store, policytest.TypeSecret("SLACK_LOGIN", "ada@example.com", policy.TierAgent, policy.TypeSlackLogin, policytest.TypeValue(policy.TypeSlackLogin)))
		redirect, _ := refusedRedirect(t)
		run := startSlackRun(t, store.stores(), "set", "SLACK_LOGIN", "--slack-client-id", slackTestClientID, "--slack-redirect-uri", redirect)
		link := run.link(t)
		requireAuthorizeLink(t, link, redirect)
		before := time.Now()
		run.send(t, redirected(redirect, url.Values{"state": {link.Get("state")}, "code": {slackTestCode}}))
		end := run.wait(t)
		after := time.Now()
		if end.code != 0 {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0", end.code, end.stdout, run.stderr.String())
		}
		verifier := requireExchange(t, fake.exchanges(), redirect, link.Get("code_challenge"))
		requireStoredSignIn(t, store.value(t, "SLACK_LOGIN"), before, after)
		if rereads, _ := broker.recorded(); !slices.Equal(rereads, []string{"SLACK_LOGIN"}) {
			t.Fatalf("rereads %v; want SLACK_LOGIN once", rereads)
		}
		requireNoCredential(t, run.output(), verifier)
	})
}

// TestASlackSignInThatIsRefusedStoresNothing: a sign-in whose redirect is not this sign-in's (its
// state is another), that Slack refused in the browser (error=access_denied), whose code Slack's
// exchange refuses ("ok": false, invalid_code), or whose answer holds no refresh token, which the
// broker needs to keep the sign-in, is refused: the create exits 1, the secret is not in the
// store, the code is traded only where the redirect was this sign-in's and carried one, and a
// refusal Slack made is named by its code. So is a create whose redirect cannot be listened at and
// whose standard input ends with no address, since nothing can bring the code back. No output
// holds a token, the code or the verifier.
//
// The production changes that fail it: a state compared to nothing, a redirect's error read as no
// code at all or not named, Slack's "ok": false read as an answer, a sign-in stored without a
// refresh token, and a form that waits on with no listener and no standard input left.
func TestASlackSignInThatIsRefusedStoresNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	for _, row := range []struct {
		name   string
		answer string
		// paste is what the person pastes, given the link's state; "" closes standard input.
		paste     func(redirect, state string) string
		exchanged bool
		says      string
		// hides is text of the redirect that no output may quote, "" for none.
		hides string
	}{
		{"a state not this sign-in's", slackRotatingAnswer, func(redirect, _ string) string {
			return redirected(redirect, url.Values{"code": {slackTestCode}, "state": {"another-sign-ins-state"}})
		}, false, "state", ""},
		{"access_denied", slackRotatingAnswer, func(redirect, state string) string {
			return redirected(redirect, url.Values{"error": {"access_denied"}, "state": {state}})
		}, false, "access_denied", ""},
		{"an error code not of Slack's shape", slackRotatingAnswer, func(redirect, state string) string {
			return redirected(redirect, url.Values{"error": {"Denied-By-<NotSlacksShape>"}, "state": {state}})
		}, false, "not of the shape of Slack's", "NotSlacksShape"},
		{"invalid_code", `{"ok": false, "error": "invalid_code"}`, func(redirect, state string) string {
			return redirected(redirect, url.Values{"code": {slackTestCode}, "state": {state}})
		}, true, "invalid_code", ""},
		{"no refresh token", `{"ok": true, "access_token": "` + slackTestAccess + `", "token_type": "Bearer", "scope": "chat:write", "user_id": "U12345", "app_id": "A12345", "team": {"id": "T012345", "name": "Example Workspace"}, "enterprise": null, "is_enterprise_install": false}`, func(redirect, state string) string {
			return redirected(redirect, url.Values{"code": {slackTestCode}, "state": {state}})
		}, true, "refresh token", ""},
		{"standard input ends with no listener", slackRotatingAnswer, func(string, string) string { return "" }, false, "standard input", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			onEachSlackStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
				fake := useSlackFake(t, row.answer)
				redirect, _ := refusedRedirect(t)
				run := startSlackRun(t, store.stores(), slackCreateArgs(redirect)...)
				link := run.link(t)
				if paste := row.paste(redirect, link.Get("state")); paste != "" {
					run.send(t, paste)
				} else {
					_ = run.paste.Close()
				}
				end := run.wait(t)
				if end.code != 1 || !strings.Contains(run.stderr.String(), row.says) {
					t.Fatalf("exit %d, stdout %q, stderr %q; want 1 naming %q", end.code, end.stdout, run.stderr.String(), row.says)
				}
				if store.has(t, "SLACK_LOGIN") {
					t.Fatalf("the refused sign-in left SLACK_LOGIN in the store, tagged %v", store.tags(t, "SLACK_LOGIN"))
				}
				verifier := ""
				exchanges := fake.exchanges()
				switch {
				case row.exchanged && len(exchanges) == 1:
					verifier = exchanges[0].Get("code_verifier")
				case row.exchanged || len(exchanges) != 0:
					t.Fatalf("Slack was sent %d exchanges; want %d", len(exchanges), map[bool]int{false: 0, true: 1}[row.exchanged])
				}
				requireNoCredential(t, run.output(), verifier)
				if row.hides != "" && strings.Contains(run.output(), row.hides) {
					t.Fatalf("the output quotes %q of the redirect: %q", row.hides, run.output())
				}
			})
		})
	}
}

// TestTheSlackSignInFlagsAreRefusedWhereTheyDoNotApply: --slack-client-id signs in for a
// slack-login secret alone, so a create of another type or of none, and a set of a secret whose
// type tag names another type or none, are usage errors (exit 2); so are --slack-redirect-uri
// without --slack-client-id, an empty client id, and a redirect that is not http on localhost or
// 127.0.0.1 with a port and a path. Each is refused before the form reads standard input, prints a
// link or trades anything: nothing is written and the broker is asked to reread nothing.
//
// The production changes that fail it: a check of the create's --type or the set's type tag left
// out, a redirect check that takes https, another host, no port or no path, and a check made only
// after the sign-in ran.
func TestTheSlackSignInFlagsAreRefusedWhereTheyDoNotApply(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	const stdin = "a value the refused form must not read"
	create := func(extra ...string) []string {
		return append([]string{"create", "NEW_KEY", "--owner", "ada@example.com", "--tier", policy.TierAgent}, extra...)
	}
	withRedirect := func(redirect string) []string {
		return create("--type", policy.TypeSlackLogin, "--slack-client-id", slackTestClientID, "--slack-redirect-uri", redirect)
	}
	login := policytest.TypeValue(policy.TypeGoogleLogin)
	onEachSlackStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		fake := useSlackFake(t, slackRotatingAnswer)
		putSecret(t, store, policytest.TypeSecret("LOGIN_KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, login))
		putSecret(t, store, policytest.Secret("PLAIN_KEY", "ada@example.com", policy.TierAgent, "stored-value"))
		for _, args := range [][]string{
			create("--type", policy.TypeGoogleLogin, "--slack-client-id", slackTestClientID),
			create("--slack-client-id", slackTestClientID),
			create("--type", "none", "--slack-client-id", slackTestClientID),
			create("--type", policy.TypeSlackLogin, "--slack-redirect-uri", "http://localhost:3118/callback"),
			create("--type", policy.TypeSlackLogin, "--slack-client-id", ""),
			create("--type", policy.TypeSlackLogin, "--slack-client-id", " "),
			withRedirect("https://localhost:3118/callback"),
			withRedirect("http://example.com:3118/callback"),
			withRedirect("http://[::1]:3118/callback"),
			withRedirect("http://localhost/callback"),
			withRedirect("http://localhost:0/callback"),
			withRedirect("http://localhost:3118"),
			withRedirect("http://localhost:3118/"),
			withRedirect("http://localhost:3118/callback?next=1"),
			withRedirect("http://user@localhost:3118/callback"),
			{"set", "LOGIN_KEY", "--slack-client-id", slackTestClientID},
			{"set", "PLAIN_KEY", "--slack-client-id", slackTestClientID},
			{"set", "PLAIN_KEY", "--slack-redirect-uri", "http://localhost:3118/callback"},
		} {
			useStdin(t, stdin)
			stdout, stderr, code := runSecretOn(t, store.stores(), args...)
			if code != exitUsageError {
				t.Errorf("%v: exit %d, stdout %q, stderr %q; want %d", args, code, stdout, stderr, exitUsageError)
			}
			if strings.Contains(stderr, slackTestAuthorize) {
				t.Errorf("%v: stderr %q prints a link; the refusal comes before the sign-in", args, stderr)
			}
			if left := secretStdin.(*strings.Reader).Len(); left != len(stdin) {
				t.Errorf("%v: the refused form read %d bytes of standard input", args, len(stdin)-left)
			}
		}
		if store.has(t, "NEW_KEY") || store.value(t, "LOGIN_KEY") != login || store.value(t, "PLAIN_KEY") != "stored-value" {
			t.Fatalf("a refused form wrote: NEW_KEY held %v, LOGIN_KEY or PLAIN_KEY changed", store.has(t, "NEW_KEY"))
		}
		if rereads, _ := broker.recorded(); len(rereads) != 0 || len(fake.exchanges()) != 0 {
			t.Fatalf("the refused forms asked for rereads %v and sent Slack %d exchanges; want none", rereads, len(fake.exchanges()))
		}
	})
}

// TestASlackLoginCreatedWithoutTheClientIDTakesItsValueFromStandardInput: without
// --slack-client-id, a slack-login create reads an existing sign-in's stored value from standard
// input, as it reads every typed value, prints no link and trades nothing.
//
// The production change that fails it: a sign-in run for every slack-login create rather than for
// one given --slack-client-id.
func TestASlackLoginCreatedWithoutTheClientIDTakesItsValueFromStandardInput(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	value := policytest.TypeValue(policy.TypeSlackLogin)
	onEachSlackStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		fake := useSlackFake(t, slackRotatingAnswer)
		useStdin(t, value+"\n")
		stdout, stderr, code := runSecretOn(t, store.stores(), "create", "SLACK_LOGIN", "--owner", "ada@example.com", "--tier", policy.TierAgent, "--type", policy.TypeSlackLogin)
		if code != 0 || strings.Contains(stderr, slackTestAuthorize) {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0 with no link", code, stdout, stderr)
		}
		if got := store.value(t, "SLACK_LOGIN"); got != value || len(fake.exchanges()) != 0 {
			t.Fatalf("SLACK_LOGIN holds %q after %d exchanges; want %q and none", got, len(fake.exchanges()), value)
		}
	})
}

// TestASlackSignInEndsAtTheCreatesWindow: on Secret Manager, where a create makes the empty secret
// before it has the value, the sign-in waits for Slack's redirect only as long as the create reads
// a value (valueReadWindow, here shortened): with no listener and nothing pasted, it ends then,
// the empty secret is deleted, the broker asked to reread the name, and the create exits 1 naming
// the window and the command to run again, which signs in again.
//
// The production changes that fail it: a sign-in handed no deadline, or a rerun command without
// --slack-client-id.
func TestASlackSignInEndsAtTheCreatesWindow(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's t.Setenv) and package variables the package's other tests read (valueReadWindow, secretStdin, slackTokenURL, slackResourceMetadataURL); it holds the create to an upper bound on a measured time (endsByItsDeadline).
	restore := valueReadWindow
	valueReadWindow = 300 * time.Millisecond
	t.Cleanup(func() { valueReadWindow = restore })
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
	broker := startSecretBrokerWith(t, slackSettings(gcpTestSettings()), gcpServedBy(fake, gcpTestSettings()))
	slack := useSlackFake(t, slackRotatingAnswer)
	restoreStdin := secretStdin
	secretStdin = blockedStdin{}
	t.Cleanup(func() { secretStdin = restoreStdin })

	done := make(chan slackRunEnd, 1)
	var stderr logtest.Buffer
	redirect, _ := refusedRedirect(t)
	meter := testwait.StartStallMeter(t)
	start := time.Now()
	go func() {
		var stdout bytes.Buffer
		code := runSecretForms(stores.env(), slackCreateArgs(redirect), &stdout, &stderr)
		done <- slackRunEnd{stdout.String(), code}
	}()
	end := endsByItsDeadline(t, meter, "the create waiting on a Slack redirect that never comes", start, valueReadWindow, done)
	if end.code != 1 || !strings.Contains(stderr.String(), "300ms") || !strings.Contains(stderr.String(), "agent-secrets secret create SLACK_LOGIN") || !strings.Contains(stderr.String(), "--slack-client-id "+slackTestClientID) {
		t.Fatalf("exit %d, stderr %q; want 1 naming the window and the create to run again", end.code, stderr.String())
	}
	requireNothingLeft(t, fake, broker, "SLACK_LOGIN")
	if n := len(slack.exchanges()); n != 0 {
		t.Fatalf("Slack was sent %d exchanges; want none", n)
	}
}

// TestASlackSignInThatComesBackAfterTheCreatesWindowIsRevoked: on Secret Manager, a sign-in whose
// trade at Slack is answered once the create's window has ended (valueReadWindow, on a fake clock
// that the stand-in moves to the window's end as it answers the trade) stores nothing, as a value
// read after it does: the create exits 1, the empty secret is deleted and the broker asked to
// reread the name. The access token Slack issued would stay live with nothing holding it, so the
// form revokes it at auth.revoke, once, with that token as the bearer and on a client that follows
// no redirect, and says on standard error that it is revoked, or that the revoke failed, naming
// the HTTP status or Slack's code. No output holds a token, the code or the verifier.
//
// The production changes that fail it: no revoke of a late sign-in, a revoke of another token than
// the access token Slack issued, a failed revoke reported as revoked or not reported, an answer of
// "revoked": false read as a revoke, and a revoke on a client that follows redirects.
func TestASlackSignInThatComesBackAfterTheCreatesWindowIsRevoked(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (gcptest.UseIdentity's t.Setenv) and package variables the package's other tests read (promptClock, secretStdin, slackTokenURL, slackResourceMetadataURL, slackRevokeURL).
	for _, row := range []struct {
		name   string
		revoke http.HandlerFunc
		says   string
	}{
		{"Slack revokes it", slackAnswering(http.StatusOK, slackRevokedAnswer), "is revoked"},
		{"Slack refuses the revoke", slackAnswering(http.StatusOK, `{"ok": false, "error": "invalid_auth"}`), "failed (invalid_auth)"},
		{"Slack revokes nothing", slackAnswering(http.StatusOK, `{"ok": true, "revoked": false}`), `failed ("revoked": false)`},
		{"the revoke is answered HTTP 503", slackAnswering(http.StatusServiceUnavailable, `{"ok": false, "error": "service_unavailable"}`), "failed (HTTP 503)"},
		{"the revoke is redirected", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/api/auth.revoke/again", http.StatusTemporaryRedirect)
		}, "failed (HTTP 307)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clk := clocktest.New(time.Now())
			restoreClock := promptClock
			promptClock = clk
			t.Cleanup(func() { promptClock = restoreClock })
			secretManager := gcptest.NewFakeSecretManager()
			stores := newTestStores(t)
			gcptest.UseFake(t, &stores.gcp, secretManager)
			gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
			broker := startSecretBrokerWith(t, slackSettings(gcpTestSettings()), gcpServedBy(secretManager, gcpTestSettings()))
			slack := useSlackFake(t, slackRotatingAnswer)
			// The create's window counts from the fake's moment, which stands still until this move.
			slack.answerLate(func() { clk.Advance(valueReadWindow) })
			slack.answerRevokes(row.revoke)
			redirect, _ := refusedRedirect(t)
			run := startSlackRun(t, stores, slackCreateArgs(redirect)...)
			link := run.link(t)
			run.send(t, redirected(redirect, url.Values{"code": {slackTestCode}, "state": {link.Get("state")}}))
			end := run.wait(t)
			if stderr := run.stderr.String(); end.code != 1 || !strings.Contains(stderr, row.says) || !strings.Contains(stderr, errValueTimedOut.Error()) {
				t.Fatalf("exit %d, stdout %q, stderr %q; want 1 naming the window and saying %q", end.code, end.stdout, stderr, row.says)
			}
			verifier := requireExchange(t, slack.exchanges(), redirect, link.Get("code_challenge"))
			requireNothingLeft(t, secretManager, broker, "SLACK_LOGIN")
			if calls, want := slack.calls(), []slackCall{{"POST /api/auth.revoke", "Bearer " + slackTestAccess}}; !slices.Equal(calls, want) {
				t.Fatalf("Slack was sent %v beside the exchange; want %v, one revoke of the access token it issued", calls, want)
			}
			requireNoCredential(t, run.output(), verifier)
		})
	}
}

// TestASlackCallThatGetsNoHTTPAnswerNamesNoTextOfIt: a trade of the code, a revoke or the read of
// the scopes whose answer is no HTTP answer fails naming the failure's class alone. net/http's own
// error quotes bytes of the answer it could not read, here a status line, and an answer to the
// trade holds the sign-in's tokens, so the form would print them.
func TestASlackCallThatGetsNoHTTPAnswerNamesNoTextOfIt(t *testing.T) {
	// Not parallel: it sets package variables the package's other tests read (slackTokenURL, slackResourceMetadataURL, slackRevokeURL).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack the connection: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buffered.WriteString("HTTP/1.1 " + slackTestRefresh + " OK\r\nContent-Length: 0\r\n\r\n")
		_ = buffered.Flush()
	}))
	t.Cleanup(server.Close)
	restoreToken, restoreMetadata, restoreRevoke := slackTokenURL, slackResourceMetadataURL, slackRevokeURL
	slackTokenURL = server.URL + "/api/oauth.v2.user.access"
	slackResourceMetadataURL = server.URL + "/.well-known/oauth-protected-resource"
	slackRevokeURL = server.URL + "/api/auth.revoke"
	t.Cleanup(func() {
		slackTokenURL, slackResourceMetadataURL, slackRevokeURL = restoreToken, restoreMetadata, restoreRevoke
	})
	_, exchange := exchangeSlackCode(slackTestClientID, defaultSlackRedirectURI, slackTestCode, "verifier", "agent-secrets secret create")
	_, scopes := slackScopes("agent-secrets secret create")
	revoke := revokeSlackToken(slackTestAccess)
	for call, err := range map[string]error{"the trade of the code": exchange, "the read of the scopes": scopes, "the revoke": revoke} {
		if err == nil || strings.Contains(err.Error(), slackTestRefresh) {
			t.Errorf("%s = %v; want a failure that quotes nothing of the answer", call, err)
		}
	}
}

// TestSecretShowOfASlackLoginTurnsOffCoreDumpsBeforeItReads: `secret show` of a slack-login secret
// reads its value, which holds the sign-in's refresh token, to name its Slack user, so it turns off
// core dumps first, as every form that holds a value does: a crash would otherwise write that value
// to a core file. It names the user and workspace and nothing else of the value.
//
// The named revert: read the value with core dumps left on.
func TestSecretShowOfASlackLoginTurnsOffCoreDumpsBeforeItReads(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and a package variable the package's other tests read (disableCoreDumps).
	onEachSlackStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		putSecret(t, store, policytest.TypeSecret("SLACK_LOGIN", "ada@example.com", policy.TierAgent, policy.TypeSlackLogin, policytest.TypeValue(policy.TypeSlackLogin)))
		turnedOff := 0
		restore := disableCoreDumps
		disableCoreDumps = func() error {
			turnedOff++
			return nil
		}
		t.Cleanup(func() { disableCoreDumps = restore })
		shown, stderr, code := runSecretOn(t, store.stores(), "show", "SLACK_LOGIN")
		if code != 0 || !strings.Contains(shown, "slack_user: U12345\nslack_team: "+slackTestTeam+"\n") {
			t.Fatalf("secret show: exit %d, stdout %q, stderr %q; want the Slack user and workspace", code, shown, stderr)
		}
		if turnedOff == 0 {
			t.Fatalf("secret show read the slack-login value with core dumps left on")
		}
		if strings.Contains(shown+stderr, `"ref`+`resh"`) {
			t.Fatalf("secret show printed the value's refresh token: %q", shown+stderr)
		}
	})
}

// TestASlackSignInOfAWorkspaceTheBrokerDoesNotServeIsRevokedAndNotStored: whoever reads the link a
// sign-in prints can approve it with their own Slack account. A sign-in Slack answers as made in a
// workspace the broker does not serve (its slack_teams) is not stored, the access token Slack
// issued for it is revoked, and stderr names the workspace and the ones the broker serves.
func TestASlackSignInOfAWorkspaceTheBrokerDoesNotServeIsRevokedAndNotStored(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	onEachSlackStore(t, func(t *testing.T, store typeStore, _ *secretBroker) {
		fake := useSlackFake(t, strings.Replace(slackRotatingAnswer, `"id": "`+slackTestTeam+`"`, `"id": "T999999"`, 1))
		redirect, _ := refusedRedirect(t)
		run := startSlackRun(t, store.stores(), slackCreateArgs(redirect)...)
		link := run.link(t)
		run.send(t, redirected(redirect, url.Values{"code": {slackTestCode}, "state": {link.Get("state")}}))
		end := run.wait(t)
		if end.code != 1 || !strings.Contains(run.stderr.String(), "made in the Slack workspace T999999, which the broker does not serve (it serves "+slackTestTeam+")") {
			t.Fatalf("exit %d, stderr %q; want 1 naming the workspace the broker does not serve", end.code, run.stderr.String())
		}
		if store.has(t, "SLACK_LOGIN") {
			t.Fatalf("the sign-in of another workspace left SLACK_LOGIN in the store")
		}
		if calls := fake.calls(); len(calls) != 1 || calls[0] != (slackCall{"POST /api/auth.revoke", "Bearer " + slackTestAccess}) {
			t.Fatalf("Slack was sent %v beside the exchange; want the access token it issued revoked once", calls)
		}
	})
}

// TestASlackSignInThroughABrokerOfNoWorkspaceWritesNothing: a broker that names no Slack workspace
// (no slack_teams) serves no slack-login secret, so `secret create` and `secret set` with
// --slack-client-id refuse before they print a link, trade anything or write anything.
func TestASlackSignInThroughABrokerOfNoWorkspaceWritesNothing(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (startSecretBrokerWith's t.Setenv) and package variables the package's other tests read (secretStdin, slackTokenURL, slackResourceMetadataURL).
	onEachStore(t, func(t *testing.T, store typeStore, broker *secretBroker) {
		fake := useSlackFake(t, slackRotatingAnswer)
		value := policytest.TypeValue(policy.TypeSlackLogin)
		putSecret(t, store, policytest.TypeSecret("SLACK_SET", "ada@example.com", policy.TierAgent, policy.TypeSlackLogin, value))
		// The redirect is one nothing can listen at and standard input is empty, so a form that
		// went on to sign in would end at once, having printed the link, rather than wait.
		redirect, _ := refusedRedirect(t)
		for _, args := range [][]string{
			slackCreateArgs(redirect),
			{"set", "SLACK_SET", "--slack-client-id", slackTestClientID, "--slack-redirect-uri", redirect},
		} {
			useStdin(t, "")
			_, stderr, code := runSecretOn(t, store.stores(), args...)
			if code != 1 || !strings.Contains(stderr, "names no Slack workspace") || strings.Contains(stderr, slackTestAuthorize) {
				t.Fatalf("%v: exit %d, stderr %q; want 1 naming no workspace, before any link", args, code, stderr)
			}
		}
		if store.has(t, "SLACK_LOGIN") || store.value(t, "SLACK_SET") != value {
			t.Fatalf("the refused sign-ins wrote to the store")
		}
		if exchanges, calls := fake.exchanges(), fake.calls(); len(exchanges) != 0 || len(calls) != 0 {
			t.Fatalf("Slack was sent %d exchanges and %v; want nothing", len(exchanges), calls)
		}
		if rereads, _ := broker.recorded(); len(rereads) != 0 {
			t.Fatalf("rereads %v; want none", rereads)
		}
	})
}
