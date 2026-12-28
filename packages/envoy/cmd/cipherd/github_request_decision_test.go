// cmd/cipherd/github_request_decision_test.go
// A row against the REAL compiled broker: the proxy the binary boots asks for a per-request
// decision on a GitHub request it binds to an installation, and the writer the binary boots
// records it. No other test covers that the boot joins the two.
package main

import (
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/url"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/testwait"
)

// decisionAPIHost is the GitHub API host this deployment reads, which is not api.github.com: the
// settings name it, and the proxy decides a request by what they name rather than by the word
// "github" in a host (BROKER_AIRLOCK_TEST_GITHUB_API_HOST, which config refuses in upper case or
// with a port).
const decisionAPIHost = "api.github.test"

// decisionAccount is the one account the App is installed on, so a request that names no
// repository still binds to an installation (onlyInstallation) and is decided.
const decisionAccount = "acme-org"

// decisionProfile is an installations-form profile: it names no github.value, so its grant holds
// one slot per installation, keyed github:<account>, and each request selects which installation
// carries it. That is the form the per-request decision covers; a github.value of token is bound
// once at release and is decided by its grant alone.
const decisionProfile = `{"name": "AIRLOCK_APP_DECIDED", "source": "AIRLOCK_APP",
	"github": {"accounts": ["` + decisionAccount + `"], "permissions": {"contents": "read", "metadata": "read"}}}`

// githubGrant is a grant of name whose placeholder is the one its installation slot carries, with
// a client that reaches the broker's own proxy. The rig's grant reads the value slot, which an
// installations-form profile has none of.
func githubGrant(r *airlockRereadRig, name, account string) proxied {
	r.t.Helper()
	granted := r.api.ask(r.pod, name)
	if granted.GrantID == nil {
		r.t.Fatalf("the pod's request for %s = %+v; want a grant at once", name, granted)
	}
	password, slots := airlockOf(r.api, r.pod, *granted.GrantID)
	held := slots[requests.GitHubSlot(account)]
	if password == "" || held == "" {
		r.t.Fatalf("the release of %s carries no proxy password or no %s slot: %q, %v", name, requests.GitHubSlot(account), password, slots)
	}
	anchor := x509.NewCertPool()
	certificate, err := os.ReadFile(r.certFile)
	if err != nil {
		r.t.Fatal(err)
	}
	if !anchor.AppendCertsFromPEM(certificate) {
		r.t.Fatalf("the airlock authority's certificate did not parse: %s", r.certFile)
	}
	proxyURL, err := url.Parse("http://agent:" + password + "@" + r.proxyAddr)
	if err != nil {
		r.t.Fatal("the proxy URL, which holds the grant's password, does not parse")
	}
	return proxied{grantID: *granted.GrantID, placeholder: held, client: &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: anchor, MinVersion: tls.VersionTLS12},
	}}}
}

// proxyDecisions is how many decisions on the proxy's route this broker has recorded, and the
// profile of the last of them. The route tells them from the App-operations route's, which another
// row covers and which would otherwise stand in for these.
func proxyDecisions(t *testing.T, r *airlockRereadRig) (count int, profile string) {
	t.Helper()
	rows, err := r.db.Query(testwait.Context(t),
		`select profile from github_request_decisions where route='proxy' order by at`)
	if err != nil {
		t.Fatalf("read the recorded proxy decisions: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&profile); err != nil {
			t.Fatalf("read a recorded proxy decision: %v", err)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the recorded proxy decisions: %v", err)
	}
	return count, profile
}

// TestTheBinaryDecidesEachGitHubRequestItBinds: the compiled broker converts one GitHub App
// credential, serves an installations-form profile of it, and a session's call through the
// broker's own proxy is decided by the policy that boot committed and recorded by the writer that
// boot built.
//
// This row exists for one line of main.go: Decider in the proxy.Options literal. Nothing else
// covers it. The boot row that reads github_request_decisions goes through the App-operations
// route, which holds the writer directly; every proxy test sets the proxy's decider field itself;
// and the end-to-end rig builds its own proxy.Options. Drop that line and all three stay green
// while the deployed proxy decides nothing at all.
//
// The negative control is that line removed from main.go, applied to the binary this row builds:
// the call is still carried, since a decision that is never asked refuses nothing, and no proxy
// decision is recorded, so the count below stays at zero and the row fails. The count is read
// before the call as well as after it, so a store that already held such a row, or a broker that
// recorded one for something else, cannot pass for the call this row makes.
func TestTheBinaryDecidesEachGitHubRequestItBinds(t *testing.T) {
	t.Parallel()
	github, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Plain: true})
	if err != nil {
		t.Fatalf("start the GitHub stand-in: %v", err)
	}
	t.Cleanup(github.Close)
	// The broker's own calls reach this one: the proxy's installation-token mint, and the
	// conversion gate's sampling of the repositories a profile that names none reaches.
	github.AnswerWith(proxyrulestest.NewGitHubStand(proxyrulestest.GitHubOptions{
		Installations: map[string]int64{decisionAccount: 7},
		// Bare names: the stand composes owner/name, so a full name here would be listed as
		// acme-org/acme-org/widgets and read as a repository outside the installation.
		Repositories: map[string][]string{decisionAccount: {"widgets"}},
	}).Answer)

	// What the proxy forwards to, named by the GitHub API host so the binding block runs.
	upstream, err := proxyrulestest.NewService(proxyrulestest.ServiceOptions{Hosts: []string{decisionAPIHost}})
	if err != nil {
		t.Fatalf("start the service the proxy forwards to: %v", err)
	}
	t.Cleanup(upstream.Close)

	r := startAirlockRereadWith(t, airlockRereadExtras{
		secrets: []string{rereadAppSecret(t, policytest.TypeValue(policy.TypeGitHubApp))},
		env: []string{
			"BROKER_AIRLOCK_TEST_GITHUB_API_BASE=" + github.URL(),
			"BROKER_AIRLOCK_TEST_GITHUB_API_HOST=" + decisionAPIHost,
			// The conversion reads this table for every App credential it moves, and fails
			// closed with none. The credential's own owner tag is the service the rig enrols,
			// which administers nothing, so the table is where its person comes from.
			gateOwnerTableEnv(t, map[string]string{"AIRLOCK_APP": ada}),
		},
		upstream: upstream,
		apps:     []string{"AIRLOCK_APP"},
	}, []string{decisionAPIHost}, decisionProfile)

	// The conversion is what makes this profile one Cedar decides; without its line the broker
	// would serve the profile from its tags and decide no request of it, and the count below
	// would read zero for a reason this row is not about.
	r.broker.AwaitRecord(t, policy.PolicyConversionMessage, nil)

	before, _ := proxyDecisions(t, r)
	if before != 0 {
		t.Fatalf("this broker had already recorded %d proxy decisions before its first call", before)
	}

	g := githubGrant(r, "AIRLOCK_APP_DECIDED", decisionAccount)
	sent := len(upstream.Requests())
	// The kind allows GET under /v1/ alone, and such a path carries no owner and repository for
	// the binder to read, so the call names one in the header the proxy reads and removes.
	answer, body := namedCall(t, g, decisionAPIHost, "/v1/decided")
	if answer.StatusCode != http.StatusOK {
		t.Fatalf("GET /v1/decided through the broker's proxy = %d %q; want the service's 200", answer.StatusCode, body)
	}
	if carried := len(upstream.Requests()) - sent; carried != 1 {
		t.Fatalf("the call reached the service %d times; want once, which is what a decided and allowed request does", carried)
	}

	recorded := awaitDecisions(t, r, "proxy", 1)
	if len(recorded) != 1 || recorded[0].profile != "AIRLOCK_APP_DECIDED" || !slices.Equal(recorded[0].repositories, []string{lifecycleRepository}) {
		t.Fatalf("the broker's own writer recorded %v; want one decision on AIRLOCK_APP_DECIDED naming %s, the repository the call named", recorded, lifecycleRepository)
	}
}
