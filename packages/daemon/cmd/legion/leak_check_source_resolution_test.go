package main

import (
	"bytes"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sourceCommits are the commits of one row's repository: three commits on main, and a commit
// with the third's tree whose parent is the first, which a row can make the third's replacement.
type sourceCommits struct{ first, second, third, replacement string }

// sourceOutcome is the one outcome a row of TestPrePushResolvesTheSourceAfterEveryCheck expects
// of the reread of its source after every check: its kind and, for a source that moves, now, the
// object the source names after the row's change.
type sourceOutcome struct {
	kind sourceOutcomeKind
	now  string
}

// sourceOutcomeKind is what the reread makes of a row's source.
type sourceOutcomeKind int

const (
	// sourceClears is a source that names what it named when checked: it goes out as checked.
	sourceClears sourceOutcomeKind = iota
	// sourceMoves is a source that names now, another object than the one checked: the push is
	// refused naming both.
	sourceMoves
	// sourceAmbiguous is a source that two refs of the class that decides match, which git's push
	// refuses as well, and whose name on the hook's line is not the full name of a ref below
	// refs/<dir>/ that still exists: the push is refused as a setup failure that says so.
	sourceAmbiguous
	// sourceSignalled is a SIGTERM to the command while it holds the push: the command ends with
	// 128 plus the signal and starts no reread, and the remote receives nothing.
	sourceSignalled
)

// A push over smart HTTP names its source a second time after the pre-push hook returns: git's
// remote helper hands send-pack the source the hook was given, and send-pack matches that name
// against the local refs before it reads it as an object name, as git's push did for the hook.
// `legion leak-check pre-push` reads each source the same way once more, after every check and
// after the trusted destination's push step, and for a push to a local path, which it clears with
// no check, after that clearing; it refuses one that names another object then:
// the refusal names the source's object when checked and now, says nothing was sent and to push
// again, and the remote receives nothing. A source that names what it named when checked goes
// out as checked. A branch, a tag or another ref below refs/<dir>/ that the pushed name matched,
// which git names to the hook by its full name, is read as that ref while it exists, whatever
// else that full name matches: over a local path such a push goes out beside a ref named for the
// full name under refs/, refs/tags/ or refs/heads/, since git's native transport sends the ref it
// named, and over HTTP git refuses it itself. Any other source that two refs of the class that
// decides now match, which git's push refuses as well, is refused as a setup failure. Each row
// pushes its source to refs/heads/result while a check, the push step of a trusted destination,
// or for a push to a local path the clearing itself holds the push, and changes the repository in
// that time, after which it expects one outcome of the reread (sourceOutcome). The pre-push hook
// runs this test binary as `legion` (TestMain), and a trusted row names it a push step and a
// trusted list of the row's own (testPrepushListEnv, testPrepushCheckEnv). A push from inside a
// bare repository runs the hook with the environment git gives it there, which the command must
// know to clear the push as local.
func TestPrePushResolvesTheSourceAfterEveryCheck(t *testing.T) {
	t.Parallel()
	head := func(sourceCommits) string { return "HEAD" }
	branch := func(sourceCommits) string { return "main" }
	// beside makes ref at main's first commit, while main is at its third. git names main to the
	// hook by its full name, refs/heads/main, and its native transport sends that ref's object
	// whatever else the full name matches: refs/<full name>, refs/tags/<full name> or
	// refs/heads/<full name>.
	beside := func(ref string) func(fixturegit.Runner, string, sourceCommits) {
		return func(git fixturegit.Runner, repo string, c sourceCommits) {
			git.Run(repo, "git", "update-ref", ref, c.first)
		}
	}
	for _, tc := range []struct {
		name string
		// source is the push's source.
		source func(c sourceCommits) string
		// before changes the repository before the push, and during while the push is held;
		// during answers the outcome the row expects of the reread, and a row with no during
		// expects the source to clear.
		before func(git fixturegit.Runner, repo string, c sourceCommits)
		during func(git fixturegit.Runner, repo string, c sourceCommits) sourceOutcome
		// trusted lists the destination, so the push step holds the push after a check that
		// passes at once.
		trusted bool
		// local makes the destination the bare repository's path, which the hook clears with no
		// check, and a check that ran would refuse the push. A git first on the command's PATH
		// holds the push inside that clearing, at its first `git remote get-url`
		// (leakguard's Guard.StaysLocal), and records every git the command starts.
		local bool
		// bare pushes from inside a bare repository that holds the work tree's branches.
		bare bool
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
			// git's push sends the one strong match, the branch, and passes the weak one over.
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
		{
			name: "a commit made while the hook clears a push to a local path", source: head, local: true,
			during: func(git fixturegit.Runner, repo string, _ sourceCommits) sourceOutcome {
				git.Run(repo, "git", "commit", "--allow-empty", "-qm", "during the hook")
				return sourceOutcome{kind: sourceMoves, now: git.Run(repo, "git", "rev-parse", "HEAD")}
			},
		},
		{name: "an unchanged source pushed to a local path", source: head, local: true},
		{
			name: "a SIGTERM to the command while it clears a push to a local path", source: head, local: true,
			during: func(fixturegit.Runner, string, sourceCommits) sourceOutcome {
				return sourceOutcome{kind: sourceSignalled}
			},
		},
		{name: "an unchanged source pushed to a local path from inside a bare repository", source: head, local: true, bare: true},
		{name: "main beside refs/heads/refs/heads/main, pushed to a local path", source: branch, local: true, before: beside("refs/heads/refs/heads/main")},
		{name: "main beside refs/tags/refs/heads/main, pushed to a local path", source: branch, local: true, before: beside("refs/tags/refs/heads/main")},
		{name: "main beside refs/refs/heads/main, pushed to a local path", source: branch, local: true, before: beside("refs/refs/heads/main")},
		{
			name: "a tag v1 beside refs/heads/refs/tags/v1, pushed to a local path", source: func(sourceCommits) string { return "v1" }, local: true,
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "tag", "v1", c.third)
				beside("refs/heads/refs/tags/v1")(git, repo, c)
			},
		},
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
			url := remote
			if !tc.local {
				backend := filepath.Join(git.Run(repo, "git", "--exec-path"), "git-http-backend")
				server := httptest.NewServer(&cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
				t.Cleanup(server.Close)
				url = server.URL + "/remote.git"
			}
			pushFrom, hooks := repo, filepath.Join(repo, ".git", "hooks")
			if tc.bare {
				pushFrom, hooks = filepath.Join(root, "source.git"), filepath.Join(root, "source.git", "hooks")
				git.Run(root, fixturegit.InitBare(pushFrom, "main")...)
				git.Run(repo, "git", "push", "--quiet", pushFrom, "refs/heads/*:refs/heads/*")
			}
			git.Run(pushFrom, "git", "remote", "add", "origin", url)
			marker, release := filepath.Join(root, "holding"), filepath.Join(root, "release")
			holds := "cat > " + shellprefix.Literal(marker+".tmp") + "\nmv " + shellprefix.Literal(marker+".tmp") + " " + shellprefix.Literal(marker) + "\nwhile [ ! -f " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\n"
			check := leakguardtest.Write(t, t.TempDir(), holds)
			// The hook's `legion` is this test binary (TestMain), bounded by its deadline.
			env := slices.Concat(git.Env, []string{"GIT_ALLOW_PROTOCOL=http:file", testMainEnv + "=1"}, testDeadlineEnviron())
			legion := shellprefix.Literal(legionCopy(t)) + " leak-check pre-push \"$@\""
			hook := "exec " + legion + "\n"
			lines, status, calls, pid := filepath.Join(root, "lines"), filepath.Join(root, "status"), filepath.Join(root, "calls"), filepath.Join(root, "pid")
			switch {
			case tc.trusted:
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				step, list := filepath.Join(root, "prepush-check"), filepath.Join(root, "prepush-repositories.txt")
				if err := execfile.Write(step, []byte("#!/bin/sh\n"+holds), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(list, []byte(url+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				env = append(env, testPrepushListEnv+"="+list, testPrepushCheckEnv+"="+step)
			case tc.local:
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses)
				bin := t.TempDir()
				held := "printf '%s\\n' \"$PPID\" > " + shellprefix.Literal(pid) + "\ncp " + shellprefix.Literal(lines) + " " + shellprefix.Literal(marker+".tmp") + "\nmv " + shellprefix.Literal(marker+".tmp") + " " + shellprefix.Literal(marker) + "\nwhile [ ! -f " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\n"
				wrapper := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellprefix.Literal(calls) + "\ncase \" $* \" in *\" remote get-url \"*)\nif [ ! -e " + shellprefix.Literal(marker) + " ]; then\n" + held + "fi\nesac\nexec " + shellprefix.Literal(fixturegit.CompiledGit(t)) + " \"$@\"\n"
				if err := execfile.Write(filepath.Join(bin, "git"), []byte(wrapper), 0o700); err != nil {
					t.Fatal(err)
				}
				hook = "cat > " + shellprefix.Literal(lines) + "\nPATH=" + shellprefix.Literal(bin) + ":$PATH " + legion + " < " + shellprefix.Literal(lines) + "\nstatus=$?\necho \"$status\" > " + shellprefix.Literal(status) + "\nexit \"$status\"\n"
			}
			if err := execfile.Write(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\n"+hook), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(testwait.Context(t), "git", "push", "origin", source+":refs/heads/result")
			cmd.Dir = pushFrom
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
			// A row that ends while its push is held, as one that fails does, releases the push and
			// waits for it to end, so no hook, check or push step of the row runs on after it, and
			// the server closes after the push.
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
			if outcome.kind == sourceSignalled {
				text, err := os.ReadFile(pid)
				if err != nil {
					t.Fatal(err)
				}
				held, err := strconv.Atoi(strings.TrimSpace(string(text)))
				if err != nil {
					t.Fatal(err)
				}
				if err := syscall.Kill(held, syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the push to end", ended)
			var words []string
			switch outcome.kind {
			case sourceAmbiguous:
				words = []string{"LEAK CHECK SETUP ERROR: the push to origin: the source ref " + source + " could not be reread", "the source matches more than one ref"}
			case sourceSignalled:
				if got, err := os.ReadFile(status); err != nil || strings.TrimSpace(string(got)) != strconv.Itoa(128+int(syscall.SIGTERM)) {
					t.Errorf("the command held in its clearing ended with %q (%v) on a SIGTERM, want %d", got, err, 128+int(syscall.SIGTERM))
				}
				started, err := os.ReadFile(calls)
				if err != nil {
					t.Fatal(err)
				}
				for call := range strings.Lines(string(started)) {
					if slices.Contains(strings.Fields(call), "for-each-ref") {
						t.Errorf("the command a SIGTERM stopped in its clearing started the reread's git, which comes after the clearing and must not start: %q", call)
					}
				}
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
				t.Errorf("a source that the reread refuses: the push succeeded: %s", output.String())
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
