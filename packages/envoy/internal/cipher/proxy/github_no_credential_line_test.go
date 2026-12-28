package proxy

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestACallWithNoPlaceholderNamesNoInstallation: a call to GitHub's API host that carries no
// placeholder of its grant falls to the grant's first (name, slot) and leaves with nothing swapped
// into it (choosePair). Its line names no installation, no slot and no account, which would say a
// token of acme's installation went out, also on a path of acme's own (/repos/acme/a), where a
// call that carries the placeholder takes its account from the path. It says instead whether the
// proxy saw an Authorization value of the command's own (credential: none or command, a repeated
// header counted by every value) and the family of the client (user_agent_family), one of a fixed
// list, never the caller's text: a User-Agent that holds a secret reaches no line the broker
// writes. broker_airlock_github_calls_total counts such calls under no installation. A call that
// carries the placeholder still names acme's installation and slot, and neither field. The named
// reverts: proxy-no-credential-line-names-installation, proxy-no-credential-line-keeps-slot,
// proxy-no-credential-line-first-authorization-only, proxy-no-credential-line-raw-user-agent,
// proxy-no-credential-line-account-binding.
func TestACallWithNoPlaceholderNamesNoInstallation(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	rr := newRoutedRigWith(t, newFakeGrants(), Options{GitHubCalls: NewGitHubCalls(registry)}, routedStand(), appGrant(routedApp, "acme", "beta"))
	client := rr.client(rr.password)
	// secret is text no client sends, and no token's shape, so the broker's log mask
	// (logmask.Writer) cannot be what keeps it out of the written lines.
	const secret = "probe-secret-5e1f0c7a9b"
	for i, row := range []struct {
		name          string
		path          string
		authorization []string
		agent         string
		credential    string
		family        string
	}{
		{name: "gh with no Authorization header", path: "/repos/upstream/u", agent: "GitHub CLI 2.98.0 Agent/claude-code", credential: "none", family: "gh"},
		{name: "curl with its own token", path: "/repos/upstream/u", authorization: []string{"token not-a-placeholder"}, agent: "curl/8.14.1", credential: "command", family: "curl"},
		{name: "a repeated header, empty and then a token", path: "/repos/upstream/u", authorization: []string{"", "token not-a-placeholder"}, agent: "git/2.47.3", credential: "command", family: "git"},
		{name: "a User-Agent that holds a secret", path: "/repos/upstream/u", agent: "Python/3.13 aiohttp/3.9.1 " + secret, credential: "none", family: "aiohttp"},
		{name: "an unknown client", path: "/repos/upstream/u", agent: "probe-client/1.0 (" + secret + ")", credential: "none", family: "unknown"},
		{name: "a path of acme's own", path: "/repos/acme/a", agent: "omp/18.18.6", credential: "none", family: "omp"},
	} {
		from := len(rr.standCalls(0))
		request, err := newRequest(testwait.Context(t), http.MethodGet, "https://"+boundHost+row.path, "", "User-Agent", row.agent)
		if err != nil {
			t.Fatalf("%s: build the request: %v", row.name, err)
		}
		for _, value := range row.authorization {
			request.Header.Add("Authorization", value)
		}
		answer, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s: GET %s through the proxy: %v", row.name, row.path, err)
		}
		answer.Body.Close()
		calls := rr.standCalls(from)
		if len(calls) != 1 || calls[0].Minted || calls[0].Installation != 0 {
			t.Fatalf("%s: the stand answered %+v; want one call that carried no token it minted", row.name, calls)
		}
		line := rr.logs.callsAtLeast(t, i+1)[i]
		for _, name := range []string{"installation", "slot", "account", "account_source", "user_agent"} {
			if got, named := line.fields[name]; named {
				t.Errorf("%s: the call line names %s=%#v; want no such field (line %v)", row.name, name, got, line.fields)
			}
		}
		for name, want := range map[string]any{"credential": row.credential, "user_agent_family": row.family, "secret": routedApp, "path": row.path} {
			if got := line.fields[name]; got != want {
				t.Errorf("%s: the call line's %s = %#v; want %#v (line %v)", row.name, name, got, want, line.fields)
			}
		}
		if strings.Contains(fmt.Sprint(line.fields), secret) {
			t.Errorf("%s: the call line holds the User-Agent's secret %q (line %v)", row.name, secret, line.fields)
		}
	}
	if written := rr.logs.written.String(); strings.Contains(written, secret) {
		t.Errorf("the lines the broker wrote hold the User-Agent's secret %q:\n%s", secret, written)
	}
	requireCalls(t, registry, "the six calls with no placeholder", map[string]int{callsLabelled("", routedApp, false): 6})

	// The control: a call that carries acme's placeholder names acme's installation and slot, and
	// says nothing of a credential or a client.
	if answer, body := rr.do(client, http.MethodGet, "https://"+boundHost+"/repos/acme/a", "", "User-Agent", "curl/8.14.1", "Authorization", "token "+rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the read of acme/a carrying acme's placeholder answered %d %q; want 200", answer.StatusCode, body)
	}
	line := rr.logs.callsAtLeast(t, 7)[6]
	checkAccountLine(t, "a read of acme/a carrying acme's placeholder", line, routedApp, requests.GitHubSlot("acme"), "acme", "path", 7001)
	for _, name := range []string{"credential", "user_agent_family"} {
		if got, named := line.fields[name]; named {
			t.Errorf("the placeholder's call line names %s=%#v; want no such field", name, got)
		}
	}
	requireCalls(t, registry, "after the placeholder's call", map[string]int{
		callsLabelled("", routedApp, false): 6, callsLabelled("7001", routedApp, false): 1,
	})
}

// TestAMintWayCallWithNoPlaceholderNamesItsCredential: a call of the mint way to GitHub's API
// host that carries no placeholder of its grant takes nothing of the grant, as a call of the swap
// way does, and its line says the same: credential none with no Authorization value, command with
// the command's own, and the family of the client. The named revert:
// proxy-no-credential-line-swap-way-only.
func TestAMintWayCallWithNoPlaceholderNamesItsCredential(t *testing.T) {
	t.Parallel()
	rules := testRules()
	rules.Kinds[0].Ways = []string{proxyrules.WayMint}
	rules.Names[0].Way = proxyrules.WayMint
	r := newRuledRig(t, rules, Options{GitHubAPIHost: boundHost})
	r.useGitHubAppGrant()
	client := r.client(workerPlaceholder)
	for i, row := range []struct {
		name, authorization, agent, credential, family string
	}{
		{name: "no Authorization header", agent: "curl/8.14.1", credential: "none", family: "curl"},
		{name: "the command's own token", authorization: "token not-a-placeholder", agent: "git/2.47.3", credential: "command", family: "git"},
	} {
		headers := []string{"User-Agent", row.agent}
		if row.authorization != "" {
			headers = append(headers, "Authorization", row.authorization)
		}
		if answer, body := r.get(client, "https://"+boundHost+"/v1/things", headers...); answer.StatusCode != http.StatusOK {
			t.Fatalf("%s: the call answered %d %q; want 200", row.name, answer.StatusCode, body)
		}
		if got := r.requests()[i].Header.Get("Authorization"); got != row.authorization {
			t.Errorf("%s: the service saw Authorization %q; want %q, with nothing of the grant", row.name, got, row.authorization)
		}
		line := r.logs.callsAtLeast(t, i+1)[i]
		for name, want := range map[string]any{"way": proxyrules.WayMint, "credential": row.credential, "user_agent_family": row.family} {
			if got := line.fields[name]; got != want {
				t.Errorf("%s: the call line's %s = %#v; want %#v (line %v)", row.name, name, got, want, line.fields)
			}
		}
	}
}

// TestUserAgentFamily: the family is the first product userAgentFamilies names, or gh for gh's
// own form, past any comment in parentheses, and unknown for anything else; never the text.
func TestUserAgentFamily(t *testing.T) {
	t.Parallel()
	for agent, want := range map[string]string{
		"GitHub CLI 2.98.0 Agent/claude-code":        "gh",
		"curl/8.14.1":                                "curl",
		"git/2.47.3":                                 "git",
		"Python-urllib/3.13":                         "python-urllib",
		"python-requests/2.32.3":                     "python-requests",
		"Python/3.13 aiohttp/3.9.1":                  "aiohttp",
		"Go-http-client/1.1":                         "go-http-client",
		"mise/2026.8.12 linux-x64 (2026-08-24) bash": "mise",
		"node": "node",
		"node-fetch/1.0 (+https://github.com/bitinn/node-fetch)": "node-fetch",
		"undici":                           "undici",
		"axios/1.7.9":                      "axios",
		"Bun/1.4.4":                        "bun",
		"octokit-core.js/5.0.0 Node.js/20": "octokit",
		"actions/github-script octokit-core.js/5.0.0": "github-actions-toolkit",
		"omp/18.18.6": "omp",
		"omp":         "omp",
		"Mozilla/5.0 (X11; Linux x86_64; curl/1) Gecko": "unknown",
		"probe-client/1.0": "unknown",
		"":                 "unknown",
		"ghp_000000000000000000000000000000000000": "unknown",
		"github cli 2.98.0":                        "unknown",
		"(curl/8.14.1":                             "unknown",
		"Python/3.13 (a) (b c) aiohttp/3.9.1":      "aiohttp",
	} {
		if got := userAgentFamily(agent); got != want {
			t.Errorf("userAgentFamily(%q) = %q; want %q", agent, got, want)
		}
	}
}
