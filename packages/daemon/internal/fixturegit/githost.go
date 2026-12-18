package fixturegit

import (
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// GitHost is a real git http-backend that git reaches as https://<Host>/<path> for each bare
// repository under Root, as it reaches GitHubStandIn as github.com: through a CONNECT proxy
// https_proxy names, with a certificate for Host that GIT_SSL_CAINFO trusts, both supplied only to
// a command given Env. It asks no credential and takes a push: http-backend serves receive-pack
// to a request whose web server says a user made it (REMOTE_USER), as GitHub's serves one an
// authenticated user makes. It is a destination a push reaches at a host of the test's naming, a
// look-alike of github.com or another owner's repository on it, where GitHubStandIn serves one
// repository of github.com that each transfer presents a credential for. It stops when the test
// ends.
type GitHost struct {
	// Host is the name the certificate is for, which a URL of the host names.
	Host string
	// Root is the directory whose bare repositories the host serves, each at its path under Root.
	Root string
	// Env is what a git's environment needs to reach the host as Host: its CA as GIT_SSL_CAINFO,
	// and the proxy as https_proxy, with no host left out of it.
	Env []string

	git string
}

// ServeGitHost starts a GitHost of git, the real git's path, which runs its http-backend, serving
// a new directory of the test's own as host.
func ServeGitHost(tb testing.TB, git, host string) *GitHost {
	tb.Helper()
	h := &GitHost{Host: host, Root: filepath.Join(tb.TempDir(), "served"), git: git}
	if err := os.Mkdir(h.Root, 0o700); err != nil {
		tb.Fatal(err)
	}
	backend := &cgi.Handler{Path: git, Args: []string{"http-backend"}, Env: []string{
		"GIT_PROJECT_ROOT=" + h.Root, "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=git",
	}}
	h.Env = startBehindProxy(tb, httptest.NewUnstartedServer(backend), host)
	return h
}

// URL is the host's URL of the repository at path, which is relative to Root.
func (h *GitHost) URL(path string) string {
	return "https://" + h.Host + "/" + filepath.ToSlash(path)
}

// Bare makes an empty bare repository at name under Root, whose HEAD names branch (InitBare), with
// the fixture's runner, and answers its path and its URL.
func (h *GitHost) Bare(run Runner, name, branch string) (path, url string) {
	run.TB.Helper()
	path = filepath.Join(h.Root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		run.TB.Fatal(err)
	}
	argv := InitBare(path, branch)
	run.Run(h.Root, append([]string{h.git}, argv[1:]...)...)
	return path, h.URL(name)
}
