package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/app/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// In the environment `agent-secrets NAME -- git push` gives a command whose NAME the secrets
// broker's airlock holds back, both HTTPS_PROXY and https_proxy name the airlock's proxy, whose
// URL's user is cipheraddr.AirlockProxyUser, and SSL_CERT_FILE names the airlock's authority. The
// gh `legion gh` runs with its directory's token keeps neither proxy variable and no ALL_PROXY or
// all_proxy, so it connects to GitHub directly; gh under the caller's own GH_TOKEN or GITHUB_TOKEN
// keeps the airlock's proxy, which alone swaps that placeholder, and the caller's ALL_PROXY. Each
// keeps the caller's NO_PROXY and no_proxy as they are, and none is given the trust store.
func TestGhKeepsTheAirlocksProxyForTheCallersTokenAlone(t *testing.T) {
	t.Parallel()
	airlock := "http://" + cipheraddr.AirlockProxyUser + ":placeholder@broker.internal.example:13381"
	caller := []string{
		"PATH=/usr/bin:/bin", "HOME=/home/example",
		"HTTPS_PROXY=" + airlock, "https_proxy=" + airlock, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2",
		"NO_PROXY=localhost,.internal", "no_proxy=localhost,.svc", "SSL_CERT_FILE=/tmp/airlock-bundle.pem",
	}
	lists := map[string]string{"NO_PROXY": "localhost,.internal", "no_proxy": "localhost,.svc", "SSL_CERT_FILE": "unset"}
	callers := map[string]string{"HTTPS_PROXY": airlock, "https_proxy": airlock, "ALL_PROXY": "http://127.0.0.1:1", "all_proxy": "http://127.0.0.1:2"}
	for _, tc := range []struct {
		name  string
		extra []string
		want  map[string]string
	}{
		{name: "a gh directory's token", want: map[string]string{"HTTPS_PROXY": "unset", "https_proxy": "unset", "ALL_PROXY": "unset", "all_proxy": "unset"}},
		{name: "the caller's GH_TOKEN", extra: []string{"GH_TOKEN=callers-placeholder-not-a-secret"}, want: callers},
		{name: "the caller's GITHUB_TOKEN", extra: []string{"GITHUB_TOKEN=callers-other-not-a-secret"}, want: callers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := map[string]string{}
			for _, entry := range ghChildEnviron(slices.Concat(caller, tc.extra), nil) {
				if name, value, ok := strings.Cut(entry, "="); ok {
					kept[name] = value
				}
			}
			for name, want := range lists {
				if got := valueOr(kept, name); got != want {
					t.Errorf("gh was handed %s=%q, want %q", name, got, want)
				}
			}
			for name, want := range tc.want {
				if got := valueOr(kept, name); got != want {
					t.Errorf("gh was handed %s=%q, want %q", name, got, want)
				}
			}
		})
	}
}

// airlockPlaceholder is an invented placeholder of the secrets broker's airlock: the broker's own
// prefix (cipheraddr.PlaceholderPrefix, which packages/envoy/internal/cipher/placeholder's Prefix
// is) and words that say it is no secret.
const airlockPlaceholder = cipheraddr.PlaceholderPrefix + "invented-not-a-secret"

// A daemon run inside `agent-secrets NAME -- command` hands its roles gh directories whose token is
// the airlock's placeholder, which only the airlock swaps for the real token. Under HTTPS_PROXY and
// https_proxy that name the airlock, gh run with such a directory keeps both, the caller's
// ALL_PROXY and all_proxy, and SSL_CERT_FILE and GIT_SSL_CAINFO, the airlock's bundle, by which gh
// and the git it starts verify the airlock; no other trust store reaches it. The directory read is
// the one gh is handed (GH_CONFIG_DIR of ghChildEnviron's set, as runGh hands it), never the
// caller's GH_CONFIG_DIR. Every other token (leakguard.TokenChildKeeps): a directory's token that
// is no placeholder keeps neither the airlock's proxy, nor ALL_PROXY, nor SSL_CERT_FILE, nor
// GIT_SSL_CAINFO, as the directory's row of TestGhKeepsTheAirlocksProxyForTheCallersTokenAlone
// does, and so does such a directory beside a caller's GH_CONFIG_DIR that holds a placeholder; a
// placeholder under a proxy that is not the airlock keeps the caller's proxies and no trust store;
// and the caller's own GH_TOKEN, a placeholder too here, keeps the airlock's proxy and ALL_PROXY
// and no trust store. Each keeps NO_PROXY and no_proxy as they are.
func TestGhKeepsTheAirlocksProxyAndBundleForAPlaceholderDirectoryToken(t *testing.T) {
	t.Parallel()
	airlock := "http://" + cipheraddr.AirlockProxyUser + ":placeholder@broker.internal.example:13381"
	const (
		other  = "http://127.0.0.1:3"
		bundle = "/invented/airlock-bundle.pem"
	)
	placeholderDir, tokenDir := ghDirHolding(t, airlockPlaceholder), ghDirHolding(t, "ghs_acme_write")
	caller := func(proxy string) []string {
		return []string{
			"PATH=/usr/bin:/bin", "HOME=/home/example",
			"HTTPS_PROXY=" + proxy, "https_proxy=" + proxy, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2",
			"NO_PROXY=localhost,.internal", "no_proxy=localhost,.svc",
			"SSL_CERT_FILE=" + bundle, "SSL_CERT_DIR=/invented/airlock-certs", "CURL_CA_BUNDLE=" + bundle, "GIT_SSL_CAINFO=" + bundle,
		}
	}
	always := map[string]string{
		"NO_PROXY": "localhost,.internal", "no_proxy": "localhost,.svc",
		"SSL_CERT_DIR": "unset", "CURL_CA_BUNDLE": "unset",
	}
	// proxies is gh's proxies, HTTPS_PROXY and https_proxy naming https, the caller's ALL_PROXY
	// and all_proxy, and its SSL_CERT_FILE and GIT_SSL_CAINFO, certFile.
	proxies := func(https, certFile string) map[string]string {
		return map[string]string{"HTTPS_PROXY": https, "https_proxy": https, "ALL_PROXY": "http://127.0.0.1:1", "all_proxy": "http://127.0.0.1:2", "SSL_CERT_FILE": certFile, "GIT_SSL_CAINFO": certFile}
	}
	direct := map[string]string{"HTTPS_PROXY": "unset", "https_proxy": "unset", "ALL_PROXY": "unset", "all_proxy": "unset", "SSL_CERT_FILE": "unset", "GIT_SSL_CAINFO": "unset"}
	for _, tc := range []struct {
		name string
		// proxy is what HTTPS_PROXY and https_proxy name, and dir the directory gh is handed.
		proxy, dir string
		extra      []string
		want       map[string]string
	}{
		{name: "a gh directory's placeholder", proxy: airlock, dir: placeholderDir, want: proxies(airlock, bundle)},
		{name: "a gh directory's token that is no placeholder", proxy: airlock, dir: tokenDir, want: direct},
		{
			name: "a gh directory's token beside a caller's GH_CONFIG_DIR that holds a placeholder", proxy: airlock, dir: tokenDir,
			extra: []string{"GH_CONFIG_DIR=" + placeholderDir}, want: direct,
		},
		{name: "a gh directory's placeholder under a proxy that is not the airlock", proxy: other, dir: placeholderDir, want: proxies(other, "unset")},
		{
			name: "the caller's GH_TOKEN, a placeholder too", proxy: airlock, dir: placeholderDir,
			extra: []string{"GH_TOKEN=" + cipheraddr.PlaceholderPrefix + "callers-not-a-secret"}, want: proxies(airlock, "unset"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kept := map[string]string{}
			for _, entry := range ghChildEnviron(slices.Concat(caller(tc.proxy), tc.extra), map[string]string{"GH_CONFIG_DIR": tc.dir}) {
				if name, value, ok := strings.Cut(entry, "="); ok {
					kept[name] = value
				}
			}
			if got := valueOr(kept, "GH_CONFIG_DIR"); got != tc.dir {
				t.Errorf("gh was handed GH_CONFIG_DIR=%q, want %q", got, tc.dir)
			}
			for _, want := range []map[string]string{always, tc.want} {
				for name, want := range want {
					if got := valueOr(kept, name); got != want {
						t.Errorf("gh was handed %s=%q, want %q", name, got, want)
					}
				}
			}
		})
	}
}

// Under `agent-secrets NAME=GH_TOKEN -- git push`, HTTPS_PROXY and https_proxy name the secrets
// broker's airlock, a proxy that reads TLS with a CA of its own (here the capture proxy), every
// trust-bundle variable names that CA's bundle, and the caller's GH_TOKEN is the airlock's
// placeholder. The guard's own visibility read of a repository, which the guards of `legion
// leak-check pre-push` and `legion gh` run through ghGuardRead (ghVisibilityReadChild), then takes
// no caller's token (leakguard.VisibilityTokenOf): gh is handed neither GH_TOKEN nor GITHUB_TOKEN,
// its directory is the one ghroute.DirFor picks for the repository, and it keeps neither the
// airlock's proxy, nor ALL_PROXY or all_proxy, nor a trust store, so the relay that carries its
// requests connects to GitHub directly and does not trust the airlock's CA. HTTP_PROXY and
// http_proxy, which name no airlock, are kept. The call's record names the repository, that
// directory's owner and the app GIT_AUTHOR_NAME names, as a read under no caller's token does. So
// it is for a placeholder in GITHUB_TOKEN alone, and for one in GH_TOKEN beside a token in
// GITHUB_TOKEN, since gh sends GH_TOKEN first. A caller's token that is no placeholder, in
// GH_TOKEN alone or beside a placeholder in GITHUB_TOKEN, keeps the caller's path: gh is handed
// the caller's variables and GH_CONFIG_DIR, and keeps the airlock's proxy and ALL_PROXY and no
// trust store, and the record names no repository, no owner and no app. The shared check's
// fork-parent lookup (answerParentLookup) runs its gh under the caller's placeholder in GH_TOKEN,
// with GH_CONFIG_DIR and the airlock's proxy.
func TestUnderTheAirlockTheGuardsVisibilityReadTakesTheRoutedDirectoryInPlaceOfACallersPlaceholder(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	routed := ghconfig.Dir(root, "sjawhar")
	repo := ghrepo.MustParse("sjawhar/legion-smoke")
	proxy := startCaptureProxy(t)
	airlockURL, err := url.Parse(proxy.url)
	if err != nil {
		t.Fatal(err)
	}
	airlockURL.User = url.UserPassword(cipheraddr.AirlockProxyUser, "fixture-password")
	airlock := airlockURL.String()
	const (
		placeholder = cipheraddr.PlaceholderPrefix + "callers-not-a-secret"
		callers     = "ghs_callers_not_a_secret"
		app         = "legion-tester"
	)
	stub := filepath.Join(t.TempDir(), "gh")
	record := filepath.Join(t.TempDir(), "env")
	if err := execfile.Write(stub, []byte("#!/bin/sh\nenv > "+shellprefix.Literal(record)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	base := []string{
		"PATH=/usr/bin:/bin", "HOME=/home/example", "LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root,
		"HTTPS_PROXY=" + airlock, "https_proxy=" + airlock, "ALL_PROXY=http://127.0.0.1:1", "all_proxy=http://127.0.0.1:2",
		"HTTP_PROXY=http://127.0.0.1:3", "http_proxy=http://127.0.0.1:4", "NO_PROXY=localhost,.internal", "no_proxy=localhost,.svc",
		"SSL_CERT_FILE=" + proxy.caFile, "CURL_CA_BUNDLE=" + proxy.caFile, "GIT_SSL_CAINFO=" + proxy.caFile,
		"GIT_AUTHOR_NAME=" + app + "[bot]",
	}
	always := map[string]string{
		"NO_PROXY": "localhost,.internal", "no_proxy": "localhost,.svc", "HTTP_PROXY": "http://127.0.0.1:3", "http_proxy": "http://127.0.0.1:4",
		"SSL_CERT_FILE": "unset", "CURL_CA_BUNDLE": "unset", "GIT_SSL_CAINFO": "unset",
	}
	pods := map[string]string{
		"GH_TOKEN": "unset", "GITHUB_TOKEN": "unset", ghRoutedDirVar: routed,
		"HTTPS_PROXY": "unset", "https_proxy": "unset", "ALL_PROXY": "unset", "all_proxy": "unset",
	}
	caller := func(ghToken, githubToken string) map[string]string {
		return map[string]string{
			"GH_TOKEN": ghToken, "GITHUB_TOKEN": githubToken, ghRoutedDirVar: defaultDir,
			"HTTPS_PROXY": airlock, "https_proxy": airlock, "ALL_PROXY": "http://127.0.0.1:1", "all_proxy": "http://127.0.0.1:2",
		}
	}
	for _, tc := range []struct {
		name  string
		extra []string
		// lookup is whether the row runs the shared check's fork-parent lookup rather than the
		// guard's visibility read; want what gh is handed; direct whether the read names its
		// repository and goes to GitHub with no proxy.
		lookup, direct bool
		want           map[string]string
	}{
		{name: "a placeholder in GH_TOKEN", extra: []string{"GH_TOKEN=" + placeholder}, want: pods, direct: true},
		{name: "a placeholder in GITHUB_TOKEN alone", extra: []string{"GITHUB_TOKEN=" + placeholder}, want: pods, direct: true},
		{name: "a placeholder in GH_TOKEN and a token in GITHUB_TOKEN", extra: []string{"GH_TOKEN=" + placeholder, "GITHUB_TOKEN=" + callers}, want: pods, direct: true},
		{name: "a token in GH_TOKEN that is no placeholder", extra: []string{"GH_TOKEN=" + callers}, want: caller(callers, "unset")},
		{name: "a token in GH_TOKEN and a placeholder in GITHUB_TOKEN", extra: []string{"GH_TOKEN=" + callers, "GITHUB_TOKEN=" + placeholder}, want: caller(callers, placeholder)},
		{name: "the shared check's fork-parent lookup under a placeholder in GH_TOKEN", extra: []string{"GH_TOKEN=" + placeholder}, lookup: true, want: caller(placeholder, "unset")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			environ := slices.Concat(base, tc.extra)
			call := ghCallForTest(t, clicmd.EnvironmentOf(environ))
			var handed map[string]string
			if tc.lookup {
				var stdout, stderr bytes.Buffer
				if code := answerParentLookup(context.Background(), time.Now(), environ, "/invented/wrapper/gh", leakguard.ParentLookupArgs(repo.String()), repo, &stdout, &stderr, call); code != 0 {
					t.Fatalf("answerParentLookup = exit %d, stderr %q; want exit 0", code, stderr.String())
				}
				printed, err := os.ReadFile(record)
				if err != nil {
					t.Fatal(err)
				}
				handed = clicmd.EnvironmentOf(strings.Split(strings.TrimSuffix(string(printed), "\n"), "\n"))
			} else {
				read, err := ghVisibilityReadChild(environ, "/invented/wrapper/gh", repo, call.relays)
				if err != nil {
					t.Fatalf("ghVisibilityReadChild refused the read: %v", err)
				}
				call.guardReads(repo, read.Env)
				handed = clicmd.EnvironmentOf(read.Env)
				wantRepository, wantOwner, wantApp := "", "", ""
				if tc.direct {
					wantRepository, wantOwner, wantApp = repo.String(), "sjawhar", app
				}
				if call.repository != wantRepository || call.owner != wantOwner || call.appSlug != wantApp {
					t.Errorf("the read's record names %q of %q and the app %q, want %q of %q and the app %q",
						call.repository, call.owner, call.appSlug, wantRepository, wantOwner, wantApp)
				}
			}
			for _, want := range []map[string]string{always, tc.want} {
				for name, want := range want {
					if got := valueOr(handed, name); got != want {
						t.Errorf("gh was handed %s=%q, want %q", name, got, want)
					}
				}
			}
			if len(call.relays.children) != 1 {
				t.Fatalf("the read made %d relays, want one", len(call.relays.children))
			}
			transport := call.relays.children[0].transport
			request, err := http.NewRequest(http.MethodGet, "https://api.github.com/repos/"+repo.String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			switch through, err := transport.Proxy(request); {
			case err != nil:
				t.Fatalf("the relay's proxy for GitHub: %v", err)
			case tc.direct && through != nil:
				t.Errorf("the relay reaches GitHub through %s, want no proxy", through.Redacted())
			case !tc.direct && (through == nil || through.User.Username() != cipheraddr.AirlockProxyUser):
				t.Errorf("the relay reaches GitHub through %v, want the airlock's proxy", through)
			}
			data, err := os.ReadFile(proxy.caFile)
			if err != nil {
				t.Fatal(err)
			}
			block, _ := pem.Decode(data)
			if block == nil {
				t.Fatal("the airlock's bundle holds no certificate")
			}
			authority, err := x509.ParseCertificate(block.Bytes)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := authority.Verify(x509.VerifyOptions{Roots: transport.TLSClientConfig.RootCAs}); err == nil {
				t.Error("the relay trusts the airlock's CA")
			}
		})
	}
}

// ghDirHolding is a gh directory of the test's own whose hosts.yml holds token, as the daemon
// writes one (ghconfig.Write).
func ghDirHolding(t *testing.T, token string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "acme")
	if _, err := ghconfig.Write(dir, ghconfig.Render(token, "implement", time.Now().Add(time.Hour)), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// valueOr is env's value of name, or `unset` where env holds no entry of that name.
func valueOr(env map[string]string, name string) string {
	if value, ok := env[name]; ok {
		return value
	}
	return "unset"
}
