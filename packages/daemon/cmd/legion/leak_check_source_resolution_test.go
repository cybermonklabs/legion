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

// sourceCommits are the commits of one row's repository: three commits on main, and a commit
// with the third's tree whose parent is the first, which a row can make the third's replacement.
type sourceCommits struct{ first, second, third, replacement string }

// A push over smart HTTP names its source a second time after the pre-push hook returns: git's
// remote helper hands send-pack the source the hook was given, and send-pack matches that name
// against the local refs before it reads it as an object name, as git's push did for the hook.
// `legion leak-check pre-push` reads each source the same way once more, after every check and
// after the trusted destination's push step, and refuses one that names another object then:
// the refusal names the source's object when checked and now, says nothing was sent and to push
// again, and the remote receives nothing. A source that names what it named when checked goes
// out as checked. Each row pushes its source to refs/heads/result while a check, or the push
// step of a trusted destination, holds the push, and changes the repository in that time.
func TestPrePushResolvesTheSourceAfterEveryCheck(t *testing.T) {
	t.Parallel()
	head := func(sourceCommits) string { return "HEAD" }
	for _, tc := range []struct {
		name string
		// source is the push's source.
		source func(c sourceCommits) string
		// before changes the repository before the push, and during while the push is held;
		// during answers the object the source names after it, and "" where the source names
		// what it named when checked.
		before func(git fixturegit.Runner, repo string, c sourceCommits)
		during func(git fixturegit.Runner, repo string, c sourceCommits) (now string)
		// trusted lists the destination, so the push step holds the push after a check that
		// passes at once.
		trusted bool
	}{
		{name: "an unchanged source", source: head},
		{
			name: "a commit made during the check", source: head,
			during: func(git fixturegit.Runner, repo string, _ sourceCommits) string {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "during the check")
				return git.Run(repo, "git", "rev-parse", "HEAD")
			},
		},
		{
			name: "an unchanged replacement", source: func(sourceCommits) string { return "HEAD~1" },
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "replace", c.third, c.replacement)
			},
		},
		{
			name: "a replacement created during the check", source: func(sourceCommits) string { return "HEAD~1" },
			during: func(git fixturegit.Runner, repo string, c sourceCommits) string {
				git.Run(repo, "git", "replace", c.third, c.replacement)
				return c.first
			},
		},
		{
			name: "a 12-digit object name gains a branch", source: func(c sourceCommits) string { return c.second[:12] },
			during: func(git fixturegit.Runner, repo string, c sourceCommits) string {
				git.Run(repo, "git", "update-ref", "refs/heads/"+c.second[:12], c.third)
				return c.third
			},
		},
		{
			name: "a full object name gains a branch", source: func(c sourceCommits) string { return c.second },
			during: func(git fixturegit.Runner, repo string, c sourceCommits) string {
				git.Run(repo, "git", "update-ref", "refs/heads/"+c.second, c.third)
				return c.third
			},
		},
		{
			// git's push lists no ref one level under refs/, so it reads a full object name as the
			// object with refs/<name> there, and only warns that the name is ambiguous.
			name:   "a full object name beside a refs/<name> ref, which git's push does not match",
			source: func(c sourceCommits) string { return c.second },
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "update-ref", "refs/"+c.second, c.third)
			},
		},
		{
			name: "HEAD gains a branch named HEAD", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) string {
				git.Run(repo, "git", "update-ref", "refs/heads/HEAD", c.first)
				return c.first
			},
		},
		{
			name: "HEAD gains a tag named HEAD", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) string {
				git.Run(repo, "git", "update-ref", "refs/tags/HEAD", c.first)
				return c.first
			},
		},
		{
			name: "ORIG_HEAD gains a branch named ORIG_HEAD", source: func(sourceCommits) string { return "ORIG_HEAD" },
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "update-ref", "ORIG_HEAD", c.second)
			},
			during: func(git fixturegit.Runner, repo string, c sourceCommits) string {
				git.Run(repo, "git", "update-ref", "refs/heads/ORIG_HEAD", c.first)
				return c.first
			},
		},
		{
			name: "a commit made during the trusted push step", source: head, trusted: true,
			during: func(git fixturegit.Runner, repo string, _ sourceCommits) string {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "during the step")
				return git.Run(repo, "git", "rev-parse", "HEAD")
			},
		},
		{name: "an unchanged source passes the trusted push step", source: head, trusted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			git := fixturegit.Isolated(t, t.TempDir())
			remote := filepath.Join(root, "remote.git")
			git.Run(root, fixturegit.InitBare(remote, "main")...)
			git.Run(remote, "git", "config", "http.receivepack", "true")
			git.Run(repo, fixturegit.InitWorkTree("", "main")...)
			var c sourceCommits
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "first")
			c.first = git.Run(repo, "git", "rev-parse", "HEAD")
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "second")
			c.second = git.Run(repo, "git", "rev-parse", "HEAD")
			git.Run(repo, "git", "commit", "--allow-empty", "-qm", "third")
			c.third = git.Run(repo, "git", "rev-parse", "HEAD")
			c.replacement = git.Run(repo, "git", "commit-tree", git.Run(repo, "git", "rev-parse", "HEAD^{tree}"), "-p", c.first, "-m", "replacement")
			if tc.before != nil {
				tc.before(git, repo, c)
			}
			source := tc.source(c)
			// A full object name beside refs/<name> would draw git's ambiguity warning into the answer.
			checked := git.Run(repo, "git", "-c", "core.warnAmbiguousRefs=false", "rev-parse", "--verify", source)
			backend := filepath.Join(git.Run(repo, "git", "--exec-path"), "git-http-backend")
			server := httptest.NewServer(&cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
			defer server.Close()
			url := server.URL + "/remote.git"
			git.Run(repo, "git", "remote", "add", "origin", url)
			marker, release := filepath.Join(root, "holding"), filepath.Join(root, "release")
			holds := "cat > " + shellprefix.Literal(marker+".tmp") + "\nmv " + shellprefix.Literal(marker+".tmp") + " " + shellprefix.Literal(marker) + "\nwhile [ ! -f " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\n"
			check := leakguardtest.Write(t, t.TempDir(), holds)
			binary := buildLegion(t)
			if tc.trusted {
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				step, list := filepath.Join(root, "step"), filepath.Join(root, "trusted")
				if err := execfile.Write(step, []byte("#!/bin/sh\n"+holds), 0o700); err != nil {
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
					t.Fatalf("the push ended before it was held: %v: %s", err, output.String())
				case <-ctx.Done():
					t.Fatalf("the push was not held: %v", ctx.Err())
				case <-time.After(20 * time.Millisecond):
				}
			}
			line, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			if fields := strings.Fields(string(line)); len(fields) != 4 || fields[1] != checked {
				t.Fatalf("the push was held at %q, want object %s", line, checked)
			}
			now := ""
			if tc.during != nil {
				now = tc.during(git, repo, c)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err = <-done
			if now == "" {
				if err != nil {
					t.Fatalf("a source that names what was checked: push %v: %s", err, output.String())
				}
				if got := git.Run(remote, "git", "rev-parse", "refs/heads/result"); got != checked {
					t.Errorf("the remote received %s, want the checked %s", got, checked)
				}
				return
			}
			if err == nil {
				t.Errorf("a source that moved to %s: the push succeeded: %s", now, output.String())
			}
			for _, word := range []string{source + " was " + checked + " and now names " + now, "nothing was sent", "push again"} {
				if !strings.Contains(output.String(), word) {
					t.Errorf("the push printed %q, which lacks %q", output.String(), word)
				}
			}
			if got, err := git.Try(remote, "git", "rev-parse", "--verify", "refs/heads/result"); err == nil {
				t.Errorf("the remote received %s, want no ref", got)
			}
		})
	}
}
