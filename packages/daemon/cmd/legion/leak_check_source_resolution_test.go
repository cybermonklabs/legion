package main

import (
	"bytes"
	"context"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

func TestPrePushResolvesTheSourceAfterEveryCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                                 string
		source                                               string
		trusted, replaceBefore, replaceDuring, hexRef, moved bool
	}{
		{name: "an unchanged replacement", source: "HEAD~1", replaceBefore: true},
		{name: "a replacement created during the check", source: "HEAD~1", replaceDuring: true, moved: true},
		{name: "a 12-digit object name gains a ref", source: "short", hexRef: true, moved: true},
		{name: "a full object name gains a ref", source: "full", hexRef: true, moved: true},
		{name: "a ref moves during the trusted push step", source: "HEAD", trusted: true, moved: true},
		{name: "an unchanged ref passes the trusted push step", source: "HEAD", trusted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			git := fixturegit.Isolated(t, t.TempDir())
			remote := filepath.Join(root, "remote.git")
			git.Run(root, fixturegit.InitBare(remote, "main")...)
			git.Run(remote, "git", "config", "http.receivepack", "true")
			git.Run(repo, fixturegit.InitWorkTree("", "main")...)
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "first")
			first := git.Run(repo, "git", "rev-parse", "HEAD")
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "second")
			second := git.Run(repo, "git", "rev-parse", "HEAD")
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "third")
			third := git.Run(repo, "git", "rev-parse", "HEAD")
			tree := git.Run(repo, "git", "rev-parse", "HEAD^{tree}")
			replacement := git.Run(repo, "git", "commit-tree", tree, "-p", first, "-m", "replacement")
			if tc.replaceBefore {
				git.Run(repo, "git", "replace", third, replacement)
			}
			source := tc.source
			if source == "short" {
				source = second[:12]
			}
			if source == "full" {
				source = second
			}
			checked := git.Run(repo, "git", "rev-parse", "--verify", source)
			backend := filepath.Join(git.Run(repo, "git", "--exec-path"), "git-http-backend")
			server := httptest.NewServer(&cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
			defer server.Close()
			url := server.URL + "/remote.git"
			git.Run(repo, "git", "remote", "add", "origin", url)
			marker, release := filepath.Join(root, "checking"), filepath.Join(root, "release")
			waitScript := "cat > " + shellprefix.Literal(marker+".tmp") + "\nmv " + shellprefix.Literal(marker+".tmp") + " " + shellprefix.Literal(marker) + "\nwhile [ ! -f " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\n"
			check := leakguardtest.Write(t, t.TempDir(), waitScript)
			binary := buildLegion(t)
			if tc.trusted {
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				step, list := filepath.Join(root, "step"), filepath.Join(root, "trusted")
				if err := execfile.Write(step, []byte("#!/bin/sh\n"+waitScript), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(list, []byte(url+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				binary = prepushLegion(t, step, list)
			}
			if err := execfile.Write(filepath.Join(repo, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(binary)+" leak-check pre-push \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "git", "push", "origin", source+":refs/heads/result")
			cmd.Dir = repo
			cmd.Env = append(git.Env, "GIT_ALLOW_PROTOCOL=http:file", leakguard.CheckVar+"="+check)
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.WriteFile(release, nil, 0o600) }()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			for {
				if _, err := os.Stat(marker); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("push ended before the check: %v: %s", err, output.String())
				case <-ctx.Done():
					t.Fatalf("check did not start: %v", ctx.Err())
				case <-time.After(20 * time.Millisecond):
				}
			}
			line, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			fields := strings.Fields(string(line))
			if len(fields) != 4 || fields[1] != checked {
				t.Fatalf("check received %q, want object %s", line, checked)
			}
			if tc.replaceDuring {
				git.Run(repo, "git", "replace", third, replacement)
			}
			if tc.hexRef {
				git.Run(repo, "git", "update-ref", "refs/heads/"+source, third)
			}
			if tc.trusted && tc.moved {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "during step")
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if tc.moved {
				if err == nil || !strings.Contains(output.String(), "nothing was sent") {
					t.Errorf("moved source: push error %v, output %q; want refusal", err, output.String())
				}
				out, err := git.Try(remote, "git", "rev-parse", "--verify", "refs/heads/result")
				if err == nil {
					t.Errorf("remote received %s, want no ref", out)
				}
			} else {
				if err != nil {
					t.Fatalf("unchanged source: %v: %s", err, output.String())
				}
				if got := git.Run(remote, "git", "rev-parse", "refs/heads/result"); got != checked {
					t.Errorf("remote got %s, want %s", got, checked)
				}
			}
		})
	}
}
