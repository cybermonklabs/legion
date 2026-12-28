package fixturegit

import (
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type GitHost struct {
	Host string
	Root string
	Env  []string

	git string
}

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

func (h *GitHost) URL(path string) string {
	return "https://" + h.Host + "/" + filepath.ToSlash(path)
}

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
