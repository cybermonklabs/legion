package main

import (
	"bytes"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type sourceCommits struct{ first, second, third, replacement string }

type sourceOutcome struct {
	kind sourceOutcomeKind
	now  string
}

type sourceOutcomeKind int

const (
	sourceClears sourceOutcomeKind = iota
	sourceMoves
	sourceAmbiguous
)

func TestPrePushResolvesTheSourceAfterEveryCheck(t *testing.T) {
	t.Parallel()
	head := func(sourceCommits) string { return "HEAD" }
	for _, tc := range []struct {
		name    string
		source  func(c sourceCommits) string
		before  func(git fixturegit.Runner, repo string, c sourceCommits)
		during  func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome
		trusted bool
	}{
		{name: "an unchanged source", source: head},
		{
			name: "a commit made during the check", source: head,
			during: func(git fixturegit.Runner, repo string, _ sourceCommits) sourceOutcome {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "during the check")
				return sourceOutcome{kind: sourceMoves, now: git.Run(repo, "git", "rev-parse", "HEAD")}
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
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "replace", c.third, c.replacement)
				return sourceOutcome{kind: sourceMoves, now: c.first}
			},
		},
		{
			name: "a 12-digit object name gains a branch", source: func(c sourceCommits) string { return c.second[:12] },
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/heads/"+c.second[:12], c.third)
				return sourceOutcome{kind: sourceMoves, now: c.third}
			},
		},
		{
			name: "a full object name gains a branch", source: func(c sourceCommits) string { return c.second },
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/heads/"+c.second, c.third)
				return sourceOutcome{kind: sourceMoves, now: c.third}
			},
		},
		{
			name:   "a full object name beside a refs/<name> ref, which git's push does not match",
			source: func(c sourceCommits) string { return c.second },
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "update-ref", "refs/"+c.second, c.third)
			},
		},
		{
			name: "HEAD gains a branch named HEAD", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/heads/HEAD", c.first)
				return sourceOutcome{kind: sourceMoves, now: c.first}
			},
		},
		{
			name: "HEAD gains a tag named HEAD", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/tags/HEAD", c.first)
				return sourceOutcome{kind: sourceMoves, now: c.first}
			},
		},
		{
			name: "HEAD gains a remote-tracking ref refs/remotes/HEAD/HEAD", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/remotes/HEAD/HEAD", c.first)
				return sourceOutcome{kind: sourceMoves, now: c.first}
			},
		},
		{
			name: "HEAD gains a branch named HEAD at the checked commit and refs/remotes/HEAD/HEAD at another", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/heads/HEAD", c.third)
				git.Run(repo, "git", "update-ref", "refs/remotes/HEAD/HEAD", c.first)
				return sourceOutcome{kind: sourceClears}
			},
		},
		{
			name: "HEAD gains two remote-tracking refs, refs/remotes/HEAD and refs/remotes/HEAD/HEAD", source: head,
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				fixturegit.PackTwoWeakRefs(git.TB, repo, "HEAD", c.first, c.second)
				return sourceOutcome{kind: sourceAmbiguous}
			},
		},
		{
			name: "ORIG_HEAD gains a branch named ORIG_HEAD", source: func(sourceCommits) string { return "ORIG_HEAD" },
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "update-ref", "ORIG_HEAD", c.second)
			},
			during: func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome {
				git.Run(repo, "git", "update-ref", "refs/heads/ORIG_HEAD", c.first)
				return sourceOutcome{kind: sourceMoves, now: c.first}
			},
		},
		{
			name: "a commit made during the trusted push step", source: head, trusted: true,
			during: func(git fixturegit.Runner, repo string, _ sourceCommits) sourceOutcome {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "during the step")
				return sourceOutcome{kind: sourceMoves, now: git.Run(repo, "git", "rev-parse", "HEAD")}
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
			checked := git.Run(repo, "git", "-c", "core.warnAmbiguousRefs=false", "rev-parse", "--verify", source)
			backend := filepath.Join(git.Run(repo, "git", "--exec-path"), "git-http-backend")
			server := httptest.NewServer(&cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
			t.Cleanup(server.Close)
			url := server.URL + "/remote.git"
			git.Run(repo, "git", "remote", "add", "origin", url)
			marker, release := filepath.Join(root, "holding"), filepath.Join(root, "release")
			holds := "cat > " + shellprefix.Literal(marker+".tmp") + "\nmv " + shellprefix.Literal(marker+".tmp") + " " + shellprefix.Literal(marker) + "\nwhile [ ! -f " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\n"
			check := leakguardtest.Write(t, t.TempDir(), holds)
			env := slices.Concat(git.Env, []string{"GIT_ALLOW_PROTOCOL=http:file", testMainEnv + "=1"}, legionCopyEnviron())
			if tc.trusted {
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				step, list := filepath.Join(root, "prepush-check"), filepath.Join(root, "prepush-repositories.txt")
				if err := execfile.Write(step, []byte("#!/bin/sh\n"+holds), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(list, []byte(url+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				env = append(env, testPrepushListEnv+"="+list, testPrepushCheckEnv+"="+step)
			}
			if err := execfile.Write(filepath.Join(repo, ".git", "hooks", "pre-push"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(legionCopy(t))+" leak-check pre-push \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(testwait.Context(t), "git", "push", "origin", source+":refs/heads/result")
			cmd.Dir = repo
			cmd.Env = append(env, leakguard.CheckVar+"="+check)
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			ended := make(chan struct{})
			var pushed error
			go func() {
				pushed = cmd.Wait()
				close(ended)
			}()
			t.Cleanup(func() {
				_ = os.WriteFile(release, nil, 0o600)
				testwait.Receive(t, "the push to end", ended)
			})
			line := testwait.Until(t, "the push to be held", func() (string, bool) {
				select {
				case <-ended:
					t.Fatalf("the push ended before it was held: %v: %s", pushed, output.String())
				default:
				}
				line, err := os.ReadFile(marker)
				return string(line), err == nil
			})
			if fields := strings.Fields(line); len(fields) != 4 || fields[1] != checked {
				t.Fatalf("the push was held at %q, want object %s", line, checked)
			}
			outcome := sourceOutcome{kind: sourceClears}
			if tc.during != nil {
				outcome = tc.during(git, repo, c)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the push to end", ended)
			var words []string
			switch outcome.kind {
			case sourceAmbiguous:
				// The hook cannot reread an ambiguous source, so it lets the push go unchecked; git then refuses the ambiguous refspec itself.
				words = []string{uncheckedLine("the source ref "+source+" could not be reread", "This push to origin")}
			case sourceClears:
				if pushed != nil {
					t.Fatalf("a source that names what was checked: push %v: %s", pushed, output.String())
				}
				if got := git.Run(remote, "git", "rev-parse", "refs/heads/result"); got != checked {
					t.Errorf("the remote received %s, want the checked %s", got, checked)
				}
				return
			case sourceMoves:
				words = []string{source + " was " + checked + " and now names " + outcome.now, "nothing was sent", "push again"}
			}
			if pushed == nil {
				t.Errorf("a source that the reread refuses or git cannot resolve: the push succeeded: %s", output.String())
			}
			for _, word := range words {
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
