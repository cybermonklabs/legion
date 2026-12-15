package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// noSHA is git's "this ref is not there", which a pre-push line carries for the remote side of a
// ref the push creates.
const noSHA = "0000000000000000000000000000000000000000"

// noSharedCheck leaves the command no check to resolve at all: nothing in PUBLIC_LEAK_CHECK, no
// public-leak-check.sh on any PATH entry, and no pointer file under a configuration home of its
// own. checker is the deployment's checker the command's environment names
// (leakguard.CheckerVar), as the runtime tells a role of a deployment that runs a shared check,
// and "" names none, a role of a deployment that runs no shared check. The PATH it leaves holds
// git alone, which the guard reads a push's commits with where no check refuses the push first.
// Every fixture a case needs is built before this, since it replaces the PATH a child of the test
// would be found on.
func noSharedCheck(t *testing.T, checker string) {
	t.Helper()
	fixtureenv.Unset(t, "PUBLIC_LEAK_CHECK")
	if checker == "" {
		fixtureenv.Unset(t, leakguard.CheckerVar)
	} else {
		t.Setenv(leakguard.CheckerVar, checker)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

// theChecker is the deployment's checker these tests name where a case runs under a deployment
// that names a shared check: a stand-in sha256, since no case here runs the check whose program
// it would name.
var theChecker = strings.Repeat("5e", 32)

// aPushFixture makes a commit, an empty bare destination, and the hook's update line.
func aPushFixture(t *testing.T, message string) (dir, url, line string) {
	t.Helper()
	dir = t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	fixture.Run(dir, fixturegit.InitWorkTree("", "main")...)
	fixture.Run(dir, "git", "commit", "--allow-empty", "--quiet", "-m", message)
	sha := fixture.Run(dir, "git", "rev-parse", "HEAD")
	url = filepath.Join(t.TempDir(), "remote.git")
	fixture.Run(dir, fixturegit.InitBare(url, "main")...)
	return dir, url, "refs/heads/main " + sha + " refs/heads/main " + noSHA + "\n"
}

// hostURL is a URL at a host, which names no GitHub repository, so the guard reads no visibility
// for it and starts no gh. A remote at it keeps a push from its repository guarded: the hook clears
// only a push from a repository whose every remote is a local path (leakguard's Guard.StaysLocal).
const hostURL = "https://example.invalid/o/n.git"

// aGuardedPushFixture is aPushFixture's repository with one remote, upstream, at hostURL, so
// that the hook does not clear a push of it to url, the empty bare destination, and the guard runs
// on the push: it reads what url holds through the real git (Guard.advertised), and url names no
// github.com repository, so it reads no visibility.
func aGuardedPushFixture(t *testing.T, message string) (dir, url, line string) {
	t.Helper()
	dir, url, line = aPushFixture(t, message)
	fixturegit.Isolated(t, t.TempDir()).Run(dir, "git", "remote", "add", "upstream", hostURL)
	return dir, url, line
}

// leakCheck runs the command as git's hook and a pod's scripts run it: stdin is what they pipe
// in, and the status and what reached stderr are what they read. Standard output is the hook's
// own, and the command writes nothing to it. The command's context ends when what is left of the
// test binary's deadline less testBoundMargin has passed, and a command still running then fails
// the test by name: a check that a loaded machine makes slow passes. A fixed minute ended a slow
// check, and the row read the guard's setup failure that followed.
func leakCheck(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	limit := testwait.Bounded(t, 1<<60, testBoundMargin)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	previous := leakCheckStdin
	t.Cleanup(func() { leakCheckStdin = previous })
	leakCheckStdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"legion", "leak-check"}, args...), &stdout, &stderr)
	if ctx.Err() != nil {
		t.Fatalf("legion leak-check %q still ran when its limit of %s, %s before the test binary's deadline, passed (exit %d): %s", args, limit.Round(time.Millisecond), testBoundMargin, code, stderr.String())
	}
	if stdout.Len() > 0 {
		t.Errorf("printed %q on standard output, want nothing", stdout.String())
	}
	return code, stderr.String()
}

// says fails the test unless printed holds every one of wants, and unless it is empty where
// there is nothing to want.
func says(t *testing.T, printed string, wants []string) {
	t.Helper()
	if len(wants) == 0 {
		if printed != "" {
			t.Errorf("printed %q, want nothing", printed)
		}
		return
	}
	for _, want := range wants {
		if !strings.Contains(printed, want) {
			t.Errorf("printed %q, want it to hold %q", printed, want)
		}
	}
}

// `legion leak-check pre-push` is what the image's hook runs: git's update lines on standard
// input, the repository it ran the hook in as the working directory, and the remote and its URL
// as its arguments. The shared check decides, and the statuses are its own — 0 clean, 3 refused, 2
// a check that could not be made to run. Under a deployment that names no shared check (no
// leakguard.CheckerVar) a push to a host with no check is not refused for its absence. A commit
// that names a machine of the deployment and the company's repository is refused by nothing the
// guard holds of its own.
func TestLeakCheckPrePushRunsTheGuardOverGitsUpdateLines(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory; it sets the package variable leakCheckStdin (leakCheck).
	for _, tc := range []struct {
		name    string
		message string
		// standIn is the stand-in shared check's body, and "" is a call with no check at all,
		// under checker, the deployment's checker the call is told ("" for none).
		standIn, checker string
		code             int
		says             []string
	}{
		{
			name:    "the shared check refuses the push",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.Refuses,
			code:    3,
			says:    []string{"LEAK CHECK: refusing the push to origin: the shared public leak check refused it", "one of ours"},
		},
		{
			name:    "a push naming a deployment's host and repository",
			message: "deployed to vm-1.example.internal from theorem-labs/agent-infra",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "a clean push",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "no shared check resolves under a deployment that names one",
			message: "a commit of nothing in particular",
			checker: theChecker,
			code:    2,
			says:    []string{"LEAK CHECK SETUP ERROR: the push to origin: the shared public leak check could not be found"},
		},
		{
			name:    "no shared check under a deployment that names none",
			message: "a commit of nothing in particular",
			code:    0,
		},
		{
			name:    "a push naming a deployment's host and repository under a deployment that names no check",
			message: "deployed to vm-1.example.internal from theorem-labs/agent-infra",
			code:    0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, url, line := aGuardedPushFixture(t, tc.message)
			// git runs its hook in the repository the push is made from, and that working
			// directory is where the command reads the push's commits from.
			t.Chdir(dir)
			if tc.standIn == "" {
				noSharedCheck(t, tc.checker)
			} else {
				t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), tc.standIn))
			}
			// The local bare destination, from a repository with a remote at a host, so the hook does
			// not clear the push (aGuardedPushFixture). It names no github.com repository, so the
			// guard reads no visibility and this test starts no gh.
			code, printed := leakCheck(t, line, "pre-push", "origin", url)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
		})
	}
}

func legionLeakCheckPrePush(t *testing.T, dir string, env map[string]string, line, url string) (int, string) {
	t.Helper()
	cmd := legionCommand(t, dir, env, "leak-check", "pre-push", "origin", url)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(line), &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("legion leak-check pre-push origin %s: %v", url, err)
		}
		code = exit.ExitCode()
	}
	if stdout.Len() > 0 {
		t.Errorf("printed %q on standard output, want nothing", stdout.String())
	}
	return code, stderr.String()
}

// git runs its pre-push hook, `legion leak-check pre-push`, in the terminal's foreground process
// group with git, and the guard runs the shared check in a process group of its own, which none
// of the terminal's signals reach; `legion leak-check text` runs its check the same way. A SIGINT
// to the command's group cancels its context (main's signal.NotifyContext), and a SIGHUP, a pane
// that closes during the push, is caught while the command runs (hangupCancels) and cancels it the
// same way; either stops the check's group, and the command ends with 128+<signal>, which refuses
// the write, and prints nothing (leakCheckReport). The command is started here as the leader of a
// group of its own, and the stand-in check holds the write (signalWhileHeld).
//
// Before, a SIGHUP killed the command where it stood and left the check running, reparented and
// waited for by nobody, and a SIGINT stopped the check and was answered with the guard's setup
// error, exit 2.
//
// The command is this test binary run as `legion`, through main and its cobra command line, so
// the guard's context is the one main's signal.NotifyContext cancels: a leakCheckCommand that
// handed its shape another context leaves each SIGINT row's command running until the row gives up
// on it, by name, before the test binary's deadline (signalWhileHeld).
func TestASignalToLeakChecksGroupStopsTheSharedCheck(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads from it whether the stand-in is still running", err)
	}
	dir, url, line := aGuardedPushFixture(t, "a commit of nothing in particular")
	for _, shape := range []struct {
		name  string
		stdin string
		// args is the command after `legion`. The push is to a local bare destination from a
		// repository with a remote at a host, which the hook does not clear (aGuardedPushFixture),
		// and the destination names no GitHub repository, so the push's guard reads no visibility
		// and starts no gh, and the write is held in the check, the guard's first child.
		args []string
		// seconds is the holding stand-in's sleep for each signal, one per row
		// (ghroutetest.HoldsStandIn).
		seconds map[syscall.Signal]string
	}{
		{
			name: "leak-check pre-push", stdin: line, args: []string{"leak-check", "pre-push", "origin", url},
			seconds: map[syscall.Signal]string{syscall.SIGINT: "86393", syscall.SIGHUP: "86394"},
		},
		{
			name: "leak-check text", stdin: "a title\na body of nothing in particular\n", args: []string{"leak-check", "text", "the pull request body"},
			seconds: map[syscall.Signal]string{syscall.SIGINT: "86391", syscall.SIGHUP: "86392"},
		},
	} {
		for _, tc := range []struct {
			name   string
			signal syscall.Signal
		}{
			{"SIGINT", syscall.SIGINT},
			{"SIGHUP", syscall.SIGHUP},
		} {
			t.Run(shape.name+" "+tc.name, func(t *testing.T) {
				seconds := shape.seconds[tc.signal]
				pidFile := filepath.Join(t.TempDir(), "stand-in")
				command := legionCommand(t, dir, map[string]string{
					"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghroutetest.HoldsStandIn(pidFile, seconds)),
				}, shape.args...)
				command.Stdin = strings.NewReader(shape.stdin)
				signalWhileHeld(t, command, "legion "+shape.name, pidFile, seconds, "the shared check", tc.signal)
			})
		}
	}
}

// `legion leak-check text` is the shape anything about to publish a piece of text runs: the text
// on standard input, and the kind it is called by in the refusal, which is the one thing the
// caller knows better than the guard does. Under a deployment that names no shared check (no
// leakguard.CheckerVar) a text with no check is not refused for its absence. A text that names a
// machine of the deployment and the company's repository is refused by nothing the guard holds of
// its own.
func TestLeakCheckTextRunsTheGuardOverWhatItIsPiped(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable leakCheckStdin (leakCheck).
	const kind = "the pull request body"
	for _, tc := range []struct {
		name, text string
		// standIn is the stand-in shared check's body, and "" is a call with no check at all,
		// under checker, the deployment's checker the call is told ("" for none).
		standIn, checker string
		code             int
		says             []string
	}{
		{
			name:    "the shared check refuses the text",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.Refuses,
			code:    3,
			says:    []string{"LEAK CHECK: refusing " + kind + ": the shared public leak check refused it", "one of ours"},
		},
		{
			name:    "a text naming a deployment's host and repository",
			text:    "a title\nthe runner at vm-1.example.internal builds theorem-labs/agent-infra\n",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "a clean text",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "no shared check resolves under a deployment that names one",
			text:    "a title\na body of nothing in particular\n",
			checker: theChecker,
			code:    2,
			says:    []string{"LEAK CHECK SETUP ERROR: " + kind + ": the shared public leak check could not be found"},
		},
		{
			name: "no shared check under a deployment that names none",
			text: "a title\na body of nothing in particular\n",
			code: 0,
		},
		{
			name: "a text naming a deployment's host and repository under a deployment that names no check",
			text: "a title\nthe runner at vm-1.example.internal builds theorem-labs/agent-infra\n",
			code: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.standIn == "" {
				noSharedCheck(t, tc.checker)
			} else {
				t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), tc.standIn))
			}
			code, printed := leakCheck(t, tc.text, "text", kind)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
		})
	}
}

// `legion leak-check credentials` runs the credential rules, gitleaks' default rules and the rule
// of Dispatch's agent token, over what it is piped, and nothing else: a credential is refused,
// exit 3, with the line and the rule's id on standard error, then the ids of every rule that
// matched, and never the token or its line; a customer's name in prose passes, exit 0 and nothing
// printed; and so does a machine's host while the shared check named refuses everything, since
// the form reads no shared check. A call it cannot read is 2, as the text form's is
// (TestLeakCheckRefusesACallItCannotRead).
func TestLeakCheckCredentialsRunsGitleaksDefaultRulesAlone(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable leakCheckStdin (leakCheck).
	sum := sha256.Sum256([]byte("a token the credentials form's test plants"))
	token := "ghp_" + hex.EncodeToString(sum[:18])
	const kind = "rebuilt case"
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses))
	code, printed := leakCheck(t, "a first line of no interest\nthe token is "+token+" for now\n", "credentials", kind)
	if want := "LEAK CHECK: refusing " + kind + ": the credential rules match it\n  line 2: github-pat\n  rules: github-pat\n"; code != 3 || printed != want {
		t.Errorf("legion leak-check credentials over a token = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
	for _, text := range []string{
		"a reader could make Quillmere Freight refuse every INFRA session\n",
		"the runner answers at vm-1.example.internal today\n",
	} {
		if code, printed := leakCheck(t, text, "credentials", kind); code != 0 || printed != "" {
			t.Errorf("legion leak-check credentials over %q = exit %d, stderr %q; want exit 0 and nothing printed", text, code, printed)
		}
	}
}

// A call the command cannot read is a usage error, exit 2, and no write is checked by it: a hook
// or a script that called it wrongly has cleared nothing. A help request is the one call that
// prints the usage, on standard output, and exits 0.
func TestLeakCheckRefusesACallItCannotRead(t *testing.T) {
	// Not parallel: it sets the package variable leakCheckStdin (leakCheck).
	for _, tc := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{name: "no shape at all", code: 2, says: "Usage:\n  legion leak-check [flags]\n"},
		{name: "a shape it does not know", args: []string{"pre-receive"}, code: 2, says: `legion leak-check: unknown command "pre-receive" for "legion leak-check"`},
		{name: "a pre-push with no url", args: []string{"pre-push", "origin"}, code: 2, says: leakCheckPrePushUsage},
		{name: "a pre-push with a third argument", args: []string{"pre-push", "origin", "url", "extra"}, code: 2, says: leakCheckPrePushUsage},
		{name: "a text with no kind", args: []string{"text"}, code: 2, says: leakCheckTextUsage},
		{name: "a credentials scan with no kind", args: []string{"credentials"}, code: 2, says: leakCheckCredentialsUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, printed := leakCheck(t, "", tc.args...)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, []string{tc.says})
		})
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "leak-check", "--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Usage:\n  legion leak-check [flags]\n") {
		t.Errorf("legion leak-check --help = %d, stdout %q, stderr %q; want exit 0 and its usage", code, out.String(), errb.String())
	}
}

// git hands a pre-push hook the remote's URL as its name too where the push names a URL rather
// than a remote (`git push https://<token>@github.com/acme/no-such-repo.git`), and such a URL can
// carry a token as its userinfo, with no password. Nothing the command prints holds the token, on
// any of its answers: a call it cannot read, update lines it cannot read, and a refusal by the
// shared check. Each row also holds its answer's own words, the push named by its URL with no
// credential, so a row that took another path, or printed the push's name some other way, fails
// too. Two rules stand between the token and the terminal, each answer's own Error() (leakguard's
// errors.go) and the URL rule on every command's stderr (newRoot), and these rows hold the two
// together; leakguard's TestNoAnswerPrintsACredentialThePushsNameCarries holds the first alone.
func TestLeakCheckPrePushPrintsNoCredentialItsRemoteCarries(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory; it sets the package variable leakCheckStdin (leakCheck).
	const token = "FAKEtok3nZQ9x"
	remote := "https://" + token + "@github.com/acme/no-such-repo.git"
	// The push as the command names it (leakguard.PushName), through the URL rule.
	shown := redact.URLCredentials(leakguard.PushName(remote))
	refusedPush := func(t *testing.T, check, message string) (int, string) {
		dir, url, line := aGuardedPushFixture(t, message)
		t.Chdir(dir)
		t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), check))
		// The local bare destination, from a repository with a remote at a host, so the hook does
		// not clear the push (aGuardedPushFixture). It names no github.com repository, so the guard
		// reads no visibility.
		return leakCheck(t, line, "pre-push", remote, url)
	}
	for _, tc := range []struct {
		name string
		code int
		says string
		run  func(t *testing.T) (int, string)
	}{
		{
			name: "a call it cannot read", code: leakguard.StatusSetupFailure, says: leakCheckPrePushUsage,
			run: func(t *testing.T) (int, string) { return leakCheck(t, "", "pre-push", remote) },
		},
		{
			name: "update lines it cannot read", code: leakguard.StatusSetupFailure,
			says: "LEAK CHECK SETUP ERROR: " + shown + ": git's update lines could not be read",
			run:  func(t *testing.T) (int, string) { return leakCheck(t, "a b c\n", "pre-push", remote, remote) },
		},
		{
			name: "the shared check refuses", code: leakguard.StatusRefused,
			says: "LEAK CHECK: refusing " + shown + ": the shared public leak check refused it",
			run: func(t *testing.T) (int, string) {
				return refusedPush(t, leakguardtest.Refuses, "a commit of nothing in particular")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, printed := tc.run(t)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, strings.ReplaceAll(printed, token, "<the token>"))
			}
			if strings.Contains(printed, token) {
				t.Errorf("printed the token the remote carries: %s", strings.ReplaceAll(printed, token, "<the token>"))
			}
			if !strings.Contains(printed, tc.says) {
				t.Errorf("printed %q, want it to hold %q", strings.ReplaceAll(printed, token, "<the token>"), tc.says)
			}
		})
	}
}

// aPushOfOneCommit is a repository at root/repo made as aPushFixture makes one, whose one commit
// adds a file of one line; the runner that made it, for a row that adds a remote or a setting to
// it; and the line git hands a pre-push hook for a push of that commit to a remote that holds no
// ref yet. The repository has no remote.
func aPushOfOneCommit(t *testing.T, root string) (fixture fixturegit.Runner, dir, line string) {
	t.Helper()
	dir = filepath.Join(root, "repo")
	fixture = fixturegit.Isolated(t, t.TempDir())
	fixture.Run(root, fixturegit.InitWorkTree(dir, "main")...)
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("a line of no interest\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(dir, "git", "add", "--", "notes.txt")
	fixture.Run(dir, "git", "commit", "--quiet", "-m", "a commit of nothing in particular")
	sha := fixture.Run(dir, "git", "rev-parse", "HEAD")
	return fixture, dir, "refs/heads/main " + sha + " refs/heads/main " + noSHA + "\n"
}

// writeLegacyRemote writes the legacy remote file name under the repository dir's .git/<kind>
// (remotes or branches) holding content, as a person or an old tool writes one: git reads a push
// by that name from it, and `git remote` lists no such remote.
func writeLegacyRemote(t *testing.T, dir, kind, name, content string) {
	t.Helper()
	legacy := filepath.Join(dir, ".git", kind)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A push that can only write to a path on this machine is cleared with no check: exit 0, nothing
// printed, no shared check found or run. Each row runs under a deployment that names a shared
// check none can be found for,
// where the guard answers 2, and under a stand-in check that records each run, which must record
// none. The rows are the four spellings of a local path the
// hook clears (an absolute path, one from ./ and from ../, and a file URL with no host), each from
// a repository with no remote and from one whose remotes origin and upstream are local paths; a
// push from a bare repository, where git runs the hook in the git directory; a push with GIT_DIR
// naming the repository from another directory, as `jj git push` runs git; a push from a
// repository whose legacy remote files name local paths; and a push under GIT_SSH_COMMAND, which
// release-push.sh exports for every deploy push and which no push to a local path runs.
func TestLeakCheckPrePushClearsAPushThatCanOnlyWriteToALocalPath(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory; it sets the package variable leakCheckStdin (leakCheck).
	type row struct {
		name string
		// push builds the repository under root, puts the process where git runs the hook, and
		// answers the line git hands the hook and the URL.
		push func(t *testing.T, root string) (line, url string)
	}
	var rows []row
	for _, local := range []struct {
		name string
		url  func(root string) string
	}{
		{"an absolute path", func(root string) string { return filepath.Join(root, "remote.git") }},
		{"a path from ./", func(string) string { return "./remote.git" }},
		{"a path from ../", func(string) string { return "../remote.git" }},
		{"a file URL with no host", func(root string) string { return "file://" + filepath.Join(root, "remote.git") }},
	} {
		rows = append(rows,
			row{local.name + " from a repository with no remote", func(t *testing.T, root string) (string, string) {
				_, dir, line := aPushOfOneCommit(t, root)
				t.Chdir(dir)
				return line, local.url(root)
			}},
			row{local.name + " from a repository whose remotes origin and upstream are local paths", func(t *testing.T, root string) (string, string) {
				fixture, dir, line := aPushOfOneCommit(t, root)
				fixture.Run(dir, "git", "remote", "add", "origin", filepath.Join(root, "origin.git"))
				fixture.Run(dir, "git", "remote", "add", "upstream", "../upstream.git")
				t.Chdir(dir)
				return line, local.url(root)
			}},
		)
	}
	rows = append(rows,
		row{"an absolute path from a bare repository, where the hook runs in the git directory", func(t *testing.T, root string) (string, string) {
			fixture, dir, line := aPushOfOneCommit(t, root)
			bare := filepath.Join(root, "bare.git")
			fixture.Run(root, fixturegit.InitBare(bare, "main")...)
			fixture.Run(dir, "git", "push", "--quiet", bare, "main")
			t.Chdir(bare)
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path with GIT_DIR naming the repository from another directory", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfOneCommit(t, root)
			t.Setenv("GIT_DIR", filepath.Join(dir, ".git"))
			t.Chdir(t.TempDir())
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path under GIT_SSH_COMMAND, as .github/scripts/release-push.sh exports it", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfOneCommit(t, root)
			t.Setenv("GIT_SSH_COMMAND", "ssh -F /dev/null -o BatchMode=yes")
			t.Chdir(dir)
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path from a repository whose .git/remotes and .git/branches files name local paths", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfOneCommit(t, root)
			writeLegacyRemote(t, dir, "remotes", "legacy", "URL: "+filepath.Join(root, "legacy-remote.git")+"\n")
			writeLegacyRemote(t, dir, "branches", "old", filepath.Join(root, "legacy-branch.git")+"#main\n")
			t.Chdir(dir)
			return line, filepath.Join(root, "remote.git")
		}},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			for _, check := range []struct {
				name string
				// set names the row's shared check, after the repository is built, and answers
				// the file a stand-in records each run in, "" for none.
				set func(t *testing.T) string
			}{
				{"with no shared check under a deployment that names one", func(t *testing.T) string {
					noSharedCheck(t, theChecker)
					return ""
				}},
				{"with a stand-in check that records each run", func(t *testing.T) string {
					record := filepath.Join(t.TempDir(), "runs")
					t.Setenv("LEAK_CHECK_RECORD", record)
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(leakguardtest.Passes)))
					return record
				}},
			} {
				t.Run(check.name, func(t *testing.T) {
					line, url := tc.push(t, t.TempDir())
					record := check.set(t)
					if code, printed := leakCheck(t, line, "pre-push", "origin", url); code != 0 || printed != "" {
						t.Errorf("legion leak-check pre-push origin %s = exit %d, stderr %q; want exit 0 and nothing printed", url, code, printed)
					}
					if record == "" {
						return
					}
					if ran := readRecord(t, record); ran != "" {
						t.Errorf("the stand-in check ran: %q", ran)
					}
				})
			}
		})
	}
}

// localPush is the repository of a row of TestLeakCheckPrePushGuardsEveryOtherPushAsItsBaseDid
// (aPushOfOneCommit) and what the row adds to it with: root is the row's directory, dir the
// repository, local the absolute path root/remote.git, an empty bare repository, and fixture the
// runner that made it.
type localPush struct {
	root, dir, local string
	fixture          fixturegit.Runner
}

// pushElsewhere makes the push of main by remote under runner, as git makes it once its hook exits
// 0, and answers what root/other.git, a bare repository the row's receive-pack program writes to
// and the hook's URL does not name, then holds, "" for nothing.
func (r localPush) pushElsewhere(t *testing.T, runner fixturegit.Runner, remote string) string {
	t.Helper()
	other := filepath.Join(r.root, "other.git")
	runner.Run(r.dir, "git", "-c", "core.hooksPath=/dev/null", "push", "--quiet", remote, "main")
	if refs := r.fixture.Run(other, "git", "for-each-ref"); refs != "" {
		return other + " took " + refs
	}
	return ""
}

// Every push the hook does not clear gets the guard of main: its exit status and its whole text.
// Each row runs with no shared check under a deployment that names one, and with a stand-in check
// that refuses. The rows are a local URL with each condition of the clearing
// (TestLeakCheckPrePushClearsAPushThatCanOnlyWriteToALocalPath) broken alone: another remote at a
// host, a pushurl at a host, a rewrite to a host by insteadOf and by pushInsteadOf,
// remote.<name>.vcs and remote.<name>.receivepack in the repository's configuration and on git's
// command line, the git wrapper's mark, GIT_EXEC_PATH at another directory, a legacy remote file
// at a host, and inputs the guard does not know: GIT_CONFIG=/dev/null over a
// remote.origin.receivepack that writes to another bare repository, a GIT_ name, a remote.origin.
// key, a remote..receivepack that writes to another bare repository, which git applies to the
// remote named .receivepack, and remote.inventedtop, a key of the section remote with no remote's
// name; and every URL that is not one of the four spellings of a local path the hook clears.
// Where the hook clears the push of the GIT_CONFIG row or of the remote..receivepack row, which the
// base never did, the row makes the push as git makes it once its hook exits 0, and fails where
// that push wrote to the other repository. Each expected text is the base's: the hook hands every
// push it does not clear to the base's guard (leakguard's Guard.Push) as the base's hook did.
func TestLeakCheckPrePushGuardsEveryOtherPushAsItsBaseDid(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory; it sets the package variable leakCheckStdin (leakCheck).
	for _, tc := range []struct {
		name string
		// push adds to r what the row's repository holds, sets what the push's environment
		// holds, and answers the URL git hands the hook.
		push func(t *testing.T, r localPush) string
		// remote is the remote's name git hands the hook, origin where it is "".
		remote string
		// cleared, where it is not nil, is what git does once its hook exits 0: it makes the push.
		// The row calls it where the hook cleared the push, and it answers what that push wrote
		// that the hook's URL does not name, "" for nothing.
		cleared func(t *testing.T, r localPush) string
	}{
		{name: "a local URL in a repository that also has a remote at the host URL", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "add", "upstream", hostURL)
			return r.local
		}},
		{name: "origin's url local and its pushurl the host URL", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "set-url", "--push", "origin", hostURL)
			return r.local
		}},
		{name: "origin local, rewritten to the host URL by url.<host>.insteadOf", push: func(t *testing.T, r localPush) string {
			origin := filepath.Join(r.root, "origin.git")
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", origin)
			r.fixture.Run(r.dir, "git", "config", "url."+hostURL+".insteadOf", origin)
			return r.local
		}},
		{name: "another remote's url local, rewritten for its push to the host URL by url.<host>.pushInsteadOf", push: func(t *testing.T, r localPush) string {
			upstream := filepath.Join(r.root, "upstream.git")
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "add", "upstream", upstream)
			r.fixture.Run(r.dir, "git", "config", "url."+hostURL+".pushInsteadOf", upstream)
			return r.local
		}},
		{name: "origin sets remote.origin.vcs", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.vcs", "invented")
			return r.local
		}},
		{name: "origin sets remote.origin.receivepack", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.receivepack", "git-receive-pack")
			return r.local
		}},
		{name: "remote.origin.receivepack set through GIT_CONFIG_PARAMETERS", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			url := r.local
			// What `git -c remote.origin.receivepack=git-receive-pack push origin` hands its hook
			// (git 2.47.3).
			t.Setenv("GIT_CONFIG_PARAMETERS", "'remote.origin.receivepack'='git-receive-pack'")
			return url
		}},
		{name: "remote.origin.vcs set through a GIT_CONFIG_COUNT block", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			url := r.local
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "remote.origin.vcs")
			t.Setenv("GIT_CONFIG_VALUE_0", "invented")
			return url
		}},
		{name: "GIT_CONFIG=/dev/null over a remote.origin.receivepack that writes to another bare repository", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.root, fixturegit.InitBare(filepath.Join(r.root, "other.git"), "main")...)
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.receivepack", "git-receive-pack '"+filepath.Join(r.root, "other.git")+"' #")
			url := r.local
			// Of the gits a push runs, only `git config` reads GIT_CONFIG, as the one file it reads:
			// under it, `git config --list` lists no remote.origin.receivepack, and the push runs it.
			t.Setenv("GIT_CONFIG", os.DevNull)
			return url
		}, cleared: func(t *testing.T, r localPush) string {
			return r.pushElsewhere(t, r.fixture.With("GIT_CONFIG="+os.DevNull), "origin")
		}},
		{name: "GIT_INVENTED_NAME, a GIT_ name the guard does not know", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv("GIT_INVENTED_NAME", "1")
			return url
		}},
		{name: "origin sets remote.origin.inventedkey, a key the guard does not know", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.inventedkey", "invented")
			return r.local
		}},
		{name: "remote..receivepack, which git applies to the remote named .receivepack, writes to another bare repository", remote: ".receivepack", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.root, fixturegit.InitBare(filepath.Join(r.root, "other.git"), "main")...)
			url := r.local
			// A key of the section remote whose remote's name is empty is one git applies to the
			// remote named by what follows `remote.`, here .receivepack, whose URL is the hook's:
			// `git push .receivepack` runs this receive-pack program (git 2.47.3).
			r.fixture.Run(r.dir, "git", "config", "remote..receivepack.url", url)
			r.fixture.Run(r.dir, "git", "config", "remote..receivepack", "git-receive-pack '"+filepath.Join(r.root, "other.git")+"' #")
			return url
		}, cleared: func(t *testing.T, r localPush) string {
			return r.pushElsewhere(t, r.fixture, ".receivepack")
		}},
		{name: "remote.inventedtop, a key of the section remote with no remote's name", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.inventedtop", "invented")
			return r.local
		}},
		{name: "the mark is set", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv(leakguard.PushNamesReceivePackVar, "1")
			return url
		}},
		{name: "GIT_EXEC_PATH names another directory", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv("GIT_EXEC_PATH", t.TempDir())
			return url
		}},
		{name: "that directory also holds a git, which logs each run and whose log must stay empty", push: func(t *testing.T, r localPush) string {
			url := r.local
			execPath, log := t.TempDir(), filepath.Join(t.TempDir(), "runs")
			if err := execfile.Write(filepath.Join(execPath, "git"), []byte("#!/bin/sh\necho ran >> '"+log+"'\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			// The directory stays off PATH, so a git looked up there is the real one, which
			// the base's guard runs too.
			t.Setenv("GIT_EXEC_PATH", execPath)
			t.Cleanup(func() {
				if ran := readRecord(t, log); ran != "" {
					t.Errorf("the git in GIT_EXEC_PATH ran: %q", ran)
				}
			})
			return url
		}},
		{name: "a .git/remotes file whose URL is the host URL", push: func(t *testing.T, r localPush) string {
			writeLegacyRemote(t, r.dir, "remotes", "legacy", "URL: "+hostURL+"\n")
			return r.local
		}},
		{name: "a .git/branches file whose URL is the host URL", push: func(t *testing.T, r localPush) string {
			writeLegacyRemote(t, r.dir, "branches", "old", hostURL+"#main\n")
			return r.local
		}},
		{name: "remote.git", push: func(_ *testing.T, r localPush) string {
			// A relative path, which the guard's read reads against the repository, as git does.
			r.fixture.Run(r.dir, fixturegit.InitBare(filepath.Join(r.dir, "remote.git"), "main")...)
			return "remote.git"
		}},
		{name: "file://localhost/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "file://localhost" + r.local }},
		{name: "file://otherhost/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "file://otherhost" + r.local }},
		{name: "host:remote.git", push: func(*testing.T, localPush) string { return "host:remote.git" }},
		{name: "git@github.com:invented-org/invented-repo.git", push: func(*testing.T, localPush) string {
			return "git@github.com:invented-org/invented-repo.git"
		}},
		{name: "ext::sh", push: func(*testing.T, localPush) string { return "ext::sh" }},
		{name: "foo::/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "foo::" + r.local }},
		{name: hostURL, push: func(*testing.T, localPush) string { return hostURL }},
		{name: "git://127.0.0.1:9418/remote.git", push: func(*testing.T, localPush) string {
			return "git://127.0.0.1:9418/remote.git"
		}},
		{name: "https://github.com/invented-org/invented-repo.git", push: func(*testing.T, localPush) string {
			return "https://github.com/invented-org/invented-repo.git"
		}},
		{name: ".", push: func(*testing.T, localPush) string { return "." }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := cmp.Or(tc.remote, "origin")
			for _, check := range []struct {
				name string
				// set names the row's shared check, after the repository is built, and answers
				// the status and the whole text the base's guard answers with it for the push.
				set func(t *testing.T) (int, string)
			}{
				{name: "with no shared check under a deployment that names one", set: func(t *testing.T) (int, string) {
					noSharedCheck(t, theChecker)
					// The pointer file is the last place the guard looks, under the home noSharedCheck
					// made, and the base's text names it.
					pointer := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "public-leak-check", "path")
					return 2, "LEAK CHECK SETUP ERROR: the push to " + remote + ": the shared public leak check could not be found: " +
						"PUBLIC_LEAK_CHECK names none, public-leak-check.sh is on no PATH entry, and the pointer file " + pointer +
						" could not be read: no such file or directory\n"
				}},
				{name: "with a stand-in check that refuses", set: func(t *testing.T) (int, string) {
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses))
					return 3, "LEAK CHECK: refusing the push to " + remote + ": the shared public leak check refused it\n  LEAK CHECK: refusing: one of ours\n"
				}},
			} {
				t.Run(check.name, func(t *testing.T) {
					root := t.TempDir()
					fixture, dir, line := aPushOfOneCommit(t, root)
					r := localPush{root: root, dir: dir, local: filepath.Join(root, "remote.git"), fixture: fixture}
					fixture.Run(root, fixturegit.InitBare(r.local, "main")...)
					url := tc.push(t, r)
					t.Chdir(dir)
					code, want := check.set(t)
					gotCode, printed := leakCheck(t, line, "pre-push", remote, url)
					if gotCode != code || printed != want {
						t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr\n%s\nwant exit %d and\n%s", remote, url, gotCode, printed, code, want)
					}
					if gotCode != 0 || tc.cleared == nil {
						return
					}
					if wrote := tc.cleared(t, r); wrote != "" {
						t.Errorf("the hook cleared the push, and git's push then wrote to a repository its URL does not name: %s", wrote)
					}
				})
			}
		})
	}
}
