package main

import (
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/cipheraddr"
)

const testAirlockPlaceholder = "agent-secrets-placeholder-aBcD1234aBcD1234aBcD1234aBcD1234"

const testAirlockProxyPassword = "airlock-aBcD1234aBcD1234aBcD1234aBcD1234"

const testAirlockCertificate = "-----BEGIN CERTIFICATE-----\nMIIAIRLOCKPROXYCERTIFICATE\n-----END CERTIFICATE-----\n"

func testRelease(name string, hosts []string, slots map[string]string) *AirlockRelease {
	return &AirlockRelease{
		ProxyURL:      "http://airlock.broker.example:3128",
		CACertificate: testAirlockCertificate,
		ProxyPassword: testAirlockPlaceholder,
		Names:         map[string]AirlockName{name: {Value: testAirlockPlaceholder, Slots: slots, Hosts: hosts}},
	}
}

func prepareAirlock(environ []string, release *AirlockRelease, grantID string, expiresAt *time.Time) (airlockFiles, error) {
	return prepareProxyTrustForCommand(environ, releasedEnv{}, release, grantID, expiresAt, io.Discard)
}

func releasedOf(t *testing.T, environ []string, values map[string]string, release *AirlockRelease) releasedEnv {
	t.Helper()
	released, err := releasedVariables(environ, nil, values, release)
	if err != nil {
		t.Fatalf("releasedVariables: %v", err)
	}
	return released
}

func childEnvMap(t *testing.T, environ []string, values map[string]string, release *AirlockRelease, files airlockFiles) map[string]string {
	t.Helper()
	env, err := buildChildEnv(environ, releasedOf(t, environ, values, release), release, files)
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
			name:        "a broker address with white space around it",
			environ:     []string{"AGENT_SECRETS_URL= https://broker.internal.example\n"},
			wantEntries: []string{"broker.internal.example"},
		},
		{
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

func TestAFixedNoProxyEntryOverABoundHostIsDropped(t *testing.T) {
	t.Parallel()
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

func TestAirlockNoProxyReachesTheClusterAPIServerDirectly(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", []string{"api.example.com", "*.cdn.example.com"}, map[string]string{"value": testAirlockPlaceholder})
	broker := "AGENT_SECRETS_URL=https://broker.internal.example"
	inherited := "NO_PROXY=intranet.example.org"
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

func TestAirlockRefusesTwoAWSNames(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	s := newCipherStandIn(t)
	s.answerRelease(t, "release-empty-variables.json", map[string]releaseEntry{
		"AWS_ONE": {from: "AIRLOCK_AWS_KEY"},
		"AWS_TWO": {from: "AIRLOCK_AWS_KEY", shift: 10},
	})
	requireRefusedAfterTheRelease(t, s, binary, keyDir, nil, fillLine("AWS_ONE", "AWS_TWO", "AWS_ACCESS_KEY_ID"), "AWS_ONE", "AWS_TWO")
}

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

func requireAirlockCaller(t *testing.T, user, wantSession string) {
	t.Helper()
	wantMachine, err := os.Hostname()
	if err != nil || wantMachine == "" {
		t.Fatalf("cannot verify the proxy machine field without this host's name: %v", err)
	}
	session, machine, invocation, ok := cipheraddr.AirlockProxyCaller(user)
	if !ok || session != wantSession || machine != wantMachine || invocation == "" {
		t.Errorf("proxy caller session %q, machine %q, invocation set %t, valid %t; want %q, %q, and an invocation",
			session, machine, invocation != "", ok, wantSession, wantMachine)
	}
}

func TestAirlockProxyURLRefusesAnUnusableOne(t *testing.T) {
	t.Parallel()
	release := testRelease("AIRLOCK_ME", nil, nil)
	release.ProxyURL = "not a url at all"
	if _, err := airlockProxyURL(release); err == nil {
		t.Fatalf("airlockProxyURL accepted %q", release.ProxyURL)
	}
}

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
		"AWS_CA_BUNDLE=" + node,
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

// If this test fails because it is brittle, delete it.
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

func TestPrepareAirlockIsNeverSeenHalfWrittenByAnotherRunsTidy(t *testing.T) {
	t.Parallel()
	runtimeDir := t.TempDir()
	root := filepath.Join(runtimeDir, "agent-secrets", "airlock")
	environ := []string{"XDG_RUNTIME_DIR=" + runtimeDir}
	expires := time.Now().Add(time.Hour)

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
					continue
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
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	if want := []string{proxyTrustKeyFile, filepath.Base(filepath.Dir(first.bundle))}; !slices.Equal(names, want) {
		t.Fatalf("the airlock root holds %v, want %v, the key and the one grant directory: the second run's own is left behind", names, want)
	}
}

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

func TestTheSharedTemporaryRootNamesThisUser(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of TMPDIR).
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

func TestPrepareAirlockRefusesARootOthersCanWriteIn(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	root := filepath.Join(base, "agent-secrets", "airlock")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("make the root: %v", err)
	}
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

func TestPrepareAirlockRefusesAParentOthersCanWriteIn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of TMPDIR).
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
				t.Setenv("TMPDIR", base)
				parent = filepath.Join(base, fmt.Sprintf("agent-secrets-%d", os.Getuid()))
			} else {
				environ = []string{"XDG_RUNTIME_DIR=" + base}
			}
			if err := os.Mkdir(parent, 0o700); err != nil {
				t.Fatalf("make the root's parent: %v", err)
			}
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

func TestExecFormRunsACommandForANameBehindTheAirlock(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, _ := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)

	runtimeDir := t.TempDir()
	stdout, stderr, exit := runAgentSecrets(t, binary, broker.URL, keyDir,
		[]string{
			"LEGION_SESSION_ID=fixture-legion-session",
			"GIT_CONFIG_COUNT=0",
			"XDG_RUNTIME_DIR=" + runtimeDir, "AGENT_SECRETS_HELPER_SOCK=",
			"NO_PROXY=api.example.com,intranet.example.org",
			"no_proxy=api.example.com,intranet.example.org",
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
	proxy := env["HTTPS_PROXY"]
	parsed, err := url.Parse(proxy)
	if err != nil || parsed.Scheme != "http" || parsed.Host != "airlock.broker.example:3128" || parsed.User == nil {
		t.Fatal("HTTPS_PROXY does not carry the broker's HTTP proxy and its credential")
	}
	if user := parsed.User.Username(); user != cipheraddr.AirlockProxyUser {
		t.Errorf("HTTPS_PROXY's user is %q, want %q", user, cipheraddr.AirlockProxyUser)
	}
	password, _ := parsed.User.Password()
	if password != testAirlockProxyPassword {
		t.Fatal("HTTPS_PROXY does not carry the grant's proxy password")
	}
	if credential := parsed.User.Username() + ":" + password; len(credential) > 57 {
		t.Errorf("HTTPS_PROXY holds a %d-byte Basic credential; want at most 57 bytes, one Base64 line in a client that wraps at 76 characters", len(credential))
	}
	git, err := url.Parse(env["GIT_CONFIG_VALUE_0"])
	if err != nil || git.Scheme != parsed.Scheme || git.Host != parsed.Host || git.User == nil {
		t.Fatal("the git proxy pair does not carry the broker's HTTP proxy and a credential")
	}
	requireAirlockCaller(t, git.User.Username(), "fixture-legion-session")
	if held, _ := git.User.Password(); held != password {
		t.Error("the git proxy pair does not carry the grant's proxy password")
	}
	for key, want := range map[string]string{
		"AIRLOCK_ME":         testAirlockPlaceholder,
		"HTTPS_PROXY":        proxy,
		"https_proxy":        proxy,
		"GIT_CONFIG_KEY_0":   "http.https://api.example.com/.proxy",
		"NODE_USE_ENV_PROXY": "1",
	} {
		if env[key] != want {
			t.Errorf("the command's %s is %q, want %q", key, env[key], want)
		}
	}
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
}
