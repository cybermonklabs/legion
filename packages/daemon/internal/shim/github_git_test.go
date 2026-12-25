package shim

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestStockGhCloneUsesIndependentGitCredential(t *testing.T) {
	t.Parallel()
	gh := testbin.GH(t)
	legion := os.Getenv("LEGION_TEST_GIT_CREDENTIAL_CLI")
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		var err error
		legion, err = testbuild.Runfile(root, legion)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !filepath.IsAbs(legion) {
		t.Fatal("LEGION_TEST_GIT_CREDENTIAL_CLI must name the Legion executable")
	}
	home, bin, bundle := t.TempDir(), t.TempDir(), t.TempDir()
	const gitToken = "!"
	owner := filepath.Join(bundle, "acme")
	if err := os.Mkdir(owner, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(owner, "hosts.yml"), []byte(ghconfig.Hosts(gitToken)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(legion, filepath.Join(bin, "legion")); err != nil {
		t.Fatal(err)
	}

	const gitSeam = `#!/bin/sh
set -eu
clone() {
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -c) pair=$2; shift 2; set -- "$@" -c "$pair" ;;
            clone)
                [ "$2" = https://github.com/acme/private.git ] || exit 96
                shift 2
                printf 'url=https://github.com/acme/private.git\n\n' | "$FIXTURE_REAL_GIT" "$@" credential fill
                return ;;
            *) exit 97 ;;
        esac
    done
}
clone "$@"
`
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(gitSeam), 0o700); err != nil {
		t.Fatal(err)
	}
	trusted := []string{
		"HOME=" + home, "PATH=" + bin + ":/usr/bin:/bin", "LEGION_ROLE=implementer", "LEGION_GH_PATH=" + gh,
		"LEGION_GH_OWNERS_DIR=" + bundle, shimwire.GitCredentialConfigDir + "=" + owner,
		"GH_NO_UPDATE_NOTIFIER=1", "FIXTURE_REAL_GIT=" + fixturegit.CompiledGit(t),
		"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=fixture.keep", "GIT_CONFIG_VALUE_0=original",
		"HTTP_PROXY=http://127.0.0.1:1", "HTTPS_PROXY=http://127.0.0.1:1",
	}
	var g gitHubSession
	t.Cleanup(g.close)
	if err := g.prepare(trusted); err != nil {
		t.Fatal(err)
	}
	env := g.environment(trusted, trusted)
	var graphql, rest atomic.Int32
	ln, err := net.Listen("unix", filepath.Join(g.dir, "relay", "github.sock"))
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{ReadHeaderTimeout: testwait.DefaultSpan, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, credential, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if r.Host != "api.github.com" || credential != "github-session-unavailable" {
			t.Error("gh API did not use the relay's sentinel for api.github.com")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var req struct {
				Variables map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Variables["owner"] != "acme" || req.Variables["name"] != "private" {
				t.Error("unexpected repository lookup at the relay")
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			graphql.Add(1)
			_, _ = io.WriteString(w, `{"data":{"repository":{"id":"fixture","name":"private","owner":{"login":"acme"},"viewerPermission":"READ","defaultBranchRef":{"name":"main"},"parent":null}}}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/private":
			rest.Add(1)
			_, _ = io.WriteString(w, `{"full_name":"acme/private"}`)
		default:
			t.Errorf("unexpected relay request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = server.Close()
		<-served
	})
	run := func(path string, args ...string) (string, error) {
		ctx := testwait.Context(t)
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Dir, cmd.Env = home, env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	pathGh := filepath.Join(g.dir, "bin", "gh")
	out, err := run(pathGh, "repo", "clone", "acme/private", "--no-upstream")
	if graphql.Load() != 1 {
		t.Fatalf("stock gh repository lookup did not reach the offline relay exactly once: %v\n%s", err, out)
	}
	var password string
	var fields int
	for line := range strings.Lines(out) {
		name, value, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "=")
		if ok && name == "password" {
			password = value
			fields++
		}
	}
	if err != nil || fields != 1 || password != gitToken {
		t.Fatalf("Git subprocess did not get exactly the independent test credential: %v", err)
	}
	if got, err := run(fixturegit.CompiledGit(t), "config", "--get", "fixture.keep"); err != nil || got != "original\n" {
		t.Errorf("ordinary Git lost its existing configuration: %q, %v", got, err)
	}
	if got, err := run(pathGh, "api", "repos/acme/private", "--jq", ".full_name"); err != nil || got != "acme/private\n" || rest.Load() != 1 {
		t.Fatalf("ordinary gh api did not use the relay: %q, %v", got, err)
	}
	for _, args := range [][]string{{"run", "watch", "42", "-R", "acme/private"}, {"pr", "checks", "1", "-R", "acme/private", "--watch"}} {
		got, err := run(pathGh, args...)
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(got, "so it sends nothing") || !strings.Contains(got, "notifications.github.") {
			t.Errorf("the session's gh %q = %q, %v; want exit 2 and the watch refusal that names the Envoy topic", args, got, err)
		}
	}
	if rest.Load() != 1 || graphql.Load() != 1 {
		t.Fatalf("a refused watch reached the relay (REST=%d, GraphQL=%d)", rest.Load(), graphql.Load())
	}
	adapter := shimwire.EnvValue(env, "GH_PATH")
	if !filepath.IsAbs(adapter) || filepath.Dir(adapter) != g.dir {
		t.Fatal("GH_PATH does not name a separate credential-only executable")
	}
	for _, args := range [][]string{{"api", "repos/acme/private"}, {"auth", "token"}, {"auth", "git-credential"}, {"auth", "git-credential", "get", "extra"}, {"auth", "git-credential", "api"}} {
		got, err := run(adapter, args...)
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || got != "" {
			t.Errorf("credential adapter did not reject non-helper arguments %q without output: %v", args, err)
		}
	}
	if rest.Load() != 1 || graphql.Load() != 1 {
		t.Fatalf("credential adapter sent an API request (REST=%d, GraphQL=%d)", rest.Load(), graphql.Load())
	}
}
