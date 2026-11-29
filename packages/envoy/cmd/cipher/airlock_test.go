// packages/envoy/cmd/cipher/airlock_test.go
//
// What a command gets when the broker holds its secret back: the placeholder, the proxy, the
// NO_PROXY that keeps the bound hosts on it, the trust bundle and the wgetrc beside it, and the
// tidying each run does first. Nothing here holds a credential — a placeholder stands for one,
// and the certificate is a public one — so these tests print what they compare.
package main

import (
	"bufio"
	"bytes"
	"encoding/pem"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/cipheraddr"
)

// testAirlockPlaceholder is one placeholder in the broker's own shape: placeholder.Prefix and
// placeholder.Length (32) characters of placeholder.Alphabet, as placeholder.Mint draws them
// (internal/cipher/placeholder).
const testAirlockPlaceholder = "agent-secrets-placeholder-aBcD1234aBcD1234aBcD1234aBcD1234"

// testAirlockCertificate is the PEM the release carries as the proxy's certificate authority.
// Nothing here parses it: the bundle is a file of concatenated PEM blocks, and what is tested is
// that the command's bundle holds both this and the trust it came with.
const testAirlockCertificate = "-----BEGIN CERTIFICATE-----\nMIIAIRLOCKPROXYCERTIFICATE\n-----END CERTIFICATE-----\n"

// testRelease is a release of one airlock name bound to hosts, with the slots given.
func testRelease(name string, hosts []string, slots map[string]string) *AirlockRelease {
	return &AirlockRelease{
		ProxyURL:      "http://airlock.broker.example:3128",
		CACertificate: testAirlockCertificate,
		ProxyPassword: testAirlockPlaceholder,
		Names:         map[string]AirlockName{name: {Value: testAirlockPlaceholder, Slots: slots, Hosts: hosts}},
	}
}

// prepareAirlock is prepareProxyFilesFor with one environment as both agent-secrets' own and the
// command's, as a test that releases no value into the command's environment has.
func prepareAirlock(environ []string, release *AirlockRelease, grantID string, expiresAt *time.Time) (airlockFiles, error) {
	return prepareProxyFilesFor(environ, environ, release, grantID, expiresAt)
}

// childEnvMap is buildChildEnv's answer as a map, for a test that asks after single variables.
func childEnvMap(t *testing.T, environ []string, values map[string]string, release *AirlockRelease, files airlockFiles) map[string]string {
	t.Helper()
	env, err := buildChildEnv(environ, values, release, files)
	if err != nil {
		t.Fatalf("buildChildEnv: %v", err)
	}
	out := make(map[string]string, len(env))
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok {
			out[k] = v
		}
	}
	return out
}

// TestAirlockNoProxyKeepsTheBoundHostsOnTheProxy pins the one list the airlock gets wrong in both
// directions: an entry that stays takes a secret's request past the proxy with a placeholder in
// it, and an entry that is missing sends a request the proxy refuses (a private address) or
// cannot reach (the broker itself) through it. An entry with a trailing dot is the same name
// fully qualified, which Bun's fetch, the runtime `dispatch result` writes with, reads as covering
// the bound host, so it is held to the bound hosts as the name without it is. Bun also splits the
// list on white space, so a bound host that a space, a tab or a line feed joins to another entry
// is dropped as one between commas is, the other entry is kept, and the child's list holds no
// white space in any row.
func TestAirlockNoProxyKeepsTheBoundHostsOnTheProxy(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", []string{"api.example.com", "*.cdn.example.com", "dispatch.example.test"}, map[string]string{"value": testAirlockPlaceholder})
	for _, row := range []struct {
		name        string
		environ     []string
		wantEntries []string
		wantGone    []string
	}{
		{
			name: "an inherited star is dropped and a plain entry kept",
			environ: []string{
				"AGENT_SECRETS_URL=https://broker.internal.example",
				"NO_PROXY=*,intranet.example.org",
			},
			wantEntries: []string{"intranet.example.org", "broker.internal.example"},
			wantGone:    []string{"*"},
		},
		{
			name: "an entry naming a bound host is dropped, however it is spelled",
			environ: []string{
				"AGENT_SECRETS_URL=https://broker.internal.example",
				"NO_PROXY=api.example.com,.cdn.example.com,example.com,api.example.com:443,intranet.example.org",
			},
			wantEntries: []string{"intranet.example.org"},
			wantGone:    []string{"api.example.com", ".cdn.example.com", "example.com", "api.example.com:443"},
		},
		{
			name: "the lower-case spelling wins when both are set",
			environ: []string{
				"AGENT_SECRETS_URL=https://broker.internal.example",
				"NO_PROXY=upper.example.org",
				"no_proxy=lower.example.org",
			},
			wantEntries: []string{"lower.example.org"},
			wantGone:    []string{"upper.example.org"},
		},
		{
			name:        "the broker's host without a port",
			environ:     []string{"AGENT_SECRETS_URL=https://broker.internal.example"},
			wantEntries: []string{"broker.internal.example"},
		},
		{
			name:        "the broker's host with a port, which the entry drops",
			environ:     []string{"AGENT_SECRETS_URL=https://broker.internal.example:8443"},
			wantEntries: []string{"broker.internal.example"},
			wantGone:    []string{"broker.internal.example:8443"},
		},
		{
			// The broker's host is held to the bound hosts as any entry is: a parent domain of a
			// bound host, the bound host itself on another port, and a host under a bound "*."
			// name each leave the list, so the bound host's requests stay on the proxy.
			name:     "a broker host that is a parent domain of a bound host",
			environ:  []string{"AGENT_SECRETS_URL=https://example.com"},
			wantGone: []string{"example.com"},
		},
		{
			name:     "a broker host that is a bound host on another port",
			environ:  []string{"AGENT_SECRETS_URL=https://api.example.com:8443"},
			wantGone: []string{"api.example.com"},
		},
		{
			name:     "a broker host under a bound *. name",
			environ:  []string{"AGENT_SECRETS_URL=https://secrets.cdn.example.com"},
			wantGone: []string{"secrets.cdn.example.com"},
		},
		{
			name: "an inherited entry with a trailing dot naming a bound host or its parent",
			environ: []string{
				"AGENT_SECRETS_URL=https://broker.internal.example",
				"NO_PROXY=dispatch.example.test.,.dispatch.example.test.,example.test.,.example.test.,intranet.example.org",
			},
			wantEntries: []string{"intranet.example.org"},
			wantGone:    []string{"dispatch.example.test.", ".dispatch.example.test.", "example.test.", ".example.test."},
		},
		{
			// A row of its own: beside "dispatch.example.test." the list keeps one spelling of
			// each name in any case, so this entry would leave it whatever the test made of it.
			name: "an inherited bound host in capitals with a trailing dot",
			environ: []string{
				"AGENT_SECRETS_URL=https://broker.internal.example",
				"NO_PROXY=DISPATCH.EXAMPLE.TEST.,intranet.example.org",
			},
			wantEntries: []string{"intranet.example.org"},
			wantGone:    []string{"DISPATCH.EXAMPLE.TEST."},
		},
		{
			name:     "a broker host that is a bound host with a trailing dot",
			environ:  []string{"AGENT_SECRETS_URL=https://dispatch.example.test.:8443"},
			wantGone: []string{"dispatch.example.test.", "dispatch.example.test"},
		},
		{
			name:     "a broker host that is a parent domain of a bound host with a trailing dot",
			environ:  []string{"AGENT_SECRETS_URL=https://example.test."},
			wantGone: []string{"example.test.", "example.test"},
		},
		{
			name:        "control: a sibling entry with a trailing dot stays",
			environ:     []string{"AGENT_SECRETS_URL=https://broker.internal.example", "NO_PROXY=secrets.example.test."},
			wantEntries: []string{"secrets.example.test.", "broker.internal.example"},
		},
		{
			name:        "an inherited bound host a space joins to another entry",
			environ:     []string{"AGENT_SECRETS_URL=https://broker.internal.example", "NO_PROXY=other.test dispatch.example.test"},
			wantEntries: []string{"other.test", "broker.internal.example"},
			wantGone:    []string{"dispatch.example.test", "other.test dispatch.example.test"},
		},
		{
			name:        "an inherited bound host a tab joins to another entry",
			environ:     []string{"AGENT_SECRETS_URL=https://broker.internal.example", "NO_PROXY=other.test\tdispatch.example.test"},
			wantEntries: []string{"other.test", "broker.internal.example"},
			wantGone:    []string{"dispatch.example.test", "other.test\tdispatch.example.test"},
		},
		{
			name:        "a list of commas, spaces, tabs and a line feed, with bound hosts among it",
			environ:     []string{"AGENT_SECRETS_URL=https://broker.internal.example", "NO_PROXY=intranet.example.org, other.test\tapi.example.com ,\nx.example.net  .cdn.example.com"},
			wantEntries: []string{"intranet.example.org", "other.test", "x.example.net", "broker.internal.example"},
			wantGone:    []string{"api.example.com", ".cdn.example.com"},
		},
		{
			name:        "control: a sibling broker host stays",
			environ:     []string{"AGENT_SECRETS_URL=https://secrets.example.com"},
			wantEntries: []string{"secrets.example.com"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := airlockNoProxy(row.environ, release)
			if strings.ContainsFunc(got, unicode.IsSpace) {
				t.Errorf("NO_PROXY = %q, want no white space in it", got)
			}
			entries := strings.Split(got, ",")
			has := func(want string) bool {
				for _, e := range entries {
					if e == want {
						return true
					}
				}
				return false
			}
			for _, want := range append(append([]string{}, row.wantEntries...), airlockFixedNoProxy...) {
				if !has(want) {
					t.Errorf("NO_PROXY = %q, want an entry %q", got, want)
				}
			}
			for _, unwanted := range row.wantGone {
				if has(unwanted) {
					t.Errorf("NO_PROXY = %q, want no entry %q", got, unwanted)
				}
			}
		})
	}
}

// TestAFixedNoProxyEntryOverABoundHostIsDropped: a fixed NO_PROXY entry is held to the bound hosts
// as an inherited one is. With Dispatch's tailnet name bound, `.ts.net` leaves the list, so a
// write to it goes through the proxy rather than straight out with a placeholder in it; the
// broker's own tailnet name, which the release does not bind, stays, and so does every other fixed
// entry. A grant bound to a host outside the tailnet keeps `.ts.net`.
func TestAFixedNoProxyEntryOverABoundHostIsDropped(t *testing.T) {
	environ := []string{"AGENT_SECRETS_URL=https://secrets.example-tailnet.ts.net"}
	entries := func(hosts ...string) []string {
		return strings.Split(airlockNoProxy(environ, testRelease("DISPATCH_RESULTS_TOKEN", hosts, map[string]string{"value": testAirlockPlaceholder})), ",")
	}
	dispatch := entries("dispatch.example-tailnet.ts.net")
	if slices.Contains(dispatch, ".ts.net") || !slices.Contains(dispatch, "secrets.example-tailnet.ts.net") {
		t.Fatalf("with Dispatch's tailnet name bound, NO_PROXY = %q; want no .ts.net and the broker's own name", dispatch)
	}
	for _, fixed := range airlockFixedNoProxy {
		if fixed != ".ts.net" && !slices.Contains(dispatch, fixed) {
			t.Errorf("with Dispatch's tailnet name bound, NO_PROXY = %q; want the fixed entry %q kept", dispatch, fixed)
		}
	}
	if github := entries("api.github.com"); !slices.Contains(github, ".ts.net") {
		t.Fatalf("with api.github.com bound, NO_PROXY = %q; want .ts.net kept", github)
	}
}

// TestAirlockNoProxyReachesTheClusterAPIServerDirectly: in a Kubernetes pod the kubelet puts the
// cluster API server's address in KUBERNETES_SERVICE_HOST, a ClusterIP of the cluster's Service
// range, which can be public address space that no fixed entry covers: GKE's default range is
// 34.118.224.0/20. Through the proxy that address is the broker's network's, not the command's, and
// the proxy refuses the broker cluster's own ranges, so kubectl under a grant failed with
// "Unable to connect to the server: Forbidden". The list carries the address after every other
// entry, once, and drops or moves none of them; with the variable unset or empty, or holding no
// address, or holding one the release binds, the list is what it was.
func TestAirlockNoProxyReachesTheClusterAPIServerDirectly(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", []string{"api.example.com", "*.cdn.example.com"}, map[string]string{"value": testAirlockPlaceholder})
	broker := "AGENT_SECRETS_URL=https://broker.internal.example"
	inherited := "NO_PROXY=intranet.example.org"
	// The list without the variable: the inherited entry, every fixed entry and the broker's host,
	// in that order.
	before := "intranet.example.org," + strings.Join(airlockFixedNoProxy, ",") + ",broker.internal.example"
	for _, row := range []struct {
		name    string
		environ []string
		release *AirlockRelease
		want    string
	}{
		{"unset", []string{broker, inherited}, release, before},
		{"empty", []string{broker, inherited, "KUBERNETES_SERVICE_HOST="}, release, before},
		{"an address in GKE's default Service range", []string{broker, inherited, "KUBERNETES_SERVICE_HOST=34.118.224.1"}, release, before + ",34.118.224.1"},
		{"an IPv6 address", []string{broker, inherited, "KUBERNETES_SERVICE_HOST=fd00:10:96::1"}, release, before + ",fd00:10:96::1"},
		{"the last of two entries, as execve reads them", []string{broker, inherited, "KUBERNETES_SERVICE_HOST=198.51.100.7", "KUBERNETES_SERVICE_HOST=34.118.224.1"}, release, before + ",34.118.224.1"},
		{
			"an address the inherited list already holds stays where it is, once",
			[]string{broker, "NO_PROXY=intranet.example.org,34.118.224.1", "KUBERNETES_SERVICE_HOST=34.118.224.1"},
			release,
			"intranet.example.org,34.118.224.1," + strings.Join(airlockFixedNoProxy, ",") + ",broker.internal.example",
		},
		{
			"an address the release binds",
			[]string{broker, inherited, "KUBERNETES_SERVICE_HOST=34.118.224.1"},
			testRelease("AIRLOCK_ME", []string{"api.example.com", "34.118.224.1"}, map[string]string{"value": testAirlockPlaceholder}),
			before,
		},
		// An IPv6 address is compared whole: the digits after its last colon are a group of the
		// address, not a port. Bound as "[fd00:10:96::1]:443" it is the same address, and a bound
		// fd00:10:96::5 is another address.
		{
			"an IPv6 address the release binds in brackets with a port",
			[]string{broker, inherited, "KUBERNETES_SERVICE_HOST=fd00:10:96::1"},
			testRelease("AIRLOCK_ME", []string{"api.example.com", "[fd00:10:96::1]:443"}, map[string]string{"value": testAirlockPlaceholder}),
			before,
		},
		{
			"an IPv6 address beside a bound address of the same /112",
			[]string{broker, inherited, "KUBERNETES_SERVICE_HOST=fd00:10:96::1"},
			testRelease("AIRLOCK_ME", []string{"api.example.com", "fd00:10:96::5"}, map[string]string{"value": testAirlockPlaceholder}),
			before + ",fd00:10:96::1",
		},
		// No kubelet writes anything but an address there. A name is not added, a bound one least of
		// all, and neither is a star or a list, which would take more than one address off the proxy.
		{"a bound host's name", []string{broker, inherited, "KUBERNETES_SERVICE_HOST=api.example.com"}, release, before},
		{"a star", []string{broker, inherited, "KUBERNETES_SERVICE_HOST=*"}, release, before},
		{"a list", []string{broker, inherited, "KUBERNETES_SERVICE_HOST=34.118.224.1,api.example.com"}, release, before},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := airlockNoProxy(row.environ, row.release); got != row.want {
				t.Errorf("NO_PROXY = %q\nwant        %q", got, row.want)
			}
		})
	}
}

// TestAirlockNoProxyReachesBothSpellings: a client reads one spelling or the other, so the child
// carries the same list under both.
func TestAirlockNoProxyReachesBothSpellings(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", []string{"api.example.com"}, map[string]string{"value": testAirlockPlaceholder})
	env := childEnvMap(t, []string{"AGENT_SECRETS_URL=https://broker.internal.example", "NO_PROXY=intranet.example.org"}, nil, release, testAirlockFiles)
	if env["NO_PROXY"] != env["no_proxy"] || env["NO_PROXY"] == "" {
		t.Fatalf("NO_PROXY = %q and no_proxy = %q, want one non-empty list under both", env["NO_PROXY"], env["no_proxy"])
	}
	if env["HTTPS_PROXY"] != env["https_proxy"] || env["HTTPS_PROXY"] == "" {
		t.Fatalf("HTTPS_PROXY = %q and https_proxy = %q, want one non-empty URL under both", env["HTTPS_PROXY"], env["https_proxy"])
	}
}

// TestAirlockAWSSlotsReachTheirOwnVariables: an AWS key pair behind the airlock is the one secret
// whose shape every AWS client reads from three variables of its own rather than from the name.
func TestAirlockAWSSlotsReachTheirOwnVariables(t *testing.T) {
	t.Parallel()
	id, secret, token := testAirlockPlaceholder+"-id", testAirlockPlaceholder+"-secret", testAirlockPlaceholder+"-token"
	for _, row := range []struct {
		name      string
		slots     map[string]string
		wantToken string
	}{
		{
			name:      "a key pair with a session token",
			slots:     map[string]string{"aws-access-key-id": id, "aws-secret-access-key": secret, "aws-session-token": token},
			wantToken: token,
		},
		{
			name:  "a key pair without one",
			slots: map[string]string{"aws-access-key-id": id, "aws-secret-access-key": secret},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			release := testRelease("AWS_KEYS", []string{"*.amazonaws.com"}, row.slots)
			env := childEnvMap(t, []string{"AGENT_SECRETS_URL=https://broker.internal.example"}, nil, release, testAirlockFiles)
			if env["AWS_ACCESS_KEY_ID"] != id || env["AWS_SECRET_ACCESS_KEY"] != secret {
				t.Errorf("AWS_ACCESS_KEY_ID = %q and AWS_SECRET_ACCESS_KEY = %q, want %q and %q", env["AWS_ACCESS_KEY_ID"], env["AWS_SECRET_ACCESS_KEY"], id, secret)
			}
			got, present := env["AWS_SESSION_TOKEN"]
			if row.wantToken == "" && present {
				t.Errorf("AWS_SESSION_TOKEN = %q, want it absent for a pair with no session token", got)
			}
			if row.wantToken != "" && got != row.wantToken {
				t.Errorf("AWS_SESSION_TOKEN = %q, want %q", got, row.wantToken)
			}
		})
	}
}

// TestAirlockRefusesTwoAWSNames: one environment holds one AWS_ACCESS_KEY_ID, so a grant of two
// AWS key pairs behind the airlock is refused rather than silently resolved.
func TestAirlockRefusesTwoAWSNames(t *testing.T) {
	t.Parallel()
	slots := map[string]string{"aws-access-key-id": testAirlockPlaceholder, "aws-secret-access-key": testAirlockPlaceholder}
	release := testRelease("AWS_ONE", []string{"*.amazonaws.com"}, slots)
	release.Names["AWS_TWO"] = AirlockName{Value: testAirlockPlaceholder, Slots: slots, Hosts: []string{"*.amazonaws.com"}}
	_, err := buildChildEnv([]string{"AGENT_SECRETS_URL=https://broker.internal.example"}, nil, release, testAirlockFiles)
	if err == nil {
		t.Fatalf("buildChildEnv accepted two AWS names, want a refusal")
	}
	for _, want := range []string{"AWS_ONE", "AWS_TWO", "AWS_ACCESS_KEY_ID"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal %q does not name %s", err, want)
		}
	}
}

// TestAirlockProxyURLCarriesThePasswordAndParsesBack: the proxy reads the password of a Basic
// credential, so the URL must carry it and every client must be able to parse it out again,
// whether or not the placeholder holds a character a URL must escape. The URL is one
// cipheraddr.NamesAirlockProxy knows as the airlock's.
func TestAirlockProxyURLCarriesThePasswordAndParsesBack(t *testing.T) {
	t.Parallel()
	for _, password := range []string{
		testAirlockPlaceholder,
		"needs:escaping/@ and?more#",
	} {
		release := testRelease("AIRLOCK_ME", nil, nil)
		release.ProxyPassword = password
		got, err := airlockProxyURL(release)
		if err != nil {
			t.Fatalf("airlockProxyURL: %v", err)
		}
		parsed, err := url.Parse(got)
		if err != nil {
			t.Fatalf("the proxy URL %q does not parse: %v", got, err)
		}
		if parsed.User == nil {
			t.Fatalf("the proxy URL %q carries no credential", got)
		}
		if !cipheraddr.NamesAirlockProxy(got) {
			t.Errorf("the proxy URL's user is %q, which cipheraddr.NamesAirlockProxy does not know as the airlock's", parsed.User.Username())
		}
		back, set := parsed.User.Password()
		if !set || back != password {
			t.Errorf("the proxy URL's password reads back as %q (set %v), want %q", back, set, password)
		}
		if parsed.Host != "airlock.broker.example:3128" {
			t.Errorf("the proxy URL's host is %q, want the broker's proxy", parsed.Host)
		}
	}
}

// TestAirlockProxyURLRefusesAnUnusableOne: a URL with no host would leave every client with a
// proxy setting it cannot dial, so it is a refusal rather than a broken environment.
func TestAirlockProxyURLRefusesAnUnusableOne(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", nil, nil)
	release.ProxyURL = "not a url at all"
	if _, err := airlockProxyURL(release); err == nil {
		t.Fatalf("airlockProxyURL accepted %q", release.ProxyURL)
	}
}

// TestPrepareAirlockWritesTheTrustBundleAndWgetrc pins the two files: where they are, their
// modes and their directory's, that the bundle holds the trust the command came with as well as
// the proxy's certificate, that the wgetrc keeps the lines of an inherited one and names the
// bundle, and that neither file is in the working directory, which a check of this change greps
// for the secret's value.
func TestPrepareAirlockWritesTheTrustBundleAndWgetrc(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	inheritedRoots := filepath.Join(t.TempDir(), "roots.pem")
	const rootPEM = "-----BEGIN CERTIFICATE-----\nMIIINHERITEDROOT\n-----END CERTIFICATE-----\n"
	if err := os.WriteFile(inheritedRoots, []byte(rootPEM), 0o644); err != nil {
		t.Fatalf("write the inherited roots: %v", err)
	}
	inheritedWgetrc := filepath.Join(t.TempDir(), "wgetrc")
	if err := os.WriteFile(inheritedWgetrc, []byte("tries = 3\n"), 0o644); err != nil {
		t.Fatalf("write the inherited wgetrc: %v", err)
	}
	environ := []string{
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"SSL_CERT_FILE=" + inheritedRoots,
		"WGETRC=" + inheritedWgetrc,
	}
	expires := time.Now().Add(time.Hour)
	files, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", &expires)
	if err != nil {
		t.Fatalf("prepareAirlock: %v", err)
	}

	dir := grantDirOf(t, filepath.Join(runtimeDir, "agent-secrets", "airlock"), "grant-one", files.bundle)
	if filepath.Dir(files.bundle) != dir || filepath.Dir(files.wgetrc) != dir {
		t.Fatalf("the files are at %q and %q, want both under %q", files.bundle, files.wgetrc, dir)
	}
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for _, path := range []string{files.bundle, files.wgetrc} {
		if filepath.Dir(path) == cwd {
			t.Fatalf("%q is in the working directory, where nothing of a grant may be written", path)
		}
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat the grant's directory: %v", err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("the grant's directory is mode %o, want 700", info.Mode().Perm())
	}
	for _, path := range []string{files.bundle, files.wgetrc, filepath.Join(dir, "expires")} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("%s is mode %o, want 600", filepath.Base(path), info.Mode().Perm())
		}
	}

	bundle, err := os.ReadFile(files.bundle)
	if err != nil {
		t.Fatalf("read the bundle: %v", err)
	}
	if !strings.Contains(string(bundle), rootPEM) {
		t.Errorf("the bundle does not hold the trust the command came with:\n%s", bundle)
	}
	if !strings.Contains(string(bundle), testAirlockCertificate) {
		t.Errorf("the bundle does not hold the proxy's certificate:\n%s", bundle)
	}
	wgetrc, err := os.ReadFile(files.wgetrc)
	if err != nil {
		t.Fatalf("read the wgetrc: %v", err)
	}
	if want := "tries = 3\nca_certificate = " + files.bundle + "\n"; string(wgetrc) != want {
		t.Errorf("the wgetrc is %q, want %q", wgetrc, want)
	}
	stamp, err := os.ReadFile(filepath.Join(dir, "expires"))
	if err != nil {
		t.Fatalf("read the expires file: %v", err)
	}
	if string(stamp) != expires.Format(time.RFC3339) {
		t.Errorf("the expires file holds %q, want the grant's expiry in RFC 3339", stamp)
	}
}

// TestTrustBundleWithoutASystemOneIsTheProxyAlone: a machine with no trust file to name leaves
// the command the proxy's certificate and nothing else, which is what it had.
func TestTrustBundleWithoutASystemOneIsTheProxyAlone(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "not-there.pem")
	got := string(trustBundle([]string{"SSL_CERT_FILE=" + missing}, testAirlockCertificate))
	if got != testAirlockCertificate && !strings.Contains(got, testAirlockCertificate) {
		t.Fatalf("the bundle is %q, want the proxy's certificate in it", got)
	}
	if strings.Contains(got, "not-there") {
		t.Fatalf("the bundle names a file that is not there: %q", got)
	}
}

// TestTrustBundleKeepsEveryBundleVariablesTrust: the bundle is the trust the command would have
// had, and a command that names a private authority in any bundle variable - not SSL_CERT_FILE
// alone - would have had that authority. Its calls to that authority's hosts go direct, since
// NO_PROXY sends every host no entry binds direct, so a bundle without it fails them. A variable
// naming a file that cannot be read names no trust the command would have had either, and the
// run goes on without it; a second variable naming a file already in the bundle adds nothing.
// GRPC_DEFAULT_SSL_ROOTS_FILE_PATH is one of them: gRPC's C core reads its roots from that file
// alone, as curl, Python requests, git and the AWS SDKs read theirs from their own variable alone,
// and its authority joins the bundle as theirs do.
func TestTrustBundleKeepsEveryBundleVariablesTrust(t *testing.T) {
	t.Parallel()
	const (
		systemRoots = "-----BEGIN CERTIFICATE-----\nMIIINHERITEDROOT\n-----END CERTIFICATE-----\n"
		nodeRoot    = "-----BEGIN CERTIFICATE-----\nMIIICORPORATEROOT\n-----END CERTIFICATE-----\n"
		pythonRoot  = "-----BEGIN CERTIFICATE-----\nMIIILABORATORYROOT\n-----END CERTIFICATE-----\n"
		grpcRoot    = "-----BEGIN CERTIFICATE-----\nMIIIGRPCSERVICEROOT\n-----END CERTIFICATE-----\n"
	)
	dir := t.TempDir()
	write := func(name, body string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return path
	}
	roots, node, python, grpcRoots := write("roots.pem", systemRoots), write("corp.pem", nodeRoot), write("lab.pem", pythonRoot), write("grpc.pem", grpcRoot)
	unreadable := filepath.Join(dir, "not-there.pem")
	runtimeDir := t.TempDir()
	environ := []string{
		"XDG_RUNTIME_DIR=" + runtimeDir,
		"SSL_CERT_FILE=" + roots,
		"NODE_EXTRA_CA_CERTS=" + node,
		"REQUESTS_CA_BUNDLE=" + python,
		"AWS_CA_BUNDLE=" + node, // the same file twice: its certificate goes in once
		"CURL_CA_BUNDLE=" + unreadable,
		"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH=" + grpcRoots,
	}
	expires := time.Now().Add(time.Hour)
	files, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", &expires)
	if err != nil {
		t.Fatalf("prepareAirlock with a bundle variable naming a file that cannot be read: %v", err)
	}
	data, err := os.ReadFile(files.bundle)
	if err != nil {
		t.Fatalf("read the bundle: %v", err)
	}
	bundle := string(data)
	t.Logf("the bundle is:\n%s", bundle)
	for what, want := range map[string]string{
		"the trust SSL_CERT_FILE named":                    systemRoots,
		"the trust NODE_EXTRA_CA_CERTS named":              nodeRoot,
		"the trust REQUESTS_CA_BUNDLE named":               pythonRoot,
		"the trust GRPC_DEFAULT_SSL_ROOTS_FILE_PATH named": grpcRoot,
		"the proxy's own certificate":                      testAirlockCertificate,
	} {
		if !strings.Contains(bundle, want) {
			t.Errorf("the bundle does not hold %s:\n%s", what, bundle)
		}
	}
	if n := strings.Count(bundle, nodeRoot); n != 1 {
		t.Errorf("the certificate two variables name is in the bundle %d times, want once:\n%s", n, bundle)
	}
	if strings.Contains(bundle, "not-there") {
		t.Errorf("the bundle names a file that cannot be read: %s", bundle)
	}
	if !strings.HasSuffix(bundle, testAirlockCertificate) {
		t.Errorf("the bundle does not end in the proxy's certificate, which goes in after the trust the command came with:\n%s", bundle)
	}
}

// TestPrepareAirlockTidiesWhatEarlierRunsLeft: nothing of this CLI runs once the command starts,
// so each run tidies first. A grant that has expired goes, one whose run never finished writing
// (no expires file) goes, the directory a run that died left part-built goes once it is older
// than any build, one that lasts until its session ends stays, the directory another run is
// building now stays, and this run's own directory is there when it returns.
func TestPrepareAirlockTidiesWhatEarlierRunsLeft(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	root := filepath.Join(runtimeDir, "agent-secrets", "airlock")
	leave := func(name, expires string, writeExpires bool) string {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
		if writeExpires {
			if err := os.WriteFile(filepath.Join(dir, "expires"), []byte(expires), 0o600); err != nil {
				t.Fatalf("write %s/expires: %v", dir, err)
			}
		}
		return dir
	}
	expired := leave("grant-expired", time.Now().Add(-time.Minute).Format(time.RFC3339), true)
	unfinished := leave("grant-unfinished", "", false)
	unreadable := leave("grant-unreadable", "not a time at all", true)
	live := leave("grant-live", time.Now().Add(time.Hour).Format(time.RFC3339), true)
	session := leave("grant-session", "", true)
	stale := leave(airlockBuildPrefix+"of-a-run-that-died", "", false)
	if err := os.Chtimes(stale, time.Now().Add(-2*airlockBuildLifetime), time.Now().Add(-2*airlockBuildLifetime)); err != nil {
		t.Fatalf("age %s: %v", stale, err)
	}
	building := leave(airlockBuildPrefix+"of-another-run-right-now", "", false)

	expires := time.Now().Add(time.Hour)
	files, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + runtimeDir}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", &expires)
	if err != nil {
		t.Fatalf("prepareAirlock: %v", err)
	}
	for _, dir := range []string{expired, unfinished, unreadable, stale} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("%s is still there, want it tidied away", filepath.Base(dir))
		}
	}
	for _, dir := range []string{live, session, building, filepath.Dir(files.bundle)} {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("%s is gone, want it kept: %v", filepath.Base(dir), err)
		}
	}
}

// TestPrepareAirlockIsNeverSeenHalfWrittenByAnotherRunsTidy drives the interleaving two runs
// that share a runtime directory really have - parallel tool calls of one agent do - with one
// run preparing while another run's tidy sweeps the same root. A directory under its final name
// must hold every file this run's command will read, the expires file among them: a tidy that
// finds no expires file reads the directory as one a run left unfinished and removes it, which
// takes away the other run's bundle while it is being written.
func TestPrepareAirlockIsNeverSeenHalfWrittenByAnotherRunsTidy(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	root := filepath.Join(runtimeDir, "agent-secrets", "airlock")
	environ := []string{"XDG_RUNTIME_DIR=" + runtimeDir}
	expires := time.Now().Add(time.Hour)

	// The other run: its tidy keeps its own grant alone, and after each sweep it reads what is
	// left under a final name. Each complaint is sent once; the preparations go on either way,
	// since a run that fails outright is the same bug seen from the other side.
	complaints := make(chan string, 1)
	stop, swept := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(swept)
		for {
			select {
			case <-stop:
				return
			default:
			}
			tidyAirlockDirs(root, "the-other-runs-grant", time.Now())
			entries, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
					continue // a directory a run is still building, which carries no final name
				}
				for _, name := range []string{"ca-bundle.pem", "wgetrc", "expires"} {
					if _, err := os.Stat(filepath.Join(root, entry.Name(), name)); err != nil {
						select {
						case complaints <- fmt.Sprintf("%s is under its final name without %s: %v", entry.Name(), name, err):
						default:
						}
					}
				}
			}
		}
	}()

	for i := range 150 {
		grant := fmt.Sprintf("grant-%03d", i)
		files, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), grant, &expires)
		if err != nil {
			close(stop)
			<-swept
			t.Fatalf("%s: prepareAirlock while another run tidied the same root: %v", grant, err)
		}
		grantDirOf(t, root, grant, files.bundle)
	}
	close(stop)
	<-swept
	select {
	case complaint := <-complaints:
		t.Fatalf("another run's tidy saw an unfinished directory under its final name: %s", complaint)
	default:
	}
}

// TestPrepareAirlockTwiceForOneGrantKeepsTheDirectoryThatIsThere: two runs can be given the same
// grant, and the second finds the first's finished directory under the name its own would take.
// It answers that directory rather than writing over files the first run's command may be
// reading at that moment, and the directory it built for itself is gone.
func TestPrepareAirlockTwiceForOneGrantKeepsTheDirectoryThatIsThere(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtimeDir}
	expires := time.Now().Add(time.Hour)
	first, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", &expires)
	if err != nil {
		t.Fatalf("the first run: %v", err)
	}
	second, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", &expires)
	if err != nil {
		t.Fatalf("the second run for the same grant: %v", err)
	}
	if second.bundle != first.bundle || second.wgetrc != first.wgetrc {
		t.Fatalf("the second run answers %+v, want the first run's %+v", second, first)
	}
	for _, path := range []string{first.bundle, first.wgetrc, filepath.Join(filepath.Dir(first.bundle), "expires")} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s is not there after the second run: %v", filepath.Base(path), err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(runtimeDir, "agent-secrets", "airlock"))
	if err != nil {
		t.Fatalf("read the airlock root: %v", err)
	}
	// The root holds the key the directory names are keyed with (proxyTrustDirKey) and the one
	// grant directory, nothing else.
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	if want := []string{proxyTrustKeyFile, filepath.Base(filepath.Dir(first.bundle))}; !slices.Equal(names, want) {
		t.Fatalf("the airlock root holds %v, want %v, the key and the one grant directory: the second run's own is left behind", names, want)
	}
}

// TestPrepareAirlockFallsBackToTheTemporaryDirectory: a session with no XDG_RUNTIME_DIR writes
// under TMPDIR, and never into the working directory.
func TestPrepareAirlockFallsBackToTheTemporaryDirectory(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	files, err := prepareAirlock([]string{"TMPDIR=" + tmp}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
	if err != nil {
		t.Fatalf("prepareAirlock: %v", err)
	}
	want := grantDirOf(t, filepath.Join(tmp, "agent-secrets", "airlock"), "grant-one", files.bundle)
	if filepath.Dir(files.bundle) != want {
		t.Fatalf("the bundle is at %q, want it under %q", files.bundle, want)
	}
	stamp, err := os.ReadFile(filepath.Join(want, "expires"))
	if err != nil {
		t.Fatalf("read the expires file: %v", err)
	}
	if string(stamp) != "" {
		t.Errorf("the expires file holds %q, want the empty string for a grant that lasts until its session ends", stamp)
	}
}

// TestTheSharedTemporaryRootNamesThisUser: a session with neither XDG_RUNTIME_DIR nor TMPDIR in
// the environment it hands this CLI falls back to the system temporary directory, which every
// other user of the machine writes in too, and what goes under the root is the trust bundle the
// command verifies each of its direct calls against. The uid in the first element is what keeps
// a plain "agent-secrets" another user made from being the directory this run writes in. A base
// the session named itself is the session's own, so it carries no uid.
//
// The row names the system temporary directory by setting this process's own TMPDIR, which is
// where os.TempDir reads it, rather than calling os.TempDir itself: a test file of this module
// that calls it is one internal/testtmp's placement check refuses, since that is how a test
// comes to place a directory wherever it runs.
func TestTheSharedTemporaryRootNamesThisUser(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at airlock_test.go:798).
	joined := func(environ []string) string {
		base, elements := airlockRootParts(environ)
		return filepath.Join(base, elements[0], elements[1])
	}
	system := t.TempDir()
	t.Setenv("TMPDIR", system)
	root := joined(nil)
	want := filepath.Join(system, fmt.Sprintf("agent-secrets-%d", os.Getuid()), "airlock")
	if root != want {
		t.Errorf("the root of a session with neither variable set is %q, want %q", root, want)
	}
	named := joined([]string{"XDG_RUNTIME_DIR=/run/user/1000"})
	if want := filepath.Join("/run/user/1000", "agent-secrets", "airlock"); named != want {
		t.Errorf("the root under the session's own runtime directory is %q, want %q, which names no uid", named, want)
	}
}

// TestPrepareAirlockRefusesARootOthersCanWriteIn: a mode that lets a group or the world in is how
// another user comes to hold a root without the directory ever changing hands, and what they
// would hold is the trust bundle every direct call of the command is verified against. The run is
// refused with the path, and nothing is written under it.
func TestPrepareAirlockRefusesARootOthersCanWriteIn(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "agent-secrets", "airlock")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("make the root: %v", err)
	}
	// Chmod rather than a mode asked of MkdirAll, which takes the umask off what it is given.
	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatalf("open the root to everybody: %v", err)
	}
	_, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + base}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
	if err == nil {
		t.Fatalf("prepareAirlock wrote a grant's files under a root everybody can write in")
	}
	if !strings.Contains(err.Error(), root) {
		t.Errorf("the refusal is %q, want it to name %q", err, root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("read the root: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("the refused run left %d entries under the root; want none", len(entries))
	}
}

// TestPrepareAirlockRefusesARootThatIsASymbolicLink: a link is a root whose real directory
// whoever made the link chose, so the files would be written and read somewhere this run never
// named. It is refused with the path, and the directory the link points at is left empty.
func TestPrepareAirlockRefusesARootThatIsASymbolicLink(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	elsewhere := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "agent-secrets"), 0o700); err != nil {
		t.Fatalf("make the root's parent: %v", err)
	}
	root := filepath.Join(base, "agent-secrets", "airlock")
	if err := os.Symlink(elsewhere, root); err != nil {
		t.Fatalf("link the root somewhere else: %v", err)
	}
	_, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + base}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
	if err == nil {
		t.Fatalf("prepareAirlock wrote a grant's files through a root that is a symbolic link")
	}
	if !strings.Contains(err.Error(), root) {
		t.Errorf("the refusal is %q, want it to name %q", err, root)
	}
	entries, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatalf("read where the link points: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("the refused run left %d entries where the link points; want none", len(entries))
	}
}

// TestPrepareAirlockRefusesAParentOthersCanWriteIn: the root is two directories this CLI makes
// — "agent-secrets" under a base the session named, "agent-secrets-<uid>" under the shared
// temporary one, and "airlock" under either — and the check reaches both. A parent another user
// can write in is one they can rename the checked directory out of between the check and the
// write, and put their own wgetrc and trust bundle where the command will read them, so the run
// is refused with that parent's path and nothing is written under it.
//
// A parent another user owns is the same hole and cannot be made here, since this test runs as
// one unprivileged user; the mode is the shape of it this pod can stand up.
func TestPrepareAirlockRefusesAParentOthersCanWriteIn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv at airlock_test.go:897).
	for _, row := range []struct {
		name   string
		shared bool
	}{
		{name: "under the session's own runtime directory"},
		{name: "under the shared temporary directory", shared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			base := t.TempDir()
			var environ []string
			parent := filepath.Join(base, "agent-secrets")
			if row.shared {
				// The system temporary directory is this process's own TMPDIR, which is
				// where os.TempDir reads it; the CLI is handed an environment naming
				// neither variable, which is the session that falls back to it.
				t.Setenv("TMPDIR", base)
				parent = filepath.Join(base, fmt.Sprintf("agent-secrets-%d", os.Getuid()))
			} else {
				environ = []string{"XDG_RUNTIME_DIR=" + base}
			}
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatalf("make the root's parent: %v", err)
			}
			// Chmod rather than a mode asked of Mkdir, which takes the umask off what it is
			// given.
			if err := os.Chmod(parent, 0o777); err != nil {
				t.Fatalf("open the root's parent to everybody: %v", err)
			}
			_, err := prepareAirlock(environ, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
			if err == nil {
				t.Fatalf("prepareAirlock wrote a grant's files under a parent everybody can write in")
			}
			if !strings.Contains(err.Error(), parent) {
				t.Errorf("the refusal is %q, want it to name %q", err, parent)
			}
			entries, err := os.ReadDir(parent)
			if err != nil {
				t.Fatalf("read the root's parent: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("the refused run left %d entries under the parent; want none", len(entries))
			}
		})
	}
}

// TestPrepareAirlockRefusesAParentThatIsASymbolicLink: a link in the parent's place sends the
// root, and everything written under it, wherever whoever made the link pointed it. Making the
// root with one Mkdir per element rather than following the link is what sees it, so the run is
// refused with the parent's path and the directory the link points at is left empty.
func TestPrepareAirlockRefusesAParentThatIsASymbolicLink(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	elsewhere := t.TempDir()
	parent := filepath.Join(base, "agent-secrets")
	if err := os.Symlink(elsewhere, parent); err != nil {
		t.Fatalf("link the root's parent somewhere else: %v", err)
	}
	_, err := prepareAirlock([]string{"XDG_RUNTIME_DIR=" + base}, testRelease("AIRLOCK_ME", nil, nil), "grant-one", nil)
	if err == nil {
		t.Fatalf("prepareAirlock wrote a grant's files through a parent that is a symbolic link")
	}
	if !strings.Contains(err.Error(), parent) {
		t.Errorf("the refusal is %q, want it to name %q", err, parent)
	}
	entries, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatalf("read where the link points: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("the refused run left %d entries where the link points; want none", len(entries))
	}
}

// TestExecFormRunsACommandForANameBehindTheAirlock is the whole form end to end against the
// package's fake broker: a grant whose answer carries an airlock name and no value for it is not
// the "released no value" refusal, the command runs, its source line is the one it has always
// been, and its environment holds the placeholder, the proxy and a NO_PROXY that keeps the
// cluster API server of the pod it runs in off the proxy. Its last row reads the command itself
// while it runs: its /proc environ, its readable memory and every file under its working
// directory and the grant's runtime directory hold the placeholder, and nothing of the session
// key the CLI signed its requests with.
func TestExecFormRunsACommandForANameBehindTheAirlock(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	runtimeDir := t.TempDir()
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir,
		[]string{
			"XDG_RUNTIME_DIR=" + runtimeDir, "AGENT_SECRETS_HELPER_SOCK=",
			// Both spellings, since the machine running this test may hold either and the
			// lower-case one wins: what is under test is the list the child gets.
			"NO_PROXY=api.example.com,intranet.example.org",
			"no_proxy=api.example.com,intranet.example.org",
			// A pod's: GKE's default Service range, which no private range covers.
			"KUBERNETES_SERVICE_HOST=34.118.224.1",
		},
		"AIRLOCK_ME", "--", "env")
	if exit != 0 {
		t.Fatalf("exit = %d, want 0: stdout=%q stderr=%q", exit, stdout, stderr)
	}
	if strings.Contains(stderr, "released no value") {
		t.Fatalf("the airlock name was taken for an unreleased one: stderr=%q", stderr)
	}
	first, _, _ := strings.Cut(stderr, "\n")
	if want := "agent-secrets: AIRLOCK_ME from " + fakeSourceText(broker); first != want {
		t.Fatalf("the first stderr line is %q, want %q", first, want)
	}

	env := make(map[string]string)
	for _, line := range strings.Split(stdout, "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	proxy := "http://agent-secrets:" + testAirlockPlaceholder + "@airlock.broker.example:3128"
	for key, want := range map[string]string{
		"AIRLOCK_ME":         testAirlockPlaceholder,
		"HTTPS_PROXY":        proxy,
		"https_proxy":        proxy,
		"NODE_USE_ENV_PROXY": "1",
	} {
		if env[key] != want {
			t.Errorf("the command's %s is %q, want %q", key, env[key], want)
		}
	}
	// The bound host is off the inherited list and the entry that names nothing bound is on it.
	if strings.Contains(env["NO_PROXY"], "api.example.com") || !strings.Contains(env["NO_PROXY"], "intranet.example.org") {
		t.Errorf("the command's NO_PROXY is %q, want the bound host gone and the other inherited entry kept", env["NO_PROXY"])
	}
	for _, key := range []string{"NO_PROXY", "no_proxy"} {
		if !slices.Contains(strings.Split(env[key], ","), "34.118.224.1") {
			t.Errorf("the command's %s is %q, want the cluster API server's address 34.118.224.1 in it", key, env[key])
		}
	}
	airlockRoot := filepath.Join(runtimeDir, "agent-secrets", "airlock")
	bundle := env["CURL_CA_BUNDLE"]
	grantDir := grantDirOf(t, airlockRoot, "grant-airlock", bundle)
	if filepath.Base(bundle) != "ca-bundle.pem" {
		t.Errorf("the command's CURL_CA_BUNDLE is %q, want the grant directory's ca-bundle.pem", bundle)
	}
	for _, key := range airlockBundleVars {
		if env[key] != bundle {
			t.Errorf("the command's %s is %q, want %q", key, env[key], bundle)
		}
	}
	if want := filepath.Join(grantDir, "wgetrc"); env["WGETRC"] != want {
		t.Errorf("the command's WGETRC is %q, want %q", env["WGETRC"], want)
	}
	if env["AGENT_SECRETS_URL"] != broker.URL {
		t.Errorf("the command's AGENT_SECRETS_URL is %q, want the session's broker %q", env["AGENT_SECRETS_URL"], broker.URL)
	}

	// The memory and file scan. The broker's answer for a name behind the airlock carries its
	// placeholder alone, so the one secret the CLI holds that the command must not is its own
	// session key, read from the key dir to sign the request and the release. The CLI execs the
	// command in its own place, so this test, the CLI's parent, is the command's parent too and
	// may read its memory where the kernel lets only an ancestor read it (ptrace_scope 1). The
	// placeholder is found in each place the scan reads, so a scan that reads nothing fails.
	keyPEM, err := os.ReadFile(filepath.Join(keyDir, "key.pem"))
	if err != nil {
		t.Fatalf("read the session key: %v", err)
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		t.Fatalf("the session key file holds no PEM block")
	}
	needles := map[string][]byte{"the session key's PEM": keyPEM, "the session key's DER": block.Bytes}
	workDir := t.TempDir()
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(binary, "AIRLOCK_ME", "--", "sh", "-c", `env > env.txt && : > "$1" && { read -r _ || :; }`, "sh", ready)
	cmd.Dir = workDir
	cmd.Env = append(append(append(os.Environ(), hostIsolation(t)...),
		"AGENT_SECRETS_URL="+broker.URL, "AGENT_SECRETS_KEY_DIR="+keyDir),
		"XDG_RUNTIME_DIR="+runtimeDir, "AGENT_SECRETS_HELPER_SOCK=")
	hold, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("hold the command's stdin: %v", err)
	}
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		t.Fatalf("start agent-secrets: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		select {
		case err := <-exited:
			t.Fatalf("the command ended (%v) before it was read: %s", err, output.String())
		default:
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatalf("the command did not start within 30s: %s", output.String())
		}
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	places := map[string][]byte{}
	if places["its /proc environ"], err = os.ReadFile("/proc/" + pid + "/environ"); err != nil {
		t.Errorf("read the command's environ: %v", err)
	}
	memory, regions := readableMemory(t, pid)
	places["its readable memory"] = memory
	for _, dir := range []string{workDir, filepath.Join(runtimeDir, "agent-secrets")} {
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.Type().IsRegular() {
				places[path], _ = os.ReadFile(path)
			}
			return nil
		})
	}
	_ = hold.Close()
	if err := <-exited; err != nil {
		t.Fatalf("the command ended with %v, want 0 once its stdin closed: %s", err, output.String())
	}
	if regions == 0 {
		t.Fatalf("no region of the command's memory could be read, so the scan read nothing")
	}
	for _, place := range []string{"its /proc environ", "its readable memory", filepath.Join(workDir, "env.txt")} {
		if !bytes.Contains(places[place], []byte(testAirlockPlaceholder)) {
			t.Errorf("the placeholder is not in %s (%d bytes), so the scan of it read nothing", place, len(places[place]))
		}
	}
	for place, data := range places {
		for needle, value := range needles {
			if bytes.Contains(data, value) {
				t.Errorf("%s is in %s", needle, place)
			}
		}
	}
}

// readableMemory is every readable region of process pid's memory, read through /proc/<pid>/mem
// as its maps list them, and how many regions it read. A region over 1 GiB is a reservation
// nothing wrote to, and one at or above 1<<63 ([vsyscall]) is past what a read offset holds.
func readableMemory(t *testing.T, pid string) ([]byte, int) {
	t.Helper()
	maps, err := os.Open("/proc/" + pid + "/maps")
	if err != nil {
		t.Fatalf("open the command's maps: %v", err)
	}
	defer maps.Close()
	mem, err := os.Open("/proc/" + pid + "/mem")
	if err != nil {
		t.Fatalf("open the command's memory: %v", err)
	}
	defer mem.Close()
	var memory []byte
	regions := 0
	lines := bufio.NewScanner(maps)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) < 2 || !strings.Contains(fields[1], "r") {
			continue
		}
		low, high, ok := strings.Cut(fields[0], "-")
		start, err1 := strconv.ParseUint(low, 16, 64)
		end, err2 := strconv.ParseUint(high, 16, 64)
		if !ok || err1 != nil || err2 != nil || end-start > 1<<30 || start >= 1<<63 {
			continue
		}
		region := make([]byte, end-start)
		if n, err := mem.ReadAt(region, int64(start)); err == nil || n > 0 {
			memory = append(memory, region[:n]...)
			regions++
		}
	}
	return memory, regions
}
