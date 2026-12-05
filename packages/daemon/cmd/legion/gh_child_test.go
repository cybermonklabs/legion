package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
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
