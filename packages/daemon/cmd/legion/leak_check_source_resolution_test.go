package main

import (
	"bytes"
	"cmp"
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

// heldPush is a row's push while it is held: the row's repository with the runner that changes
// it, its commits, and signal, which sends a signal to the command the hook runs, for a push to a
// local path, the one kind of row whose hold knows the command's process (localHold).
type heldPush struct {
	git    fixturegit.Runner
	repo   string
	c      sourceCommits
	signal func(syscall.Signal)
}

// sourceOutcome is the one outcome a row of TestPrePushResolvesTheSourceAfterEveryCheck expects
// of its push: its kind and, for a source that moves, now, the object the source names after the
// row's change.
type sourceOutcome struct {
	kind sourceOutcomeKind
	now  string
}

// sourceOutcomeKind is what the command makes of a row's push.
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
	// sourceSignalled is a SIGTERM the row sent the command while it held the push: the command
	// ends with 128 plus the signal and starts no reread, and the remote receives nothing.
	sourceSignalled
)

// holdScript is a shell script that holds a push: it writes the update line the hook was handed
// to marker, read from standard input or, where from names a file, from that file, after it
// writes its parent's pid to pid where pid names a file, and waits for release to exist.
func holdScript(marker, release, from, pid string) string {
	var script strings.Builder
	if pid != "" {
		script.WriteString("printf '%s\\n' \"$PPID\" > " + shellprefix.Literal(pid) + "\n")
	}
	if from == "" {
		script.WriteString("cat > " + shellprefix.Literal(marker+".tmp") + "\n")
	} else {
		script.WriteString("cp " + shellprefix.Literal(from) + " " + shellprefix.Literal(marker+".tmp") + "\n")
	}
	script.WriteString("mv " + shellprefix.Literal(marker+".tmp") + " " + shellprefix.Literal(marker) + "\n")
	script.WriteString("while [ ! -f " + shellprefix.Literal(release) + " ]; do sleep 0.05; done\n")
	return script.String()
}

// localHold holds a push to a local path inside the command's clearing of it: hook saves git's
// update lines and runs legion, the command, with a git first on its PATH that records each git
// the command starts in calls and holds the first `git remote get-url`, which leakguard's
// Guard.StaysLocal starts, writing the command's pid to pid; and hook writes the command's exit
// status to status.
type localHold struct {
	hook, calls, status, pid string
}

// newLocalHold is a localHold under root, for legion, the command as the hook runs it, which
// writes the held line to marker and waits for release.
func newLocalHold(t *testing.T, root, legion, marker, release string) localHold {
	t.Helper()
	h := localHold{calls: filepath.Join(root, "calls"), status: filepath.Join(root, "status"), pid: filepath.Join(root, "pid")}
	lines, bin := filepath.Join(root, "lines"), t.TempDir()
	wrapper := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellprefix.Literal(h.calls) + "\n" +
		"case \" $* \" in *\" remote get-url \"*)\nif [ ! -e " + shellprefix.Literal(marker) + " ]; then\n" +
		holdScript(marker, release, lines, h.pid) + "fi\nesac\nexec " + shellprefix.Literal(fixturegit.CompiledGit(t)) + " \"$@\"\n"
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(wrapper), 0o700); err != nil {
		t.Fatal(err)
	}
	h.hook = "cat > " + shellprefix.Literal(lines) + "\nPATH=" + shellprefix.Literal(bin) + ":$PATH " + legion + " < " +
		shellprefix.Literal(lines) + "\nstatus=$?\necho \"$status\" > " + shellprefix.Literal(h.status) + "\nexit \"$status\"\n"
	return h
}

// rereadStarted is whether the command recorded in calls (localHold) started the reread's git.
func (h localHold) rereadStarted(t *testing.T) bool {
	t.Helper()
	started, err := os.ReadFile(h.calls)
	if err != nil {
		t.Fatal(err)
	}
	for call := range strings.Lines(string(started)) {
		if slices.Contains(strings.Fields(call), "for-each-ref") {
			return true
		}
	}
	return false
}

// signal sends sig to the held command (pid).
func (h localHold) signal(t *testing.T, sig syscall.Signal) {
	t.Helper()
	text, err := os.ReadFile(h.pid)
	if err != nil {
		t.Fatal(err)
	}
	held, err := strconv.Atoi(strings.TrimSpace(string(text)))
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(held, sig); err != nil {
		t.Fatal(err)
	}
}

// A push over smart HTTP names its source a second time after the pre-push hook returns: git's
// remote helper hands send-pack the source the hook was given, and send-pack matches that name
// against the local refs before it reads it as an object name, as git's push did for the hook,
// but from the top of the work tree, where git runs the hook. `legion leak-check pre-push` reads
// each source the same way once more, after every check and after the trusted destination's push
// step, and for a push to a local path, which it clears with no check, after that clearing; it
// refuses one that names another object then: the refusal names the source's object when checked
// and now, says nothing was sent and to push again, and the remote receives nothing. A source
// that names what it named when checked goes out as checked. A branch, a tag or another ref below
// refs/<dir>/ that the pushed name matched, which git names to the hook by its full name, is read
// as that ref while it exists, whatever else that full name matches: over a local path and over
// ssh such a push goes out beside a ref named for the full name under refs/, refs/tags/ or
// refs/heads/, since git's native transport sends the ref it named, and over HTTP git refuses it
// itself. A path relative to the directory git push ran in, as in HEAD:./f, is read from that
// directory where git's native transport sends what git resolved there, a local path and ssh, and
// from the top over HTTP, where the helper resolves it again there, so a top-level f is what HTTP
// would send. Any other source that two refs of the class that decides now match, which git's
// push refuses as well, is refused as a setup failure. Each row pushes its source while a check,
// the push step of a trusted destination, or for a push to a local path the clearing itself holds
// the push (localHold), and changes the repository in that time, after which it expects one
// outcome (sourceOutcome). The pre-push hook runs this test binary as `legion` (TestMain), and a
// trusted row names it a push step and a trusted list of the row's own (testPrepushListEnv,
// testPrepushCheckEnv). A push over ssh runs git's native transport through a stand-in ssh that
// runs the remote's command on this machine. A push from inside a bare repository runs the hook
// with the environment git gives it there, which the command must know to clear the push as local.
func TestPrePushResolvesTheSourceAfterEveryCheck(t *testing.T) {
	t.Parallel()
	head := func(sourceCommits) string { return "HEAD" }
	branch := func(sourceCommits) string { return "main" }
	relative := func(sourceCommits) string { return "HEAD:./f" }
	// beside makes ref at main's first commit, while main is at its third. git names main to the
	// hook by its full name, refs/heads/main, and its native transport sends that ref's object
	// whatever else the full name matches: refs/<full name>, refs/tags/<full name> or
	// refs/heads/<full name>.
	beside := func(ref string) func(fixturegit.Runner, string, sourceCommits) {
		return func(git fixturegit.Runner, repo string, c sourceCommits) {
			git.Run(repo, "git", "update-ref", ref, c.first)
		}
	}
	// files commits sub/f and, where top, a top-level f with other contents, for a row that pushes
	// HEAD:./f from sub/.
	files := func(top bool) func(fixturegit.Runner, string, sourceCommits) {
		return func(git fixturegit.Runner, repo string, _ sourceCommits) {
			write := map[string]string{filepath.Join(repo, "sub", "f"): "sub\n"}
			if top {
				write[filepath.Join(repo, "f")] = "top\n"
			}
			if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o700); err != nil {
				git.TB.Fatal(err)
			}
			for path, text := range write {
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					git.TB.Fatal(err)
				}
			}
			git.Run(repo, "git", "add", "-A")
			git.Run(repo, "git", "commit", "-qm", "files")
		}
	}
	// topF is the push over HTTP of HEAD:./f from sub/ beside a top-level f, which git's helper
	// would send: the reread reads the top-level f, as the helper does, and refuses the push.
	topF := func(h heldPush) sourceOutcome {
		return sourceOutcome{kind: sourceMoves, now: h.git.Run(h.repo, "git", "rev-parse", "HEAD:f")}
	}
	type transport int
	const (
		viaHTTP transport = iota
		viaLocal
		viaSSH
	)
	for _, tc := range []struct {
		name string
		// source is the push's source.
		source func(c sourceCommits) string
		// before changes the repository before the push, and during while the push is held;
		// during answers the outcome the row expects, and a row with no during expects the
		// source to clear.
		before func(git fixturegit.Runner, repo string, c sourceCommits)
		during func(h heldPush) sourceOutcome
		// via is the destination: the bare repository over smart HTTP, where the shared check
		// holds the push; its path (local), which the hook clears with no check, so a check that
		// ran would refuse the push, held inside that clearing (localHold); or ssh://, where the
		// shared check holds the push.
		via transport
		// trusted lists an HTTP destination, so the push step holds the push after a check that
		// passes at once.
		trusted bool
		// bare pushes from inside a bare repository that holds the work tree's branches.
		bare bool
		// from is the directory of the work tree git push runs in, and dst the destination ref,
		// refs/heads/result where it is empty.
		from, dst string
	}{
		{name: "an unchanged source", source: head},
		{
			name: "a commit made during the check", source: head,
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "commit", "--allow-empty", "-qm", "during the check")
				return sourceOutcome{kind: sourceMoves, now: h.git.Run(h.repo, "git", "rev-parse", "HEAD")}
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
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "replace", h.c.third, h.c.replacement)
				return sourceOutcome{kind: sourceMoves, now: h.c.first}
			},
		},
		{
			name: "a 12-digit object name gains a branch", source: func(c sourceCommits) string { return c.second[:12] },
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/heads/"+h.c.second[:12], h.c.third)
				return sourceOutcome{kind: sourceMoves, now: h.c.third}
			},
		},
		{
			name: "a full object name gains a branch", source: func(c sourceCommits) string { return c.second },
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/heads/"+h.c.second, h.c.third)
				return sourceOutcome{kind: sourceMoves, now: h.c.third}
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
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/heads/HEAD", h.c.first)
				return sourceOutcome{kind: sourceMoves, now: h.c.first}
			},
		},
		{
			name: "HEAD gains a tag named HEAD", source: head,
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/tags/HEAD", h.c.first)
				return sourceOutcome{kind: sourceMoves, now: h.c.first}
			},
		},
		{
			name: "HEAD gains a remote-tracking ref refs/remotes/HEAD/HEAD", source: head,
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/remotes/HEAD/HEAD", h.c.first)
				return sourceOutcome{kind: sourceMoves, now: h.c.first}
			},
		},
		{
			// git's push sends the one strong match, the branch, and passes the weak one over.
			name: "HEAD gains a branch named HEAD at the checked commit and refs/remotes/HEAD/HEAD at another", source: head,
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/heads/HEAD", h.c.third)
				h.git.Run(h.repo, "git", "update-ref", "refs/remotes/HEAD/HEAD", h.c.first)
				return sourceOutcome{kind: sourceClears}
			},
		},
		{
			name: "HEAD gains two remote-tracking refs, refs/remotes/HEAD and refs/remotes/HEAD/HEAD", source: head,
			during: func(h heldPush) sourceOutcome {
				fixturegit.PackTwoWeakRefs(h.git.TB, h.repo, "HEAD", h.c.first, h.c.second)
				return sourceOutcome{kind: sourceAmbiguous}
			},
		},
		{
			name: "ORIG_HEAD gains a branch named ORIG_HEAD", source: func(sourceCommits) string { return "ORIG_HEAD" },
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "update-ref", "ORIG_HEAD", c.second)
			},
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "update-ref", "refs/heads/ORIG_HEAD", h.c.first)
				return sourceOutcome{kind: sourceMoves, now: h.c.first}
			},
		},
		{
			name: "a commit made during the trusted push step", source: head, trusted: true,
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "commit", "--allow-empty", "-qm", "during the step")
				return sourceOutcome{kind: sourceMoves, now: h.git.Run(h.repo, "git", "rev-parse", "HEAD")}
			},
		},
		{name: "an unchanged source passes the trusted push step", source: head, trusted: true},
		{
			name: "a commit made while the hook clears a push to a local path", source: head, via: viaLocal,
			during: func(h heldPush) sourceOutcome {
				h.git.Run(h.repo, "git", "commit", "--allow-empty", "-qm", "during the hook")
				return sourceOutcome{kind: sourceMoves, now: h.git.Run(h.repo, "git", "rev-parse", "HEAD")}
			},
		},
		{name: "an unchanged source pushed to a local path", source: head, via: viaLocal},
		{
			name: "a SIGTERM to the command while it clears a push to a local path", source: head, via: viaLocal,
			during: func(h heldPush) sourceOutcome {
				h.signal(syscall.SIGTERM)
				return sourceOutcome{kind: sourceSignalled}
			},
		},
		{name: "an unchanged source pushed to a local path from inside a bare repository", source: head, via: viaLocal, bare: true},
		{name: "main beside refs/heads/refs/heads/main, pushed to a local path", source: branch, via: viaLocal, before: beside("refs/heads/refs/heads/main")},
		{name: "main beside refs/tags/refs/heads/main, pushed to a local path", source: branch, via: viaLocal, before: beside("refs/tags/refs/heads/main")},
		{name: "main beside refs/refs/heads/main, pushed to a local path", source: branch, via: viaLocal, before: beside("refs/refs/heads/main")},
		{
			name: "a tag v1 beside refs/heads/refs/tags/v1, pushed to a local path", source: func(sourceCommits) string { return "v1" }, via: viaLocal,
			before: func(git fixturegit.Runner, repo string, c sourceCommits) {
				git.Run(repo, "git", "tag", "v1", c.third)
				beside("refs/heads/refs/tags/v1")(git, repo, c)
			},
		},
		{name: "main beside refs/heads/refs/heads/main, pushed over ssh", source: branch, via: viaSSH, before: beside("refs/heads/refs/heads/main")},
		{name: "HEAD:./f run in sub/ beside a top-level f, pushed to a local path", source: relative, via: viaLocal, before: files(true), from: "sub", dst: "refs/tags/blob"},
		{name: "HEAD:./f run in sub/ with no top-level f, pushed to a local path", source: relative, via: viaLocal, before: files(false), from: "sub", dst: "refs/tags/blob"},
		{name: "HEAD:./f run in sub/ beside a top-level f, pushed over ssh", source: relative, via: viaSSH, before: files(true), from: "sub", dst: "refs/tags/blob"},
		{name: "HEAD:./f run in sub/ beside a top-level f, pushed over HTTP", source: relative, before: files(true), from: "sub", dst: "refs/tags/blob", during: topF},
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
			source, dst := tc.source(c), cmp.Or(tc.dst, "refs/heads/result")
			// A full object name beside refs/<name> would draw git's ambiguity warning into the answer.
			checked := git.Run(filepath.Join(repo, tc.from), "git", "-c", "core.warnAmbiguousRefs=false", "rev-parse", "--verify", source)
			pushFrom, hooks := repo, filepath.Join(repo, ".git", "hooks")
			if tc.bare {
				pushFrom, hooks = filepath.Join(root, "source.git"), filepath.Join(root, "source.git", "hooks")
				git.Run(root, fixturegit.InitBare(pushFrom, "main")...)
				git.Run(repo, "git", "push", "--quiet", pushFrom, "refs/heads/*:refs/heads/*")
			}
			url := remote
			switch tc.via {
			case viaHTTP:
				backend := filepath.Join(git.Run(repo, "git", "--exec-path"), "git-http-backend")
				server := httptest.NewServer(&cgi.Handler{Path: backend, Root: "/", Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
				t.Cleanup(server.Close)
				url = server.URL + "/remote.git"
			case viaSSH:
				// The stand-in ssh runs its last argument, the remote's command, on this machine.
				stand := filepath.Join(root, "ssh")
				if err := execfile.Write(stand, []byte("#!/bin/sh\nfor last; do :; done\nexec sh -c \"$last\"\n"), 0o700); err != nil {
					t.Fatal(err)
				}
				git.Run(pushFrom, "git", "config", "core.sshCommand", stand)
				git.Run(pushFrom, "git", "config", "ssh.variant", "simple")
				url = "ssh://legion-test-host" + remote
			}
			git.Run(pushFrom, "git", "remote", "add", "origin", url)
			marker, release := filepath.Join(root, "holding"), filepath.Join(root, "release")
			check := leakguardtest.Write(t, t.TempDir(), holdScript(marker, release, "", ""))
			// The hook's `legion` is this test binary (TestMain), bounded by its deadline.
			env := slices.Concat(git.Env, []string{"GIT_ALLOW_PROTOCOL=http:file:ssh", testMainEnv + "=1"}, testDeadlineEnviron())
			legion := shellprefix.Literal(legionCopy(t)) + " leak-check pre-push \"$@\""
			hook := "exec " + legion + "\n"
			var hold localHold
			signal := func(syscall.Signal) { t.Fatal("only a push to a local path is held where the command's pid is known") }
			switch {
			case tc.trusted:
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes)
				step, list := filepath.Join(root, "prepush-check"), filepath.Join(root, "prepush-repositories.txt")
				if err := execfile.Write(step, []byte("#!/bin/sh\n"+holdScript(marker, release, "", "")), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(list, []byte(url+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				env = append(env, testPrepushListEnv+"="+list, testPrepushCheckEnv+"="+step)
			case tc.via == viaLocal:
				check = leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses)
				hold = newLocalHold(t, root, legion, marker, release)
				hook = hold.hook
				signal = func(sig syscall.Signal) { hold.signal(t, sig) }
			}
			if err := execfile.Write(filepath.Join(hooks, "pre-push"), []byte("#!/bin/sh\n"+hook), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(testwait.Context(t), "git", "push", "origin", source+":"+dst)
			cmd.Dir = filepath.Join(pushFrom, tc.from)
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
				outcome = tc.during(heldPush{git: git, repo: repo, c: c, signal: signal})
			}
			if outcome.kind == sourceSignalled {
				// The command must end on the signal alone, with the push still held.
				testwait.Receive(t, "the push to end on the signal", ended)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the push to end", ended)
			if tc.via == viaLocal {
				// The recorder sees the reread's git wherever the command starts one: a push it
				// lets go or refuses as moved starts it, and the signalled one must not.
				if started := hold.rereadStarted(t); started != (outcome.kind != sourceSignalled) {
					t.Errorf("the command started the reread's git: %t, want %t", started, outcome.kind != sourceSignalled)
				}
			}
			var words []string
			switch outcome.kind {
			case sourceAmbiguous:
				words = []string{"LEAK CHECK SETUP ERROR: the push to origin: the source ref " + source + " could not be reread", "the source matches more than one ref"}
			case sourceSignalled:
				if got, err := os.ReadFile(hold.status); err != nil || strings.TrimSpace(string(got)) != strconv.Itoa(128+int(syscall.SIGTERM)) {
					t.Errorf("the command held in its clearing ended with %q (%v) on a SIGTERM, want %d", got, err, 128+int(syscall.SIGTERM))
				}
			case sourceClears:
				if pushed != nil {
					t.Fatalf("a source that names what was checked: push %v: %s", pushed, output.String())
				}
				if got := git.Run(remote, "git", "rev-parse", dst); got != checked {
					t.Errorf("the remote received %s, want the checked %s", got, checked)
				}
				return
			case sourceMoves:
				words = []string{source + " was " + checked + " and now names " + outcome.now, "nothing was sent", "push again"}
			}
			if pushed == nil {
				t.Errorf("a push the command refuses: the push succeeded: %s", output.String())
			}
			for _, word := range words {
				if !strings.Contains(output.String(), word) {
					t.Errorf("the push printed %q, which lacks %q", output.String(), word)
				}
			}
			if got, err := git.Try(remote, "git", "rev-parse", "--verify", dst); err == nil {
				t.Errorf("the remote received %s, want no ref", got)
			}
		})
	}
}
