package workspace

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// The base URL is held to https with a host and nothing that would ride every clone's
// configuration or split git's `-c` key, and a bundle with no base is refused, wherever the origin
// is read from the environment (workspace-init, the repository cache, a role's leak guard).
func TestAGitOriginIsAnHTTPSBaseAndItsBundleNeedsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base, ca string
		want           GitOrigin
		refused        bool
	}{
		{name: "neither is GitHub"},
		{name: "a base", base: "https://git.example.test/mirror/", want: GitOrigin{Base: "https://git.example.test/mirror"}},
		{name: "a base with a port and its bundle", base: "https://git.example.test:8443", ca: "/run/ca.pem",
			want: GitOrigin{Base: "https://git.example.test:8443", CAFile: "/run/ca.pem"}},
		{name: "a bundle with no base", ca: "/run/ca.pem", refused: true},
		{name: "http", base: "http://git.example.test", refused: true},
		{name: "ssh", base: "ssh://git.example.test", refused: true},
		{name: "no host", base: "https:///acme", refused: true},
		{name: "user information", base: "https://x-access-token:secret@git.example.test", refused: true},
		{name: "an @ after the host", base: "https://to/ken@git.example.test", refused: true},
		{name: "a query", base: "https://git.example.test/?token=secret", refused: true},
		{name: "a fragment", base: "https://git.example.test/#x", refused: true},
		{name: "an equals sign", base: "https://git.example.test/a=b", refused: true},
		{name: "not a URL", base: "git.example.test", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := map[string]string{}
			if tc.base != "" {
				env[GitBaseURLVariable] = tc.base
			}
			if tc.ca != "" {
				env[GitOriginCAFileVariable] = tc.ca
			}
			got, err := GitOriginFrom(func(name string) (string, bool) { value, ok := env[name]; return value, ok })
			if tc.refused {
				if err == nil {
					t.Fatalf("GitOriginFrom(%q, %q) = %+v, want it refused", tc.base, tc.ca, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("GitOriginFrom(%q, %q) = %+v, %v; want %+v", tc.base, tc.ca, got, err, tc.want)
			}
		})
	}
}

// With no origin set, nothing changes: the URL is GitHub's, the environment of a git that reaches
// it is the very slice it was, no CA pair exists to pass, and a clone that was never set for a base
// is configured with no command at all.
func TestTheZeroOriginIsGitHubAndChangesNothing(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	var zero GitOrigin
	if got := zero.URL(repo); got != GitHubURL(repo) {
		t.Errorf("the zero origin's URL of %s = %q, want GitHub's %q", repo, got, GitHubURL(repo))
	}
	env := []string{"GIT_ASKPASS=", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=credential.helper", "GIT_CONFIG_VALUE_0=",
		"GIT_CONFIG_KEY_1=credential.https://github.com.helper", "GIT_CONFIG_VALUE_1=!helper"}
	if got := zero.trust(env); !slices.Equal(got, env) || &got[0] != &env[0] {
		t.Errorf("the zero origin's environment = %q, want the same slice %q", got, env)
	}
	if pair, ok := zero.CAPair(); ok {
		t.Errorf("the zero origin names the CA pair %q", pair)
	}
	if pair, ok := (GitOrigin{Base: "https://git.example.test"}).CAPair(); ok {
		t.Errorf("a base with no bundle names the CA pair %q", pair)
	}
	clone := t.TempDir()
	if err := os.Mkdir(filepath.Join(clone, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := configureOrigin(context.Background(), refusingRunner{t}, clone, repo, zero); err != nil {
		t.Fatalf("configure a clone that was never set for a base under the zero origin: %v", err)
	}
	if entries, err := os.ReadDir(filepath.Join(clone, ".git")); err != nil || len(entries) != 0 {
		t.Errorf("the clone's git directory holds %v (%v) after the zero origin's configuration, want nothing written", entries, err)
	}
}

// refusingRunner fails the test at any command: a caller that must run none.
type refusingRunner struct{ t *testing.T }

func (refusingRunner) Timeout() time.Duration { return testTimeout }

func (r refusingRunner) Run(_ context.Context, command Command) (Result, error) {
	r.t.Errorf("ran %q, where no command was to run", command.Argv)
	return Result{}, nil
}

// A clone set for the selected origin fetches from it and pushes to it over https by its own
// configuration, trusting the configured bundle. The same bundle reaches no URL outside the base:
// not the same server under another host name (localhost for 127.0.0.1, the one certificate valid
// for both), and not another server on another port, each signed by that bundle's authority. Each
// is refused for its certificate, and each, once selected, is fetched under the same bundle, so
// what refused it was the base's scope and not its server or its name. Each change of the
// selection removes the earlier base's key and copy, and only them: a CA another setting names for
// another host and the clone's credential helper stay, and the earlier base is refused in turn.
func TestAClonesOriginTrustsItsBundleForTheBaseAlone(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	authority := newOriginAuthority(t)
	bare := localBareRemote(t)
	runSetup(t, bare, "git", "--git-dir="+bare, "config", "http.receivepack", "true")
	selected := serveOrigin(t, authority, bare, repo)
	otherHost := atLocalhost(t, selected)
	otherPort := serveOrigin(t, authority, bare, repo)

	clone := filepath.Join(t.TempDir(), "clone")
	runSetup(t, filepath.Dir(clone), "git", "clone", "--quiet", bare, clone)
	git := fixturegit.Runner{TB: t, Env: setupEnvironment()}.With(
		"GIT_ALLOW_PROTOCOL=file:https", "HTTPS_PROXY=", "https_proxy=", "NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost")
	git.Run(clone, "git", "config", "credential.helper", "keep-me")
	git.Run(clone, "git", "config", "http.https://unrelated.example.test/.sslCAInfo", "/etc/unrelated-ca.pem")

	run := NewRunnerIn(procgroup.NoReaper, merge(os.Environ(), testIdentity), testTimeout, testTools(t))
	origin := GitOrigin{Base: selected, CAFile: authority.file}
	if err := configureOrigin(context.Background(), run, clone, repo, origin); err != nil {
		t.Fatalf("configure the clone for %s: %v", selected, err)
	}
	if got := git.Run(clone, "git", "config", "remote.origin.url"); got != origin.URL(repo) {
		t.Fatalf("the clone's origin is %q, want %q", got, origin.URL(repo))
	}
	if out, err := git.Try(clone, "git", "fetch", "origin"); err != nil {
		t.Fatalf("a fetch from the selected origin under the clone's own configuration: %v\n%s", err, out)
	}
	if out, err := git.Try(clone, "git", "push", "origin", "HEAD:refs/heads/pushed"); err != nil {
		t.Fatalf("a push to the selected origin under the clone's own configuration: %v\n%s", err, out)
	}
	if head := git.Run(bare, "git", "--git-dir="+bare, "rev-parse", "refs/heads/pushed"); head != git.Run(clone, "git", "rev-parse", "HEAD") {
		t.Fatalf("the origin's pushed branch is at %s, want the clone's HEAD", head)
	}
	refusedOutside := func(base, outside string) {
		t.Helper()
		out, err := git.Try(clone, "git", "ls-remote", outside+"/"+repo.String())
		if err == nil || !strings.Contains(strings.ToLower(out), "certificate") {
			t.Fatalf("under the base %s, a read of %s, whose certificate the same authority signed = %v\n%s\nwant a refusal of its certificate: the bundle is trusted for %s alone", base, outside, err, out, base)
		}
	}
	refusedOutside(selected, otherHost)
	refusedOutside(selected, otherPort)

	// The operator selects the other host, then the other port: each is fetched under the same
	// bundle, and the base selected before it loses its key and is refused in turn.
	previous := selected
	for _, next := range []string{otherHost, otherPort} {
		if err := configureOrigin(context.Background(), run, clone, repo, GitOrigin{Base: next, CAFile: authority.file}); err != nil {
			t.Fatalf("configure the clone for %s: %v", next, err)
		}
		if got, _ := git.Try(clone, "git", "config", "--get-urlmatch", "http.sslCAInfo", previous+"/"+repo.String()); strings.TrimSpace(got) != "" {
			t.Errorf("after the move to %s the clone still names %q for %s", next, got, previous)
		}
		if out, err := git.Try(clone, "git", "fetch", "origin"); err != nil {
			t.Fatalf("a fetch from the newly selected origin %s under the same bundle: %v\n%s", next, err, out)
		}
		refusedOutside(next, previous)
		previous = next
	}

	// The operator removes the setting: the clone points at GitHub again and trusts nothing of it.
	if err := configureOrigin(context.Background(), run, clone, repo, GitOrigin{}); err != nil {
		t.Fatalf("configure the clone for GitHub: %v", err)
	}
	if got := git.Run(clone, "git", "config", "remote.origin.url"); got != GitHubURL(repo) {
		t.Errorf("with the setting gone the clone's origin is %q, want GitHub's %q", got, GitHubURL(repo))
	}
	if got, _ := git.Try(clone, "git", "config", "--get-urlmatch", "http.sslCAInfo", otherPort+"/"+repo.String()); strings.TrimSpace(got) != "" {
		t.Errorf("with the setting gone the clone still names %q for %s", got, otherPort)
	}
	if kept, ok := keptOriginCA(clone); ok {
		t.Errorf("with the setting gone the clone still keeps %s", kept)
	}
	if got := git.Run(clone, "git", "config", "credential.helper"); got != "keep-me" {
		t.Errorf("the clone's credential.helper is %q, want the unrelated setting kept", got)
	}
	if got := git.Run(clone, "git", "config", "http.https://unrelated.example.test/.sslCAInfo"); got != "/etc/unrelated-ca.pem" {
		t.Errorf("another host's CA setting is %q, want it kept", got)
	}
	if err := configureOrigin(context.Background(), refusingRunner{t}, clone, repo, GitOrigin{}); err != nil {
		t.Fatalf("configure the clone for GitHub again: %v", err)
	}
}

// originAuthority is a certificate authority of the test's own, its certificate's PEM in file.
type originAuthority struct {
	certificate *x509.Certificate
	key         *ecdsa.PrivateKey
	file        string
}

func newOriginAuthority(t *testing.T) originAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "origin test authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return originAuthority{certificate: certificate, key: key, file: file}
}

// serveOrigin serves bare as repo under a real git http-backend over https at a loopback address
// of its own, its certificate for 127.0.0.1 and for localhost signed by authority, and returns the
// base URL at 127.0.0.1.
func serveOrigin(t *testing.T, authority originAuthority, bare string, repo ghrepo.Repository) string {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("the origin runs a real git http-backend: %v", err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, repo.Owner()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bare, filepath.Join(root, repo.Owner(), repo.Name())); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(&cgi.Handler{Path: git, Root: "/git", Args: []string{"http-backend"},
		Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, DNSNames: []string{"localhost"}, NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		authority.certificate, &key.PublicKey, authority.key)
	if err != nil {
		t.Fatal(err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{leaf}, PrivateKey: key}}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return "https://" + server.Listener.Addr().String() + "/git"
}

// atLocalhost is base, a URL serveOrigin returned, with its host 127.0.0.1 named localhost: the
// same server, port and path, which its certificate is valid for under either name.
func atLocalhost(t *testing.T, base string) string {
	t.Helper()
	rest, found := strings.CutPrefix(base, "https://127.0.0.1:")
	if !found {
		t.Fatalf("the origin's base %s is not at 127.0.0.1", base)
	}
	return "https://localhost:" + rest
}
