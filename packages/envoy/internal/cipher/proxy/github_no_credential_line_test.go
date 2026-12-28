package proxy

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/metrics"
)

// TestACallWithNoPlaceholderNamesNoInstallation: a call to GitHub's API host that carries no
// placeholder of its grant falls to the grant's first (name, slot) and leaves with nothing swapped
// into it (choosePair), so GitHub reads it as a call with no credential, or with the command's own.
// Its line names no installation and no slot, which would say a token of acme's installation went
// out, and says instead which credential did (credential: none, or command for an Authorization
// header the swap left as the command wrote it) and which client sent the call (user_agent);
// broker_airlock_github_calls_total counts it under no installation. A call that carries the
// placeholder still names acme's installation and slot, and neither field. The named reverts:
// proxy-no-credential-line-names-installation, proxy-no-credential-line-says-none-for-own-header,
// proxy-no-credential-line-no-user-agent.
func TestACallWithNoPlaceholderNamesNoInstallation(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	rr := newRoutedRigWith(t, newFakeGrants(), Options{GitHubCalls: NewGitHubCalls(registry)}, routedStand(), appGrant(routedApp, "acme", "beta"))
	client := rr.client(rr.password)
	const agent = "probe-client/1.0"
	for i, row := range []struct {
		name    string
		headers []string
		want    string
	}{
		{name: "no Authorization header", headers: []string{"User-Agent", agent}, want: "none"},
		{name: "the command's own token", headers: []string{"User-Agent", agent, "Authorization", "token not-a-placeholder"}, want: "command"},
	} {
		from := len(rr.standCalls(0))
		rr.do(client, http.MethodGet, "https://"+boundHost+"/repos/upstream/u", "", row.headers...)
		calls := rr.standCalls(from)
		if len(calls) != 1 || calls[0].Minted || calls[0].Installation != 0 {
			t.Fatalf("%s: the stand answered %+v; want one call that carried no token it minted", row.name, calls)
		}
		line := rr.logs.callsAtLeast(t, i+1)[i]
		for _, name := range []string{"installation", "slot"} {
			if got, named := line.fields[name]; named {
				t.Errorf("%s: the call line names %s=%#v; want no such field (line %v)", row.name, name, got, line.fields)
			}
		}
		for name, want := range map[string]any{"credential": row.want, "user_agent": agent, "secret": routedApp, "path": "/repos/upstream/u"} {
			if got := line.fields[name]; got != want {
				t.Errorf("%s: the call line's %s = %#v; want %#v (line %v)", row.name, name, got, want, line.fields)
			}
		}
	}
	requireCalls(t, registry, "the two calls with no placeholder", map[string]int{callsLabelled("", routedApp, false): 2})

	// The control: a call that carries acme's placeholder names acme's installation and slot, and
	// says nothing of a credential or a client.
	if answer, body := rr.do(client, http.MethodGet, "https://"+boundHost+"/repos/acme/a", "", "User-Agent", agent, "Authorization", "token "+rr.holder(routedApp, "acme")); answer.StatusCode != http.StatusOK {
		t.Fatalf("the read of acme/a carrying acme's placeholder answered %d %q; want 200", answer.StatusCode, body)
	}
	line := rr.logs.callsAtLeast(t, 3)[2]
	checkAccountLine(t, "a read of acme/a carrying acme's placeholder", line, routedApp, requests.GitHubSlot("acme"), "acme", "path", 7001)
	for _, name := range []string{"credential", "user_agent"} {
		if got, named := line.fields[name]; named {
			t.Errorf("the placeholder's call line names %s=%#v; want no such field", name, got)
		}
	}
	requireCalls(t, registry, "after the placeholder's call", map[string]int{
		callsLabelled("", routedApp, false): 2, callsLabelled("7001", routedApp, false): 1,
	})
}
