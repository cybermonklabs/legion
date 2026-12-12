package main

import (
	"bytes"
	"context"
	"fmt"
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

func TestPrePushOverHTTPRefMovedDuringCheck(t *testing.T) {
	t.Parallel()
	binary := buildLegion(t)
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("moved=%t", moved), func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			git := fixturegit.Isolated(t, t.TempDir())
			remote := filepath.Join(root, "remote.git")
			git.Run(root, fixturegit.InitBare(remote, "main")...)
			git.Run(remote, "git", "config", "http.receivepack", "true")
			git.Run(repo, fixturegit.InitWorkTree("", "main")...)
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "checked")
			checked := git.Run(repo, "git", "rev-parse", "HEAD")
			backend := filepath.Join(git.Run(repo, "git", "--exec-path"), "git-http-backend")
			server := httptest.NewServer(&cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
			defer server.Close()
			git.Run(repo, "git", "remote", "add", "origin", server.URL+"/remote.git")
			marker, release := filepath.Join(root, "checking"), filepath.Join(root, "release")
			check := leakguardtest.Write(t, t.TempDir(), "cat > "+shellprefix.Literal(marker+".tmp")+"\nmv "+shellprefix.Literal(marker+".tmp")+" "+shellprefix.Literal(marker)+"\nwhile [ ! -f "+shellprefix.Literal(release)+" ]; do sleep 0.05; done\n")
			hook := filepath.Join(repo, ".git", "hooks", "pre-push")
			if err := execfile.Write(hook, []byte("#!/bin/sh\nexec "+shellprefix.Literal(binary)+" leak-check pre-push \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, "git", "push", "origin", "HEAD:refs/heads/main")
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
					t.Fatalf("push ended before check: %v: %s", err, output.String())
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
			if len(fields) != 4 || (fields[0] != "HEAD" && fields[0] != "refs/heads/main") || fields[1] != checked {
				t.Fatalf("hook checked %q, want HEAD or refs/heads/main at %s", line, checked)
			}
			later := checked
			if moved {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "later")
				later = git.Run(repo, "git", "rev-parse", "HEAD")
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if moved {
				if err == nil {
					t.Errorf("moved push succeeded: %s", output.String())
				}
				for _, word := range []string{checked, later, "nothing was sent", "push again"} {
					if !strings.Contains(output.String(), word) {
						t.Errorf("push output %q lacks %q", output.String(), word)
					}
				}
				out, err := git.Try(remote, "git", "rev-parse", "--verify", "refs/heads/main")
				if err == nil {
					t.Errorf("remote received %s; want no ref", out)
				}
			} else {
				if err != nil {
					t.Fatalf("unmoved push: %v: %s", err, output.String())
				}
				if got := git.Run(remote, "git", "rev-parse", "refs/heads/main"); got != checked {
					t.Errorf("remote received %s, want %s", got, checked)
				}
			}
		})
	}
}
