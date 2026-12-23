package appauth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fakeBroker is a token_command that answers as docs/deployment.md's profile form does,
//
//	P=<NAME>${LEGION_GITHUB_READ_ONLY:+_READ}; agent-secrets "$P" ${LEGION_GITHUB_OWNER:+--target "$LEGION_GITHUB_OWNER"} -- printenv "$P"
//
// the release of every installation the profile holds, or of the owner LEGION_GITHUB_OWNER names
// alone (a non-zero exit, as the broker's refusal, for an owner it holds none on), each token
// naming the owner and whether it is the read profile's. An owner whose profile the broker cannot
// serve is refused as the broker refuses one GitHub answered 422 (refusesNarrowing). Every run
// appends its owner and read-only flag to calls.
type fakeBroker struct {
	dir     string
	command string
	calls   string
}

func newFakeBroker(t *testing.T, owners []string, expires time.Time) fakeBroker {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	var cases strings.Builder
	var every []string
	for i, owner := range owners {
		entry := fmt.Sprintf(`"%s":{"installation_id":%d,"token":"ghs_%s_$mode","expires_at":"%s"}`, owner, 100+i, strings.ToLower(owner), expires.Format(time.RFC3339))
		every = append(every, entry)
		fmt.Fprintf(&cases, "  %s) printf '{\"installations\":{%%s}}' \"%s\" ;;\n", strings.ToLower(owner), strings.ReplaceAll(entry, `"`, `\"`))
	}
	script := fmt.Sprintf(`#!/bin/sh
printf '%%s|%%s\n' "$LEGION_GITHUB_OWNER" "$LEGION_GITHUB_READ_ONLY" >>%q
mode=write
[ -z "$LEGION_GITHUB_READ_ONLY" ] || mode=read
[ -z "$FAKE_BROKER_FAIL" ] || { echo "broker: refused" >&2; exit 3; }
[ -z "$FAKE_BROKER_STDERR" ] || { echo "$FAKE_BROKER_STDERR" >&2; exit "$FAKE_BROKER_EXIT"; }
[ -z "$FAKE_BROKER_KILLED" ] || { echo "broker: dying" >&2; kill -KILL 0; }
if [ -n "$FAKE_BROKER_NONE" ]; then
  [ -n "$LEGION_GITHUB_OWNER" ] || { printf '{"installations":{}}'; exit 0; }
  echo "agent-secrets: github app has no installation on $LEGION_GITHUB_OWNER" >&2; exit 1
fi
if [ -n "$FAKE_BROKER_NARROW" ] && [ "$FAKE_BROKER_NARROW" = "$LEGION_GITHUB_OWNER" ]; then
  echo "agent-secrets: the narrowing cannot be served: github app 12345: GitHub answered HTTP 422 to the profile's token for $LEGION_GITHUB_OWNER: likely a permission it asks for that the installation does not hold" >&2; exit 1
fi
owner=$(printf %%s "$LEGION_GITHUB_OWNER" | tr A-Z a-z)
case "$owner" in
  "") printf '{"installations":{%%s}}' "%s" ;;
%s  *) echo "agent-secrets: github app has no installation on $LEGION_GITHUB_OWNER" >&2; exit 1 ;;
esac
`, calls, strings.ReplaceAll(strings.Join(every, ","), `"`, `\"`), cases.String())
	command := filepath.Join(dir, "broker")
	if err := os.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return fakeBroker{dir: dir, command: shellprefix.Literal(command), calls: calls}
}

func (b fakeBroker) runs(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(b.calls)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// uninstall makes the fake broker hold no installation from now on, as the broker answers once
// the App is uninstalled everywhere.
func (b fakeBroker) uninstall(t *testing.T) {
	t.Helper()
	t.Setenv("FAKE_BROKER_NONE", "1")
}

// refusesNarrowing makes the fake broker refuse owner's profile, as it refuses one whose token
// GitHub answered 422; an owner it is not told of is served every profile it is asked for.
func (b fakeBroker) refusesNarrowing(t *testing.T, owner string) {
	t.Helper()
	t.Setenv("FAKE_BROKER_NARROW", owner)
}

// endedContext is a caller's context that has already ended, as one whose deadline passed while
// its token_command ran: runTokenCommand starts the run or joins it first, and then answers the
// caller ErrCommandPending while the run goes on, so the test chooses when the caller gives up
// rather than a timer.
func endedContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// runsEnded waits until every token_command run of tokens has ended (Manager.runs), which a run
// does once its command exits and its result is kept.
func runsEnded(t *testing.T, tokens *Manager) {
	t.Helper()
	ended := make(chan struct{})
	go func() {
		tokens.runs.Wait()
		close(ended)
	}()
	testwait.Receive(t, "every token_command run to end", ended)
}

// watchedContext is a caller's context that never ends and says when the caller first watched for
// its end: watched closes the first time Done is asked for. Manager.lease asks for it first where
// a caller waits on another caller's pending mint, so a closed watched is a caller waiting there.
type watchedContext struct {
	context.Context
	once    sync.Once
	watched chan struct{}
}

func newWatchedContext() *watchedContext {
	return &watchedContext{Context: context.Background(), watched: make(chan struct{})}
}

func (c *watchedContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.watched) })
	return c.Context.Done()
}

// fakeTokenGitHub answers what token mode asks of GitHub under an installation token: GraphQL's
// viewer, GET /apps/<slug>, GET /users/<login> and GET /installation/repositories. It refuses any
// JWT-only route (GET /app, the installation listing and exchange), since token mode signs none.
// A viewerErr with a viewerRetryAfter is GitHub's secondary rate limit, with that Retry-After; a
// viewerGraphQLLimit is GraphQL's RATE_LIMITED, which GitHub answers 200, with that Retry-After.
type fakeTokenGitHub struct {
	mu                 sync.Mutex
	slug               string
	appID              string
	repos              []string
	asked              []string
	viewerErr          int
	viewerRetryAfter   string
	viewerGraphQLLimit bool
	listErr            int
}

func (g *fakeTokenGitHub) serve(t *testing.T) *httptest.Server {
	return githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "token ghs_") {
			t.Errorf("%s %s with authorization %q, want an installation token", r.Method, r.URL.Path, auth)
		}
		g.asked = append(g.asked, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			if g.viewerErr != 0 {
				if g.viewerRetryAfter != "" {
					w.Header().Set("Retry-After", g.viewerRetryAfter)
				}
				w.WriteHeader(g.viewerErr)
				if g.viewerRetryAfter != "" {
					fmt.Fprint(w, `{"message":"You have exceeded a secondary rate limit."}`)
				}
				return
			}
			if g.viewerGraphQLLimit {
				w.Header().Set("Retry-After", g.viewerRetryAfter)
				fmt.Fprint(w, `{"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 100."}]}`)
				return
			}
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"%s[bot]"}}}`, g.slug)
		case r.URL.Path == "/apps/"+g.slug:
			fmt.Fprintf(w, `{"id":%s,"slug":%q}`, g.appID, g.slug)
		case r.URL.Path == "/users/"+g.slug+"[bot]":
			fmt.Fprint(w, `{"id":100000001}`)
		case r.URL.Path == "/installation/repositories":
			if g.listErr != 0 {
				w.WriteHeader(g.listErr)
				return
			}
			var listed []string
			for _, repo := range g.repos {
				listed = append(listed, fmt.Sprintf(`{"full_name":%q}`, repo))
			}
			fmt.Fprintf(w, `{"total_count":%d,"repositories":[%s]}`, len(g.repos), strings.Join(listed, ","))
		default:
			t.Errorf("token mode asked GitHub %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
}

func tokenModeManager(server *httptest.Server, broker fakeBroker, now *time.Time, stderr *bytes.Buffer) *Manager {
	return New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "12345", TokenCommand: broker.command},
		Review:    config.GitHubApp{AppID: "67890", TokenCommand: broker.command + " review"},
	}, Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: func() time.Time { return *now }, Stderr: stderr})
}

// A Token in token mode is the owner's entry of the command's release for that owner, matched
// without regard to case; its identity comes from the token alone (GraphQL viewer, GET /apps/<slug>
// checked against app_id, GET /users/<login>), read once; it is served from the cache until fewer
// than twenty minutes remain, then the command runs again.
func TestTokenModeMintsTheOwnersEntryAndRefreshes(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"Sjawhar", "acme"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	lease, err := tokens.Token(context.Background(), Implement, "SJAWHAR")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if lease.Token != "ghs_sjawhar_write" || !lease.ExpiresAt.Equal(now.Add(time.Hour)) ||
		lease.Identity.Name != "legion-implementer[bot]" || lease.Identity.Email != "100000001+legion-implementer[bot]@users.noreply.github.com" {
		t.Fatalf("lease = %+v", lease)
	}
	if _, err := tokens.Token(context.Background(), Implement, "sjawhar"); err != nil {
		t.Fatalf("cached Token: %v", err)
	}
	if got := broker.runs(t); len(got) != 1 || got[0] != "SJAWHAR|" {
		t.Fatalf("command runs = %q, want one for SJAWHAR, write", got)
	}

	read, err := tokens.ReadToken(context.Background(), Implement, "acme")
	if err != nil || read.Token != "ghs_acme_read" {
		t.Fatalf("ReadToken = %+v, %v; want the read-only release's token", read, err)
	}
	if got := broker.runs(t); len(got) != 2 || got[1] != "acme|1" {
		t.Fatalf("command runs = %q, want the read token's run with LEGION_GITHUB_READ_ONLY=1", got)
	}

	now = now.Add(40*time.Minute + time.Second)
	if _, err := tokens.Token(context.Background(), Implement, "sjawhar"); err != nil {
		t.Fatalf("refreshed Token: %v", err)
	}
	if got := broker.runs(t); len(got) != 3 {
		t.Fatalf("command runs = %q, want a third run once fewer than twenty minutes remain", got)
	}
	github.mu.Lock()
	defer github.mu.Unlock()
	viewers, apps, users := 0, 0, 0
	for _, asked := range github.asked {
		switch asked {
		case "POST /graphql":
			viewers++
		case "GET /apps/legion-implementer":
			apps++
		case "GET /users/legion-implementer[bot]":
			users++
		}
	}
	// Every release's token is checked to be the configured App's; the bot user is read once.
	if viewers != 3 || apps != 3 || users != 1 {
		t.Fatalf("GitHub was asked %v, want the App checked for each of the three releases and the bot user read once", github.asked)
	}
}

// implementTokenCommand is the implement App's token_command: the profile's release of every
// account, or of LEGION_GITHUB_OWNER's alone, from the read profile under LEGION_GITHUB_READ_ONLY.
const implementTokenCommand = `P=LEGION_IMPLEMENT_APP; [ -z "$LEGION_GITHUB_READ_ONLY" ] || P=LEGION_IMPLEMENT_APP_READ; set --; [ -z "$LEGION_GITHUB_OWNER" ] || set -- --target "$LEGION_GITHUB_OWNER"; agent-secrets "$P" --reason=legion-daemon-github-app-token "$@" -- printenv "$P"`

// A daemon on the implement App's token_command, as docs/deployment.md gives it
// (implementTokenCommand), reads the release of the profile it names as the role's tokens, one for
// each account: the release of every account the
// profile holds when it asks for no owner (InstalledOwners, AppLogin), the owner's entry of the
// write profile for a Token and of the read profile for a ReadToken, each targeted
// to its owner. An account outside the profile, which the broker refuses as a target,
// is an App not installed there once a release of every account has named the accounts.
func TestTokenModeReadsAProfileReleaseForEachAccount(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	calls := stubAgentSecrets(t, []string{"acme", "example-user"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	tokens := New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "12345", TokenCommand: implementTokenCommand},
	}, Options{BaseURL: github.serve(t).URL, Now: func() time.Time { return now }, Stderr: &bytes.Buffer{}})
	defer tokens.Close()

	if owners, err := tokens.InstalledOwners(context.Background(), Implement); err != nil || !slices.Equal(owners, []string{"acme", "example-user"}) {
		t.Fatalf("InstalledOwners = %q, %v; want every account of the profile's release", owners, err)
	}
	if login, err := tokens.AppLogin(context.Background(), Implement); err != nil || login != "legion-implementer[bot]" {
		t.Fatalf("AppLogin = %q, %v; want legion-implementer[bot] from the release of every account", login, err)
	}
	for _, want := range []struct {
		read         bool
		owner, token string
	}{
		{false, "Acme", "ghs_acme_legion_implement_app"},
		{false, "example-user", "ghs_example-user_legion_implement_app"},
		{true, "acme", "ghs_acme_legion_implement_app_read"},
		{true, "example-user", "ghs_example-user_legion_implement_app_read"},
	} {
		mint := tokens.Token
		if want.read {
			mint = tokens.ReadToken
		}
		lease, err := mint(context.Background(), Implement, want.owner)
		if err != nil || lease.Token != want.token || !lease.ExpiresAt.Equal(now.Add(time.Hour)) {
			t.Errorf("the lease of %s (read %v) = %+v, %v; want the profile's token %s", want.owner, want.read, lease, err, want.token)
		}
	}
	if _, err := tokens.Token(context.Background(), Implement, "stranger"); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("Token for an account outside the profile = %v, want ErrNotInstalled", err)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	const reason = " --reason=legion-daemon-github-app-token "
	want := []string{
		"LEGION_IMPLEMENT_APP" + reason + "-- printenv LEGION_IMPLEMENT_APP",
		"LEGION_IMPLEMENT_APP" + reason + "-- printenv LEGION_IMPLEMENT_APP",
		"LEGION_IMPLEMENT_APP" + reason + "--target Acme -- printenv LEGION_IMPLEMENT_APP",
		"LEGION_IMPLEMENT_APP" + reason + "--target example-user -- printenv LEGION_IMPLEMENT_APP",
		"LEGION_IMPLEMENT_APP_READ" + reason + "--target acme -- printenv LEGION_IMPLEMENT_APP_READ",
		"LEGION_IMPLEMENT_APP_READ" + reason + "--target example-user -- printenv LEGION_IMPLEMENT_APP_READ",
		"LEGION_IMPLEMENT_APP" + reason + "--target stranger -- printenv LEGION_IMPLEMENT_APP",
	}
	if got := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("agent-secrets ran\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A refresh whose release carries another App's token is refused, though the App's identity was
// read before: the check runs on every release, never from the cache.
func TestTokenModeRefusesAnotherAppsTokenOnRefresh(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)
	if _, err := tokens.Token(context.Background(), Implement, "sjawhar"); err != nil {
		t.Fatalf("Token: %v", err)
	}
	github.mu.Lock()
	github.slug, github.appID = "someone-else", "99999"
	github.mu.Unlock()
	now = now.Add(41 * time.Minute)
	if _, err := tokens.Token(context.Background(), Implement, "sjawhar"); err == nil || !strings.Contains(err.Error(), "not of the configured app_id 12345") {
		t.Fatalf("refresh to another App's token = %v, want the app_id refusal", err)
	}
}

// An owner the command releases nothing for is ErrNotInstalled, an answer about the owner, whether
// the narrowed run fails (as the broker refuses an owner without an installation) or its release
// lacks the owner; a command that fails for every owner is its own error, never ErrNotInstalled,
// and carries its stderr.
func TestTokenModeAnOwnerWithoutAnInstallationIsNotInstalled(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	if _, err := tokens.Token(context.Background(), Implement, "stranger"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("Token for an owner with no installation = %v, want ErrNotInstalled", err)
	}
	if !strings.Contains(stderr.String(), "no installation on stranger") {
		t.Errorf("the command's stderr did not reach the daemon's: %q", stderr.String())
	}

	t.Setenv("FAKE_BROKER_FAIL", "1")
	_, err := tokens.Token(context.Background(), Implement, "sjawhar")
	if err == nil || errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), "github_apps.implement.token_command failed (exit 3): broker: refused") {
		t.Fatalf("Token with a failing command = %v, want the command's failure with its stderr", err)
	}
}

// A launch reads the failure of its mint (LaunchFailure) as one of the two answers the supervisor
// acts on. GitHub's refusal about the owner's installation is runtime.CredentialRefused, which
// holds the launch: the broker's refusal of an owner it holds no installation on, a narrowing it
// cannot serve, an App installed on no account, and a code the broker calls final (a profile its
// policy refuses, a secret it does not know, a source it serves only as profiles). GitHub's own
// trouble is runtime.CredentialWaits, carrying the wait a rate limit asked for, whether the
// daemon's own read met it (a 403's Retry-After, GraphQL's RATE_LIMITED answered 200) or the
// broker's token request did (`; retry after <N>s`, or a minute from a broker that names none). A
// token_command that fails without saying which of the two it met (exit 3, "broker: refused")
// waits too: its answer cannot tell an out-of-reach broker from a refusal. A request a person or
// the broker's policy denied (exit 77) is no wait, since asking again asks for the grant again,
// and nor is `agent-secrets`' usage error (exit 2), which the same run meets again; each is
// neither, as a release of another App's token is, and the launch is charged for it. An owner the
// last release of every installation left out changes none of these answers: only the broker's
// refusal of a target outside the profile reads that release.
func TestALaunchHoldsOnGitHubsRefusalOfItsMintAndWaitsOnTrouble(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	brokerSays := func(stderr, exit string) func(*testing.T, fakeBroker, *fakeTokenGitHub) {
		return func(t *testing.T, _ fakeBroker, _ *fakeTokenGitHub) {
			t.Setenv("FAKE_BROKER_STDERR", stderr)
			t.Setenv("FAKE_BROKER_EXIT", exit)
		}
	}
	othersOnly := map[string]string{"other": "100"}
	for _, tc := range []struct {
		name       string
		arrange    func(t *testing.T, broker fakeBroker, github *fakeTokenGitHub)
		owner      string
		refused    bool
		waits      bool
		retryAfter time.Duration
		// listed is the installations the last release of every installation named, which the
		// test holds before it mints the owner's own token (Token), as a launch's read of one
		// repository does; a row with none builds a bundle, whose read of the owners makes a new
		// release first.
		listed map[string]string
	}{
		{name: "an owner with no installation", owner: "stranger", refused: true},
		{name: "a narrowing the broker cannot serve", owner: "acme", refused: true,
			arrange: func(t *testing.T, broker fakeBroker, _ *fakeTokenGitHub) { broker.refusesNarrowing(t, "acme") }},
		{name: "an App installed on no account", owner: "acme", refused: true,
			arrange: func(t *testing.T, broker fakeBroker, _ *fakeTokenGitHub) { broker.uninstall(t) }},
		{name: "a profile the broker's policy refuses", owner: "acme", refused: true,
			arrange: brokerSays("agent-secrets: the profile LEGION_IMPLEMENT_APP is refused: no account of its source (PROFILE_REFUSED)", "1")},
		{name: "a secret the broker does not know", owner: "acme", refused: true,
			arrange: brokerSays("agent-secrets: no secret LEGION_IMPLEMENT_APP (UNKNOWN_SECRET)", "1")},
		{name: "a source the broker serves only as profiles", owner: "acme", refused: true,
			arrange: brokerSays("agent-secrets: LEGION_IMPLEMENT_APP is served only as profiles (SERVED_ONLY_AS_PROFILES)", "1")},
		{name: "GitHub's secondary rate limit", owner: "acme", waits: true, retryAfter: 2 * time.Minute,
			arrange: func(_ *testing.T, _ fakeBroker, github *fakeTokenGitHub) {
				github.viewerErr, github.viewerRetryAfter = http.StatusForbidden, "120"
			}},
		{name: "GraphQL's rate limit answered 200", owner: "acme", waits: true, retryAfter: 2 * time.Minute,
			arrange: func(_ *testing.T, _ fakeBroker, github *fakeTokenGitHub) {
				github.viewerGraphQLLimit, github.viewerRetryAfter = true, "120"
			}},
		{name: "the broker's rate limit, with its wait", owner: "acme", waits: true, retryAfter: 2 * time.Minute,
			arrange: brokerSays("agent-secrets: the broker could not mint a token from this secret: github app 12345: request a token for acme: GitHub answered HTTP 403, a rate limit; retry after 120s (MINT_FAILED)", "1")},
		{name: "an older broker's rate limit, with no wait", owner: "acme", waits: true, retryAfter: time.Minute,
			arrange: brokerSays("agent-secrets: the broker could not mint a token from this secret: github app 12345: request a token for acme: GitHub answered HTTP 403, a rate limit (MINT_FAILED)", "1")},
		{name: "a command that fails without saying why", owner: "acme", waits: true,
			arrange: func(t *testing.T, _ fakeBroker, _ *fakeTokenGitHub) { t.Setenv("FAKE_BROKER_FAIL", "1") }},
		{name: "a request denied", owner: "acme",
			arrange: brokerSays("agent-secrets: request r-1 to https://broker.example was denied: the approver denied it", "77")},
		{name: "another App's token", owner: "acme",
			arrange: func(_ *testing.T, _ fakeBroker, github *fakeTokenGitHub) { github.appID = "99999" }},
		{name: "a usage error", owner: "acme",
			arrange: brokerSays("agent-secrets: flag provided but not defined: -target", "2")},
		{name: "a usage error quoting a target refusal", owner: "acme", listed: othersOnly,
			arrange: brokerSays("agent-secrets: unknown argument (TARGET_REFUSED)", "2")},
		{name: "a request denied quoting an installation refusal", owner: "acme", listed: othersOnly,
			arrange: brokerSays("agent-secrets: request denied: the approver says the App has no installation on acme", "77")},
		{name: "a broker out of reach, for an owner the last release left out", owner: "acme", waits: true, listed: othersOnly,
			arrange: brokerSays("agent-secrets: broker unreachable", "1")},
		{name: "the broker's rate limit, for an owner the last release left out", owner: "acme", waits: true, retryAfter: 2 * time.Minute, listed: othersOnly,
			arrange: brokerSays("agent-secrets: the broker could not mint a token from this secret: github app 12345: request a token for acme: GitHub answered HTTP 403, a rate limit; retry after 120s (MINT_FAILED)", "1")},
		{name: "a request denied, for an owner the last release left out", owner: "acme", listed: othersOnly,
			arrange: brokerSays("agent-secrets: request r-1 to https://broker.example was denied: the approver denied it", "77")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
			github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
			if tc.arrange != nil {
				tc.arrange(t, broker, github)
			}
			tokens := tokenModeManager(github.serve(t), broker, &now, &bytes.Buffer{})
			defer tokens.Close()
			var err error
			if tc.listed != nil {
				tokens.holdInstallations(Implement, tc.listed)
				_, err = tokens.Token(context.Background(), Implement, tc.owner)
			} else {
				bundles := GitHubBundles(tokens, servesOneOf("acme/widgets"), ghrepo.Renames{}, NewInstalled(), NewLeftOut(), RoleApps{}, quietBundleLog())
				_, err = bundles().Bundle(context.Background(), "ACME-1", claim.RoleImplementer, ghrepo.MustParse(tc.owner+"/widgets"))
			}
			if err == nil {
				t.Fatal("the mint succeeded, want it to fail")
			}
			failure := LaunchFailure(err)
			var refused *runtime.CredentialRefused
			var waits *runtime.CredentialWaits
			if got := errors.As(failure, &refused); got != tc.refused {
				t.Errorf("LaunchFailure(%v) = %v, refused %v, want refused %v", err, failure, got, tc.refused)
			}
			if got := errors.As(failure, &waits); got != tc.waits {
				t.Fatalf("LaunchFailure(%v) = %v, waits %v, want waits %v", err, failure, got, tc.waits)
			}
			if tc.waits && waits.RetryAfter != tc.retryAfter {
				t.Errorf("the wait asks for %s, want GitHub's Retry-After of %s", waits.RetryAfter, tc.retryAfter)
			}
			if failure.Error() != err.Error() || !errors.Is(failure, err) {
				t.Errorf("LaunchFailure(%v) = %v, want the mint's own failure inside it", err, failure)
			}
		})
	}
}

// Under github_apps.one_app_for_both_roles a switched file may leave review out, so a review
// role's failure in token mode names the key the file holds, the implement App's token_command,
// which the review role runs; with two Apps it names the review App's own.
func TestTokenModeNamesTheTokenCommandTheFileHolds(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	t.Setenv("FAKE_BROKER_FAIL", "1")
	for _, tc := range []struct {
		oneApp bool
		want   string
	}{
		{oneApp: true, want: "github_apps.implement.token_command failed (exit 3)"},
		{want: "github_apps.review.token_command failed (exit 3)"},
	} {
		t.Run(fmt.Sprintf("one_app_for_both_roles %t", tc.oneApp), func(t *testing.T) {
			implement := config.GitHubApp{AppID: "12345", TokenCommand: broker.command}
			review := config.GitHubApp{AppID: "67890", TokenCommand: broker.command + " review"}
			if tc.oneApp {
				review = implement
			}
			var stderr bytes.Buffer
			server := github.serve(t)
			tokens := New(config.GitHubApps{Implement: implement, Review: review, OneAppForBothRoles: tc.oneApp},
				Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: func() time.Time { return now }, Stderr: &stderr})
			defer tokens.Close()
			if _, err := tokens.Token(context.Background(), Review, "sjawhar"); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the review role's Token with a failing command = %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

// A command a signal ended (the kernel's out-of-memory kill, say) fails naming the signal, with its
// stderr, where an exit names its status: it has none, and read as one it was `failed (exit -1)`.
// It is no more transient than any other failure but exit 75. The fake kills its whole process
// group, which procgroup.Configure made its own, so the signal reaches the shell the daemon runs.
func TestTokenModeACommandASignalEndedFailsNamingTheSignal(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	tokens := tokenModeManager(github.serve(t), broker, &now, &bytes.Buffer{})
	t.Setenv("FAKE_BROKER_KILLED", "1")

	_, err := tokens.Token(context.Background(), Implement, "sjawhar")

	var transient *TransientError
	if err == nil || errors.As(err, &transient) || !strings.Contains(err.Error(), "github_apps.implement.token_command failed (signal: killed): broker: dying") {
		t.Fatalf("Token with a command a signal ended = %v, want a failure that is not transient naming the signal and the command's stderr", err)
	}
}

// What a command prints is never quoted in an error: output that is no release, an entry without
// a token or with an expired one, all fail naming the field and the account alone.
func TestTokenModeRefusesAMalformedReleaseWithoutQuotingIt(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, output, want string }{
		{"not JSON", `ghs_secret_value`, "printed no release"},
		{"no installations", `{"token":"ghs_secret_value"}`, "printed no release"},
		{"no token", `{"installations":{"acme":{"installation_id":1,"expires_at":"2026-11-03T13:00:00Z"}}}`, "released acme's installation without a token"},
		{"expired", `{"installations":{"acme":{"installation_id":1,"token":"ghs_secret_value","expires_at":"2026-11-03T11:00:00Z"}}}`, "released acme's installation with a token that expired"},
		{"no installation id", `{"installations":{"acme":{"token":"ghs_secret_value","expires_at":"2026-11-03T13:00:00Z"}}}`, "released acme's installation with no installation id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseRelease([]byte(tc.output), "github_apps.implement.token_command", now)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "ghs_secret_value") {
				t.Fatalf("parseRelease = %v, want %q and no token", err, tc.want)
			}
		})
	}
}

// No token reaches a log or an error: a token on the command's stderr is redacted in both, a
// release keyed by something other than a GitHub login is refused without naming the key (here a
// token form tokenPattern names, short enough to pass a login's 39 characters), and output past
// releaseLimit ends the command rather than filling memory.
func TestTokenModeKeepsTokensOutOfLogsAndErrors(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	var stderr bytes.Buffer
	leaky := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: `echo "denied for ghs_abcdefghijklmnopqrstuvwxyz0123" >&2; exit 3`}},
		Options{Now: func() time.Time { return now }, Stderr: &stderr})
	_, err := leaky.runTokenCommand(context.Background(), leaky.apps.Implement, mintRequest{role: Implement, owner: "acme"})
	if err == nil || strings.Contains(err.Error(), "ghs_abc") || !strings.Contains(err.Error(), "[redacted]") {
		t.Fatalf("error = %v, want the stderr with its token redacted", err)
	}
	if strings.Contains(stderr.String(), "ghs_abc") || !strings.Contains(stderr.String(), "denied for [redacted]") {
		t.Fatalf("daemon stderr = %q, want the line with its token redacted", stderr.String())
	}

	_, err = parseRelease([]byte(`{"installations":{"ghs_secretvalue0123456789":{"installation_id":1,"token":"x","expires_at":"2026-11-03T13:00:00Z"}}}`), "f", now)
	if err == nil || strings.Contains(err.Error(), "ghs_secretvalue0123456789") {
		t.Fatalf("parseRelease of a token-shaped key = %v, want a refusal that does not name it", err)
	}

	huge := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: "yes ghs_secret_value_padding"}}, Options{Now: func() time.Time { return now }})
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	_, err = huge.runTokenCommand(ctx, huge.apps.Implement, mintRequest{role: Implement, owner: "acme"})
	if err == nil || !strings.Contains(err.Error(), "printed more than") || ctx.Err() != nil {
		t.Fatalf("a command printing without end = %v (ctx %v), want the over-limit refusal before the deadline", err, ctx.Err())
	}
}

// A release is keyed by GitHub account logins as ghrepo reads an owner: a managed user's, which
// ends in `_<shortcode>`, is read like any other, up to GitHub's 39 characters, under its
// lowercased login, and so is one that merely opens like a token (`ghs_acme`) while holding no
// token form. What no login can be is refused without being named: a dot, a slash, a leading
// hyphen or underscore, 40 characters, the empty key, and a token form tokenPattern names that is
// shorter than a real token, which the underscore a login now holds would otherwise let through.
func TestTokenModeReleaseKeysAreGitHubLogins(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	release := func(owner string) []byte {
		return []byte(fmt.Sprintf(`{"installations":{%q:{"installation_id":7,"token":"ghs_x","expires_at":"2026-11-16T13:00:00Z"}}}`, owner))
	}
	for _, owner := range []string{"mona-cat_octo", "Mona-Cat_Octo", "ghs_acme", strings.Repeat("a", 39)} {
		got, err := parseRelease(release(owner), "github_apps.implement.token_command", now)
		if entry := got[strings.ToLower(owner)]; err != nil || entry.owner != owner || entry.token != "ghs_x" {
			t.Errorf("parseRelease of %s's installation = %+v, %v; want it read under its lowercased login", owner, got, err)
		}
	}
	for _, tc := range []struct{ name, owner string }{
		{"a dot", "a.b"},
		{"a slash", "a/b"},
		{"a leading hyphen", "-acme"},
		{"a leading underscore", "_acme"},
		{"40 characters, past GitHub's 39", strings.Repeat("a", 40)},
		{"the empty key", ""},
		{"a fine-grained token's form, shorter than a real one", "github_pat_0123456789abcdef"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseRelease(release(tc.owner), "github_apps.implement.token_command", now)
			if err == nil || !strings.Contains(err.Error(), "released an installation whose account is not a GitHub login") {
				t.Fatalf("parseRelease of an installation keyed %q = %v, want the refusal of a key that is no login", tc.owner, err)
			}
			if tc.owner != "" && strings.Contains(err.Error(), tc.owner) {
				t.Fatalf("parseRelease's refusal %q quotes the key %q", err, tc.owner)
			}
		})
	}
}

// A ReadToken for an owner the broker refuses asks nothing wider: the one narrowed run decides it,
// so no write token of any installation is released for a read-only request.
func TestTokenModeReadTokenForAMissingOwnerReleasesNothingWider(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)
	if _, err := tokens.ReadToken(context.Background(), Implement, "stranger"); !errors.Is(err, ErrNotInstalled) {
		t.Fatalf("ReadToken for an owner with no installation = %v, want ErrNotInstalled", err)
	}
	if got := broker.runs(t); len(got) != 1 || got[0] != "stranger|1" {
		t.Fatalf("command runs = %q, want the one narrowed read-only run", got)
	}
}

// InstalledOn checks the installation's list for each repository. Both installed
// repositories and one outside the list share the owner's installation-wide read lease.
func TestTokenModeARepositoryOutsideTheInstallationsListIsNotInstalled(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345", repos: []string{"acme/widgets", "acme/gadgets"}}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	if got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/widgets")); err != nil || !got {
		t.Fatalf("InstalledOn(acme/widgets) = %v, %v; want installed", got, err)
	}
	if got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/gadgets")); err != nil || !got {
		t.Fatalf("InstalledOn(acme/gadgets) = %v, %v; want installed using the same owner's lease", got, err)
	}
	got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/outside"))
	if err != nil || got {
		t.Fatalf("InstalledOn(acme/outside) = %v, %v; want not installed and no error", got, err)
	}
	want := []string{"acme|1"}
	if runs := broker.runs(t); !slices.Equal(runs, want) {
		t.Fatalf("command runs = %q, want %q: one shared read lease for the owner", runs, want)
	}
}

// A narrowing the broker refuses is ErrNarrowingRefused, the refusal key mode gives, and a
// repository's installation read is the one source of its own answer: it runs the command and
// reads GitHub however recently a narrowing was refused for the read scope it asks under
// (listInstallation, forgetNarrowingRefusal). Served from the Manager's memory instead, an
// operator who fixes what the broker refused, inside the five minutes a refusal is remembered
// for, would be told at the repository's next preparation that the check failed, while the
// bundle refreshes behind it kept that memory alive (INFRA-513).
func TestTheInstallationReadAsksPastARememberedNarrowingRefusal(t *testing.T) {
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	broker.refusesNarrowing(t, "acme")
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345", repos: []string{"acme/widgets"}}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	// A bundle's own mint for the owner whose narrowing the broker cannot serve: the Manager
	// remembers that scope's refusal.
	if _, err := tokens.ReadToken(context.Background(), Implement, "acme"); !errors.Is(err, ErrNarrowingRefused) {
		t.Fatalf("the read lease the broker refuses the narrowing of = %v, want ErrNarrowingRefused", err)
	}

	// The operator fixes what the broker refused a minute later, well inside the window the
	// refusal is remembered for, and the repository is prepared again.
	t.Setenv("FAKE_BROKER_NARROW", "")
	now = now.Add(time.Minute)

	if got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/widgets")); err != nil || !got {
		t.Fatalf("InstalledOn(acme/widgets) once the broker serves the narrowing = %v, %v; want installed: the read asks the command, never the Manager's memory of the refusal", got, err)
	}
	want := []string{"acme|1", "acme|1"}
	if runs := broker.runs(t); !slices.Equal(runs, want) {
		t.Errorf("command runs = %q, want %q: the bundle's own mint, and the command run again for the installation read", runs, want)
	}
}

// A narrowing the broker goes on refusing is an ERROR of the installation read, never the answer
// "not installed": the two are different facts, and a daemon that reads a refusal as an absent
// installation would record an issue's repository as one the App does not reach while the App is
// installed on it, and would say so on the issue. So listInstallation tests ErrNotInstalled
// alone, and this row fails if a clause reading a narrowing refusal the same way comes back.
func TestTheInstallationReadOfARefusedNarrowingIsAnErrorAndNotNotInstalled(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	broker.refusesNarrowing(t, "acme")
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345", repos: []string{"acme/widgets"}}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	installed, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/widgets"))
	switch {
	case installed:
		t.Fatalf("InstalledOn under a refused narrowing = %v, want not installed", installed)
	case err == nil:
		t.Fatal("InstalledOn under a refused narrowing answered no error, which reads as a repository the App does not reach")
	case errors.Is(err, ErrNotInstalled):
		t.Fatalf("InstalledOn under a refused narrowing = %v, want an error that is not ErrNotInstalled", err)
	case !NarrowingRefused(err):
		t.Fatalf("InstalledOn under a refused narrowing = %v, want the narrowing refusal carried to the caller", err)
	}
	want := []string{"acme|1"}
	if runs := broker.runs(t); !slices.Equal(runs, want) {
		t.Errorf("command runs = %q, want %q: the one narrowed read-only run the refusal answered", runs, want)
	}
}

// `agent-secrets` exits 75 while its request still waits for approval: transient, never the
// configuration's answer, and a grant that waits (ErrApprovalPending, Pending).
func TestTokenModeAPendingApprovalIsTransient(t *testing.T) {
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: "echo 'still waiting for approval' >&2; exit 75"}}, Options{})
	var transient *TransientError
	_, err := tokens.Token(context.Background(), Implement, "acme")
	if !errors.As(err, &transient) || errors.Is(err, ErrNotInstalled) || !errors.Is(err, ErrApprovalPending) || !Pending(err) {
		t.Fatalf("Token on exit 75 = %v, want a transient error that is ErrApprovalPending", err)
	}
}

// A human-tier profile's grant is reused, and its waiting request joined, only for the same
// target, so while the review App's request for one owner waits on a person, the request for a
// second owner is refused REQUEST_PENDING, `agent-secrets` exiting 1. That refusal is no answer
// about the App or the owner: it is transient, as exit 75 is, and a grant that waits
// (ErrApprovalPending). It is not GitHub's trouble, so it holds no other owner's permission read
// (internal/daemon's reviewAppClient); it is no answer about the installation either, so a gh
// bundle that needs the second owner fails as it does on GitHub's trouble (credential.go's
// leaveOutReason) and is minted again at its next refresh. The stand-in answers the first owner's
// release and refuses the second's as the broker does; any other exit 1 stays the configuration's
// answer, and so does the refusal's text from a command that exits otherwise, which is no refusal
// `agent-secrets` made.
func TestTokenModeAPendingRequestOfAnotherTargetIsTransient(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	command := fmt.Sprintf(`case "$LEGION_GITHUB_OWNER" in
  alpha) printf '{"installations":{"alpha":{"installation_id":1,"token":"ghs_alpha","expires_at":"%s"}}}' ;;
  beta) echo "agent-secrets: a request for one or more of these secrets is already pending: request 0123abcd is still pending (REQUEST_PENDING) (answer 0f0f0f0f); asked the broker AGENT_SECRETS_URL names (AWS Secrets Manager)" >&2; exit 1 ;;
  delta) echo "wrapper: the client said (REQUEST_PENDING) and the wrapper failed" >&2; exit 3 ;;
  *) echo "agent-secrets: no agent secret has this name (UNKNOWN_SECRET)" >&2; exit 1 ;;
esac`, now.Add(time.Hour).Format(time.RFC3339))
	github := &fakeTokenGitHub{slug: "legion-reviewer", appID: "67890"}
	tokens := New(config.GitHubApps{Review: config.GitHubApp{AppID: "67890", TokenCommand: command}},
		Options{BaseURL: github.serve(t).URL, Now: func() time.Time { return now }, Stderr: &bytes.Buffer{}})
	defer tokens.Close()
	if lease, err := tokens.Token(context.Background(), Review, "alpha"); err != nil || lease.Token != "ghs_alpha" {
		t.Fatalf("Token(alpha) = %+v, %v; want the first owner's release", lease, err)
	}
	var transient *TransientError
	_, err := tokens.Token(context.Background(), Review, "beta")
	if !errors.As(err, &transient) || errors.Is(err, ErrNotInstalled) || !strings.Contains(err.Error(), "REQUEST_PENDING") || !errors.Is(err, ErrApprovalPending) || !Pending(err) {
		t.Fatalf("Token(beta) while another target's request waits = %v, want a transient ErrApprovalPending carrying REQUEST_PENDING", err)
	}
	if _, err := tokens.Token(context.Background(), Review, "gamma"); err == nil || errors.As(err, &transient) || Pending(err) {
		t.Fatalf("Token(gamma) refused UNKNOWN_SECRET = %v, want the configuration's answer, not a transient error", err)
	}
	if _, err := tokens.Token(context.Background(), Review, "delta"); err == nil || errors.As(err, &transient) || Pending(err) {
		t.Fatalf("Token(delta), REQUEST_PENDING's text from a command that exited 3 = %v, want the configuration's answer, not a transient error", err)
	}
}

// A broker can still refuse an owner target outside its configured profile scope.
// That refusal leaves the non-default owner's directory out while serving the default.
func TestTokenModeATargetTheBrokerRefusesLeavesOneDirectoryOut(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	acme := fmt.Sprintf(`"acme":{"installation_id":1,"token":"ghs_acme","expires_at":"%s"}`, now.Add(time.Hour).Format(time.RFC3339))
	other := fmt.Sprintf(`"other":{"installation_id":2,"token":"ghs_other","expires_at":"%s"}`, now.Add(time.Hour).Format(time.RFC3339))
	command := fmt.Sprintf(`case "$LEGION_GITHUB_OWNER" in
  "") printf '{"installations":{%%s,%%s}}' '%s' '%s' ;;
  acme) printf '{"installations":{%%s}}' '%s' ;;
  other) echo "agent-secrets: the owner $LEGION_GITHUB_OWNER is outside the profile's scope (TARGET_REFUSED)" >&2; exit 1 ;;
esac`, acme, other, acme)
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "12345", TokenCommand: command}},
		Options{BaseURL: github.serve(t).URL, Now: func() time.Time { return now }, Stderr: &bytes.Buffer{}})
	defer tokens.Close()

	if _, err := tokens.Token(context.Background(), Implement, "other"); !errors.Is(err, ErrNarrowingRefused) || !strings.Contains(err.Error(), "TARGET_REFUSED") {
		t.Fatalf("Token(other) refused TARGET_REFUSED = %v, want ErrNarrowingRefused carrying the refusal", err)
	}
	left := NewLeftOut()
	served := func(ghrepo.Repository) bool { return true }
	bundle, err := GitHubCredential(tokens, served, ghrepo.Renames{}, NewInstalled(), left, RoleApps{}, quietBundleLog())(
		context.Background(), "", claim.RoleImplementer, ghrepo.MustParse("acme/widgets"))
	if err != nil {
		t.Fatalf("the bundle with a refused owner target = %v, want the other directories served", err)
	}
	if want := []string{"acme"}; !slices.Equal(bundle.DirNames(), want) || bundle.Default != "acme" {
		t.Errorf("the bundle holds %q with default %q, want %q: other's directory left out", bundle.DirNames(), bundle.Default, want)
	}
	if !left.left("other", []AppRole{Implement}) {
		t.Error("other's directory is not recorded as left out, which the drift check reads")
	}
}

// A command still running when its caller's deadline ends goes on: the caller gets
// ErrCommandPending, the next caller joins the same run, and the command runs once.
func TestTokenModeACallerDeadlineNeitherKillsNorRepeatsTheCommand(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_x","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: command}}, Options{Now: func() time.Time { return now }})
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var transient *TransientError
	if _, err := tokens.runTokenCommand(short, tokens.apps.Implement, mintRequest{role: Implement, owner: "acme"}); !errors.Is(err, ErrCommandPending) || !errors.As(err, &transient) {
		t.Fatalf("a caller past its deadline = %v, want a transient ErrCommandPending", err)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := tokens.runTokenCommand(context.Background(), tokens.apps.Implement, mintRequest{role: Implement, owner: "acme"})
	if err != nil || got["acme"].token != "ghs_x" {
		t.Fatalf("the next caller = %v, %v; want the running command's release", got, err)
	}
	if data, _ := os.ReadFile(runs); strings.Count(string(data), "run") != 1 {
		t.Fatalf("the command ran %d times, want once", strings.Count(string(data), "run"))
	}
}

// A caller of InstalledOwners in token mode whose deadline ends while the App's token_command is
// still releasing every installation is told the command is pending, as runTokenCommand tells
// every caller past its deadline: ErrCommandPending in a TransientError, which wraps the deadline
// too. The boot's key proof reads that as pending and spends no attempt on it (internal/daemon's
// appAttempt), so a grant that waits on a person's approval holds the boot without ending it. A
// caller that joins the run still going gets the release once the command prints it, and the
// command runs once.
func TestTokenModeAnInstalledOwnersCallerPastItsDeadlineIsToldTheCommandIsPending(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_x","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: command}}, Options{Now: func() time.Time { return now }})
	defer tokens.Close()
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	var transient *TransientError
	if _, err := tokens.InstalledOwners(short, Implement); !errors.Is(err, ErrCommandPending) || !errors.As(err, &transient) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("InstalledOwners past its deadline = %v, want a transient ErrCommandPending that wraps the deadline", err)
	}
	type answer struct {
		owners []string
		err    error
	}
	joined := make(chan answer, 1)
	go func() {
		owners, err := tokens.InstalledOwners(context.Background(), Implement)
		joined <- answer{owners, err}
	}()
	// The second caller most often joins the run still going before the command may print; one the
	// machine holds until the run has ended takes the release the run keeps for it
	// (finishedRunKeep), which answers the same, so this pause decides no verdict.
	time.Sleep(50 * time.Millisecond)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the answer of the caller that joined the read", joined); got.err != nil || !slices.Equal(got.owners, []string{"acme"}) {
		t.Fatalf("the caller that joined the read = %v, %v; want acme, the release of the command still running", got.owners, got.err)
	}
	if data, _ := os.ReadFile(runs); strings.Count(string(data), "run") != 1 {
		t.Fatalf("the command ran %d times, want once", strings.Count(string(data), "run"))
	}
}

// A caller whose context ended before the command finished, and who comes back only after it
// finished, gets the finished run's release; the command does not run again.
func TestTokenModeACallerAfterTheRunFinishedGetsItsResult(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_x","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: command}}, Options{Now: func() time.Time { return now }})
	if _, err := tokens.runTokenCommand(endedContext(), tokens.apps.Implement, mintRequest{role: Implement, owner: "acme"}); !errors.Is(err, ErrCommandPending) {
		t.Fatalf("a caller whose context ended = %v, want ErrCommandPending", err)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	runsEnded(t, tokens)
	later, cancelLater := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancelLater()
	got, err := tokens.runTokenCommand(later, tokens.apps.Implement, mintRequest{role: Implement, owner: "acme"})
	if err != nil || got["acme"].token != "ghs_x" {
		t.Fatalf("the caller after the run finished = %v, %v; want the finished run's release", got, err)
	}
	if data, _ := os.ReadFile(runs); strings.Count(string(data), "run") != 1 {
		t.Fatalf("the command ran %d times, want once", strings.Count(string(data), "run"))
	}
}

// An InstalledOwners caller whose deadline ended while the token_command ran (the boot's key
// proof, which then waits and asks again), and who comes back only after the command finished,
// gets that run's release: the command does not run again. The run finished with no caller
// waiting for it, and runTokenCommand keeps it for the caller that comes back (finishedRunKeep);
// an installation read that took the run's result while no caller waited, and kept nothing of it,
// would leave that caller to run the command again, and a grant a person approved would be asked
// for once more.
func TestTokenModeAnInstalledOwnersCallerBackAfterTheRunFinishedGetsItsRelease(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_x","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: command}}, Options{Now: func() time.Time { return now }})
	defer tokens.Close()
	if _, err := tokens.InstalledOwners(endedContext(), Implement); !errors.Is(err, ErrCommandPending) {
		t.Fatalf("InstalledOwners past its deadline = %v, want ErrCommandPending", err)
	}
	// The command finishes while no caller waits: the run the first call started ends once the
	// gate opens.
	tokens.mu.Lock()
	run := tokens.commands[leaseScope(false, Implement, "")]
	tokens.mu.Unlock()
	if run == nil {
		t.Fatal("no token_command run goes on after the caller past its deadline left")
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the token_command's run to end", run.done)
	// The caller comes back under testwait.Remaining: a short deadline of its own that passed while
	// a loaded machine held the caller before it asked would meet the run's end in one select, which
	// may answer either.
	later, cancelLater := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancelLater()
	owners, err := tokens.InstalledOwners(later, Implement)
	if err != nil || !slices.Equal(owners, []string{"acme"}) {
		t.Fatalf("the caller back after the run finished = %v, %v; want acme, the finished run's release", owners, err)
	}
	if data, _ := os.ReadFile(runs); strings.Count(string(data), "run") != 1 {
		t.Fatalf("the command ran %d times, want once: the caller back after the run finished ran it again", strings.Count(string(data), "run"))
	}
}

// A lease GitHub refuses with 401 (the App uninstalled while its token lived) is dropped and
// minted once more, so InstalledOn answers not installed rather than an error.
func TestTokenModeInstalledOnRemintsAfterA401(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345", repos: []string{"acme/widgets"}}
	server := github.serve(t)
	var stderr bytes.Buffer
	tokens := tokenModeManager(server, broker, &now, &stderr)
	if got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/widgets")); err != nil || !got {
		t.Fatalf("InstalledOn = %v, %v; want installed", got, err)
	}
	github.mu.Lock()
	github.listErr = http.StatusUnauthorized
	github.mu.Unlock()
	t.Setenv("FAKE_BROKER_FAIL", "")
	broker.uninstall(t)
	got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/widgets"))
	if err != nil || got {
		t.Fatalf("InstalledOn after an uninstall = %v, %v; want not installed", got, err)
	}
}

// AppLogin in token mode reads the bot login under a token of any installation (the command run
// with no owner), and refuses a token whose App is not the configured app_id; GitHub's trouble on
// the viewer read is transient.
func TestTokenModeAppLoginReadsTheViewerAndChecksTheAppID(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-reviewer", appID: "67890"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	login, err := tokens.AppLogin(context.Background(), Review)
	if err != nil || login != "legion-reviewer[bot]" {
		t.Fatalf("AppLogin = %q, %v; want legion-reviewer[bot]", login, err)
	}
	if got := broker.runs(t); len(got) != 1 || got[0] != "|" {
		t.Fatalf("command runs = %q, want one naming no owner at all", got)
	}

	other := tokenModeManager(github.serve(t), broker, &now, &stderr)
	_, err = other.AppLogin(context.Background(), Implement)
	if err == nil || !strings.Contains(err.Error(), "released a token of App 67890 (legion-reviewer), not of the configured app_id 12345") {
		t.Fatalf("AppLogin of a token of another App = %v, want the app_id refusal", err)
	}

	github.mu.Lock()
	github.viewerErr = http.StatusBadGateway
	github.mu.Unlock()
	fresh := tokenModeManager(github.serve(t), broker, &now, &stderr)
	var transient *TransientError
	if _, err := fresh.AppLogin(context.Background(), Review); !errors.As(err, &transient) {
		t.Fatalf("AppLogin on GitHub's 502 = %v, want a transient error", err)
	}
}

// A login read in token mode that failed after it took its release (GitHub's 502 on the viewer
// read) reads again under the same release, so the command, each run of which asks the secrets
// broker for a release that may wait on a person's approval, runs once for it. The release is
// kept while more than twenty minutes of it are left (refreshWindow), as a lease is served; past
// that the next read runs the command again.
func TestTokenModeAppLoginKeepsItsReleaseUntilItReadsTheLogin(t *testing.T) {
	now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-reviewer", appID: "67890", viewerErr: http.StatusBadGateway}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)
	defer tokens.Close()
	viewer := func(status int) {
		github.mu.Lock()
		github.viewerErr = status
		github.mu.Unlock()
	}
	var transient *TransientError
	if _, err := tokens.AppLogin(context.Background(), Review); !errors.As(err, &transient) {
		t.Fatalf("AppLogin on GitHub's 502 = %v, want a transient error", err)
	}
	viewer(0)
	if login, err := tokens.AppLogin(context.Background(), Review); err != nil || login != "legion-reviewer[bot]" {
		t.Fatalf("AppLogin after the 502 = %q, %v; want legion-reviewer[bot]", login, err)
	}
	if got := broker.runs(t); len(got) != 1 {
		t.Fatalf("the command ran %d times for a login read GitHub answered 502 and the read after it (%q), want once: the read after the 502 ran the command again", len(got), got)
	}

	// A new read takes a new release and keeps it: 21 minutes of it left, it is read under again.
	viewer(http.StatusBadGateway)
	if _, err := tokens.AppLogin(context.Background(), Review); !errors.As(err, &transient) {
		t.Fatalf("AppLogin on GitHub's 502 = %v, want a transient error", err)
	}
	now = now.Add(39 * time.Minute)
	if _, err := tokens.AppLogin(context.Background(), Review); !errors.As(err, &transient) {
		t.Fatalf("AppLogin on GitHub's 502 = %v, want a transient error", err)
	}
	if got := broker.runs(t); len(got) != 2 {
		t.Fatalf("the command ran %d times (%q), want 2: the release kept with 21 minutes left was not read under", len(got), got)
	}
	// 19 minutes left: the next read runs the command again.
	now = now.Add(2 * time.Minute)
	viewer(0)
	if login, err := tokens.AppLogin(context.Background(), Review); err != nil || login != "legion-reviewer[bot]" {
		t.Fatalf("AppLogin with the kept release near its expiry = %q, %v; want legion-reviewer[bot]", login, err)
	}
	if got := broker.runs(t); len(got) != 3 {
		t.Fatalf("the command ran %d times (%q), want 3: a release kept within twenty minutes of its expiry was read under", len(got), got)
	}
}

// A token GitHub refuses on the login read in token mode is a refusal, not GitHub's trouble: a
// viewer read answered 401 or 403, and a token whose App is not the configured app_id, each answer
// AppLogin with an error that is no TransientError, so the boot stops at once (internal/daemon's
// appAttempt) rather than wait it out and read under the kept release again (loginRelease).
func TestTokenModeAppLoginRefusesATokenGitHubRefuses(t *testing.T) {
	for _, tc := range []struct {
		name      string
		viewerErr int
		role      AppRole
		want      string
	}{
		{"viewer 401", http.StatusUnauthorized, Review, "read the review App's bot login (GraphQL viewer) failed (401)"},
		{"viewer 403", http.StatusForbidden, Review, "read the review App's bot login (GraphQL viewer) failed (403)"},
		{"another App's token", 0, Implement, "released a token of App 67890 (legion-reviewer), not of the configured app_id 12345"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
			broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
			github := &fakeTokenGitHub{slug: "legion-reviewer", appID: "67890", viewerErr: tc.viewerErr}
			var stderr bytes.Buffer
			tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)
			defer tokens.Close()
			_, err := tokens.AppLogin(context.Background(), tc.role)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("AppLogin = %v, want the refusal %q", err, tc.want)
			}
			var transient *TransientError
			if errors.As(err, &transient) {
				t.Errorf("AppLogin = %v, a TransientError: the boot would wait out a token GitHub refused and read under it again, want a refusal that stops the boot", err)
			}
		})
	}
}

// A refusal under the release AppLogin kept is a refusal too: GitHub answers the first viewer read
// 502, so AppLogin keeps the release it took (loginRelease), and then refuses the read under that
// same release (401, 403). The second read uses the kept release, so the command runs once, and
// its error is no TransientError, so the boot stops at once rather than wait the refused token out
// across its attempts and read under it again. Found by Tester4958-2: the rows above use a fresh
// release each, and a refusal made transient only for a kept release passed them all.
func TestTokenModeAppLoginRefusesATokenGitHubRefusesUnderTheReleaseItKept(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("viewer %d", status), func(t *testing.T) {
			now := time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)
			broker := newFakeBroker(t, []string{"sjawhar"}, now.Add(time.Hour))
			github := &fakeTokenGitHub{slug: "legion-reviewer", appID: "67890", viewerErr: http.StatusBadGateway}
			var stderr bytes.Buffer
			tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)
			defer tokens.Close()
			var transient *TransientError
			if _, err := tokens.AppLogin(context.Background(), Review); !errors.As(err, &transient) {
				t.Fatalf("AppLogin on GitHub's 502 = %v, want a transient error", err)
			}
			github.mu.Lock()
			github.viewerErr = status
			github.mu.Unlock()
			_, err := tokens.AppLogin(context.Background(), Review)
			if got := broker.runs(t); len(got) != 1 {
				t.Fatalf("the command ran %d times (%q), want once: the read after the 502 did not use the release it kept", len(got), got)
			}
			want := fmt.Sprintf("read the review App's bot login (GraphQL viewer) failed (%d)", status)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("AppLogin under the kept release = %v, want the refusal %q", err, want)
			}
			if errors.As(err, &transient) {
				t.Errorf("AppLogin under the kept release = %v, a TransientError: the boot would wait out the refused token and read under it again, want a refusal that stops the boot", err)
			}
		})
	}
}

// InstalledOn in token mode reads the owner's installation's repositories: a repository it lists
// is installed, one it does not list, or an owner with no installation, is not; GitHub's trouble is
// transient. An installation token reads any public repository, so GET /repos/{owner}/{repo} could
// not say.
func TestTokenModeInstalledOnReadsTheInstallationsRepositories(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345", repos: []string{"acme/Widgets"}}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	for _, tc := range []struct {
		repo string
		want bool
	}{{"acme/widgets", true}, {"acme/gadgets", false}, {"stranger/widgets", false}} {
		got, err := tokens.InstalledOn(context.Background(), Implement, ghrepo.MustParse(tc.repo))
		if err != nil || got != tc.want {
			t.Errorf("InstalledOn(%s) = %v, %v; want %v", tc.repo, got, err, tc.want)
		}
	}

	t.Setenv("FAKE_BROKER_FAIL", "1")
	fresh := tokenModeManager(github.serve(t), broker, &now, &stderr)
	if _, err := fresh.InstalledOn(context.Background(), Implement, ghrepo.MustParse("acme/widgets")); err == nil || !strings.Contains(err.Error(), "acme/widgets") {
		t.Fatalf("InstalledOn with a failing command = %v, want an error naming the repository", err)
	}
}

// The command sees the daemon's environment without NATS seeds or an inherited
// repository selector. A command cut off by its context is transient.
func TestTokenModeCommandEnvironmentAndDeadline(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	seen := filepath.Join(dir, "env")
	// Unique values, so that only a variable they reached can hold one (envlisting).
	seed, inherited := envlisting.Unique("seed-"), envlisting.Unique("inherited-")
	t.Setenv("NATS_NKEY_SEED", seed)
	t.Setenv(TokenCommandOwner, inherited)
	t.Setenv(TokenCommandReadOnly, inherited)
	t.Setenv("LEGION_GITHUB_REPOSITORY", inherited)
	command := fmt.Sprintf(`env >%q; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_x","expires_at":"%s"}}}'`, seen, now.Add(time.Hour).Format(time.RFC3339))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: command}}, Options{Now: func() time.Time { return now }})
	if _, err := tokens.runTokenCommand(context.Background(), tokens.apps.Implement, mintRequest{role: Implement, owner: "acme"}); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(seen)
	// Each variable is read whole (envlisting): the daemon's own three can be the listing's first
	// line, and a variable the test does not set, such as PWD, can contain any word.
	vars := envlisting.Vars(string(env))
	if name, leaked := envlisting.Carrying(vars, seed, inherited); leaked {
		t.Fatalf("the command's environment: %s carries a value the daemon must not pass:\n%s", name, env)
	}
	if readOnly, set := vars[TokenCommandReadOnly]; vars[TokenCommandOwner] != "acme" || !set || readOnly != "" {
		t.Fatalf("the command's environment: want %s=acme and %s set and empty:\n%s", TokenCommandOwner, TokenCommandReadOnly, env)
	}
	if _, set := vars["LEGION_GITHUB_REPOSITORY"]; set {
		t.Fatalf("the command's environment includes LEGION_GITHUB_REPOSITORY:\n%s", env)
	}

	slow := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: "sleep 30"}}, Options{})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var transient *TransientError
	if _, err := slow.runTokenCommand(ctx, slow.apps.Implement, mintRequest{role: Implement, owner: "acme"}); !errors.As(err, &transient) {
		t.Fatalf("a command past its deadline = %v, want a transient error", err)
	}
}

// A command sees only the owner, read-only flag and role in the LEGION_GITHUB_
// namespace, even when the daemon inherited a repository selector or other names.
// The same owner's repeated write request uses its cached installation-wide lease.
func TestTokenModeACommandSeesOnlyTheThreeGitHubVariablesItIsTold(t *testing.T) {
	now := time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	seen := filepath.Join(t.TempDir(), "env")
	// The three names the daemon sets, plus two inherited names it must drop.
	t.Setenv("LEGION_GITHUB_OWNER", "inherited-owner")
	t.Setenv("LEGION_GITHUB_READ_ONLY", "inherited-flag")
	t.Setenv("LEGION_GITHUB_REPOSITORY", "inherited/repository")
	t.Setenv("LEGION_GITHUB_ROLE", "inherited-role")
	t.Setenv("LEGION_GITHUB_INHERITED", "inherited-value")
	// Each run writes a line that opens it and then its whole environment, and answers as the
	// broker does.
	const opened = "==== a run of the token command ===="
	broker.command = fmt.Sprintf(`{ printf '%%s\n' %q; env; } >>%q; exec %s`, opened, seen, broker.command)
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)
	t.Cleanup(tokens.Close)

	first, err := tokens.Token(context.Background(), Implement, "acme")
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if _, err := tokens.ReadToken(context.Background(), Implement, "acme"); err != nil {
		t.Fatalf("ReadToken: %v", err)
	}
	if _, err := tokens.AppLogin(context.Background(), Implement); err != nil {
		t.Fatalf("AppLogin: %v", err)
	}
	if again, err := tokens.Token(context.Background(), Implement, "acme"); err != nil || again.Token != first.Token {
		t.Fatalf("cached Token = %+v, %v; want the first owner's lease", again, err)
	}

	data, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	var runs [][]string
	for _, line := range strings.Split(string(data), "\n") {
		switch {
		case line == opened:
			runs = append(runs, []string{})
		case strings.HasPrefix(line, "LEGION_GITHUB_") && len(runs) > 0:
			runs[len(runs)-1] = append(runs[len(runs)-1], line)
		}
	}
	for i, want := range []struct {
		run  string
		seen []string
	}{
		{"the write mint's", []string{"LEGION_GITHUB_OWNER=acme", "LEGION_GITHUB_READ_ONLY=", "LEGION_GITHUB_ROLE="}},
		{"the read mint's", []string{"LEGION_GITHUB_OWNER=acme", "LEGION_GITHUB_READ_ONLY=1", "LEGION_GITHUB_ROLE="}},
		{"the release of every installation's", []string{"LEGION_GITHUB_OWNER=", "LEGION_GITHUB_READ_ONLY=", "LEGION_GITHUB_ROLE="}},
	} {
		if i >= len(runs) {
			t.Fatalf("the command ran %d times, want a run for the write mint, the read mint and AppLogin", len(runs))
		}
		got := runs[i]
		slices.Sort(got)
		if !slices.Equal(got, want.seen) {
			t.Errorf("%s run saw %q of the LEGION_GITHUB_ namespace, want %q alone", want.run, got, want.seen)
		}
	}
	if len(runs) != 3 {
		t.Errorf("the command ran %d times, want three", len(runs))
	}
}

// A caller waiting on another's mint, which ended only because that caller's context did, joins
// the command still running under its own context and gets its lease.
func TestTokenModeAWaiterOutlivesTheInitiatorsDeadline(t *testing.T) {
	now := time.Date(2026, 11, 3, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_waited","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	server := github.serve(t)
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "12345", TokenCommand: command}},
		Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: func() time.Time { return now }})
	short, endInitiator := context.WithCancel(context.Background())
	defer endInitiator()
	initiator := make(chan error, 1)
	go func() {
		_, err := tokens.Token(short, Implement, "acme")
		initiator <- err
	}()
	// The initiator's mint is pending (Manager.lease) once its command runs.
	testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "the initiator's token_command to start", func() bool {
		data, _ := os.ReadFile(runs)
		return strings.Count(string(data), "run") == 1
	})
	watched := newWatchedContext()
	waiter := make(chan Lease, 1)
	go func() {
		lease, err := tokens.Token(watched, Implement, "acme")
		if err != nil {
			t.Errorf("the waiter = %v, want the lease", err)
		}
		waiter <- lease
	}()
	// The initiator's context ends once the waiter waits on its mint, as its deadline would.
	testwait.Receive(t, "the waiter to wait on the initiator's pending mint", watched.watched)
	endInitiator()
	if err := testwait.Receive(t, "the initiator's answer once its context ended", initiator); !errors.Is(err, ErrCommandPending) {
		t.Fatalf("the initiator = %v, want ErrCommandPending", err)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if lease := testwait.Receive(t, "the waiter's lease once the command finished", waiter); lease.Token != "ghs_waited" {
		t.Fatalf("the waiter's lease = %+v, want the running command's token", lease)
	}
	// The waiter joined the command still running: a waiter that ran the command again would get
	// the same token, so the count of runs is what tells the two apart.
	if data, _ := os.ReadFile(runs); strings.Count(string(data), "run") != 1 {
		t.Fatalf("the command ran %d times, want once: the waiter ran it again rather than join the run still going", strings.Count(string(data), "run"))
	}
}

// A caller whose own deadline ends while it waits on another caller's mint still running is told
// GitHub's trouble (TransientError) with that deadline inside it, as a caller whose deadline ends
// while its own token_command runs is told (ErrCommandPending): a launch that bounds its call,
// as the Sandbox runtime bounds each mint, then waits rather than being charged for a GitHub that
// has not answered yet.
func TestTokenModeAWaiterWhoseDeadlineEndsIsToldGitHubsTrouble(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_waited","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	server := github.serve(t)
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "12345", TokenCommand: command}},
		Options{BaseURL: server.URL, HTTPClient: server.Client(), Now: func() time.Time { return now }})
	defer tokens.Close()
	initiator := make(chan error, 1)
	go func() {
		_, err := tokens.Token(context.Background(), Implement, "acme")
		initiator <- err
	}()
	testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "the initiator's token_command to start", func() bool {
		data, _ := os.ReadFile(runs)
		return strings.Count(string(data), "run") == 1
	})

	ended, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := tokens.Token(ended, Implement, "acme")
	var trouble *TransientError
	if !errors.As(err, &trouble) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a waiter past its deadline = %v, want GitHub's trouble wrapping the deadline", err)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the initiator's lease once the command finished", initiator); err != nil {
		t.Fatalf("the initiator = %v, want its lease", err)
	}
}

// Close ends a command still running and waits for it; a later mint is refused. The command
// ignores SIGTERM, so it ends only at the SIGKILL Close's stop sends a grace later
// (procgroup.StopGrace). Its run ends only once the command has exited and been reaped
// (execTokenCommand's Run), and Close waits for every run (Manager.runs), so the run has ended by
// the time Close returns. A Close that stopped the command without waiting for it would return a
// whole grace before that. The row reads the run's end, which Close's wait guarantees, rather than
// the command's pid, which a quick exit and reap would show gone whether Close waited or not.
func TestTokenModeCloseEndsARunningCommand(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: fmt.Sprintf(`trap '' TERM; echo $$ >%q; sleep 600`, pidFile)}}, Options{})
	if _, err := tokens.Token(endedContext(), Implement, "acme"); !errors.Is(err, ErrCommandPending) {
		t.Fatalf("Token = %v, want ErrCommandPending", err)
	}
	testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "the token_command to run", func() bool {
		pid, _ := os.ReadFile(pidFile)
		return strings.TrimSpace(string(pid)) != ""
	})
	tokens.mu.Lock()
	run := tokens.commands[leaseScope(false, Implement, "acme")]
	tokens.mu.Unlock()
	if run == nil {
		t.Fatal("no token_command run goes on after the caller past its deadline left")
	}
	// Whether the run had ended is read on Close's own goroutine the moment Close returns.
	ended := make(chan bool, 1)
	go func() {
		tokens.Close()
		select {
		case <-run.done:
			ended <- true
		default:
			ended <- false
		}
	}()
	if !testwait.Receive(t, "Close to end the running command", ended) {
		t.Fatal("Close returned before the command it ended had exited: its run was still going")
	}
	if _, err := tokens.Token(context.Background(), Implement, "acme"); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("Token after Close = %v, want a refusal", err)
	}
}

// The read scope and the write scope of one owner are two runs: whether the daemon wants a
// read-only release is part of the key a run is shared under, so a caller that asked for a
// reading token never gets the run that releases a writing one, while a caller asking for the
// same scope joins the run already going.
func TestTokenModeTheReadAndWriteScopesOfOneOwnerDoNotShareOneRun(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	runs, gate := filepath.Join(dir, "runs"), filepath.Join(dir, "gate")
	command := fmt.Sprintf(`echo run >>%q; while [ ! -e %q ]; do sleep 0.05; done; printf '{"installations":{"acme":{"installation_id":1,"token":"ghs_x","expires_at":"%s"}}}'`,
		runs, gate, now.Add(time.Hour).Format(time.RFC3339))
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: command}}, Options{Now: func() time.Time { return now }})
	defer tokens.Close()
	for _, read := range []bool{true, false, true} {
		_, err := tokens.runTokenCommand(endedContext(), tokens.apps.Implement, mintRequest{role: Implement, owner: "acme", read: read})
		if !errors.Is(err, ErrCommandPending) {
			t.Fatalf("the run for read=%v = %v, want ErrCommandPending while it goes on", read, err)
		}
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// Every run goes on to its end once the gate opens, so each has written its line by then.
	runsEnded(t, tokens)
	tokens.Close()
	data, _ := os.ReadFile(runs)
	if ran := strings.Count(string(data), "run"); ran != 2 {
		t.Fatalf("the command ran %d times, want one run for each of the two scopes", ran)
	}
}

// A read-only release never stands in for a write request of the same owner: the two are
// separate scopes, so the command runs again and the write lease is the write release's.
func TestTokenModeAReadOnlyReleaseDoesNotStandInForAWriteRequest(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	broker := newFakeBroker(t, []string{"acme"}, now.Add(time.Hour))
	github := &fakeTokenGitHub{slug: "legion-implementer", appID: "12345"}
	var stderr bytes.Buffer
	tokens := tokenModeManager(github.serve(t), broker, &now, &stderr)

	read, err := tokens.ReadToken(context.Background(), Implement, "acme")
	if err != nil || read.Token != "ghs_acme_read" {
		t.Fatalf("ReadToken = %+v, %v; want the read-only release's token", read, err)
	}
	write, err := tokens.Token(context.Background(), Implement, "acme")
	if err != nil || write.Token != "ghs_acme_write" {
		t.Fatalf("Token after a read-only release = %+v, %v; want the write release's token", write, err)
	}
	want := []string{"acme|1", "acme|"}
	if got := broker.runs(t); !slices.Equal(got, want) {
		t.Fatalf("command runs = %q, want %q", got, want)
	}
}

func TestTokenModeAnEnrollmentPendingLimitIsTransient(t *testing.T) {
	tokens := New(config.GitHubApps{Implement: config.GitHubApp{AppID: "1", TokenCommand: "echo 'broker: too many pending requests (PENDING_REQUEST_LIMIT)' >&2; exit 1"}}, Options{})
	defer tokens.Close()
	var transient *TransientError
	_, err := tokens.Token(t.Context(), Implement, "acme")
	if !errors.As(err, &transient) || !errors.Is(err, ErrApprovalPending) || !Pending(err) {
		t.Fatalf("Token on PENDING_REQUEST_LIMIT = %v, want a transient approval wait", err)
	}
}
