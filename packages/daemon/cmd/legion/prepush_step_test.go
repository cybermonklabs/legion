package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// prepushRecordEnv names, to the stand-in push step (prepushStandIn), the directory it records
// its run in. The command starts the step with its own environment, which the test gives it.
const prepushRecordEnv = "PREPUSH_TEST_RECORD"

// prepushStandInStatus is what the stand-in push step exits with, which the hook's exit status is
// for a step that exits nonzero.
const prepushStandInStatus = 41

// prepushStandIn is the push step a test links in place of /opt/legion/githooks/prepush-check: it
// writes its argv, $0 first, each word ended by a zero byte, so an empty one is still one; its
// parent's process id; and its standard input, byte for byte. It then says it ran on standard
// error and exits prepushStandInStatus.
var prepushStandIn = `#!/bin/sh
printf '%s\0' "$0" "$@" >"$` + prepushRecordEnv + `/args"
echo "$PPID" >"$` + prepushRecordEnv + `/ppid"
cat >"$` + prepushRecordEnv + `/stdin" || exit 1
echo "the stand-in ran" >&2
exit ` + strconv.Itoa(prepushStandInStatus) + `
`

// prepushLegion is a `legion` built with leakguardtest.LegionLinkFlags and the same role state,
// TLS stamps and deadline as legionLinkFlags, but with script as the push step it runs and list
// as the trusted list it reads. Only a build moves these paths (-ldflags -X). The command runs as
// a process of its own, so the step is that process's child and a signal reaches it as it
// reaches the hook. The build runs in the checkout's directory of this package, as legionBuild's
// does (goBuildLegion).
func prepushLegion(t *testing.T, script, list string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "legion")
	deadline, _ := os.LookupEnv(testDeadlineEnv)
	ldflags := leakguardtest.LegionLinkFlags(noRoleState, tlsTimeoutStamps, list, script, deadline)
	if err := goBuildLegion(testcheckout.Dir(t), binary, ldflags); err != nil {
		t.Fatal(err)
	}
	return binary
}

// After the leak check clears a push that is not local, `legion leak-check pre-push` runs the
// push step, /opt/legion/githooks/prepush-check, as a child for a destination the trusted list
// holds: the step gets git's update lines on its standard input byte for byte, and the remote's
// name, the URL and the remote-tracking ref of the destination's default branch as its three
// arguments. A failing step's status is the hook's; a passing step is followed by the reread.
// The ref is
// refs/remotes/<remote>/HEAD for a push git names a remote for; for a push to a URL it is that ref
// of the first remote, in `git remote` order (sorted, not the order the remotes were added), whose
// URL names the same listed repository; and with no such remote it is empty. The command passes
// the name, and the step reads the ref itself (`git rev-parse -q --verify`), so no case makes one.
// A ref read that fails below its bound, a `git remote` that exits 1, prints one line that says
// so with git's own words, and the step runs with no ref.
// No step runs and nothing more is printed for a destination the list does not hold, a push the
// leak check refuses and a push the leak check clears as local. A list that cannot be read trusts
// no repository, with one line that says so. A step that cannot start, since its standard input
// cannot be kept for it or its file is missing, lets the push go on, with one line that says so.
// Each case's commit adds a line the fixture rule file refuses, which only the refusing case
// names: the others run under a deployment that names no shared check and no rule file, where the
// leak check clears the push.
func TestTheLeakCheckHandsTheScriptItsLinesAndRef(t *testing.T) {
	t.Parallel()
	if builtPrepushCheckPath != "/opt/legion/githooks/prepush-check" {
		t.Fatalf("the push step's path is %s, want the worker image's /opt/legion/githooks/prepush-check", builtPrepushCheckPath)
	}
	dir := t.TempDir()
	script, list := filepath.Join(dir, "prepush-check"), filepath.Join(dir, "prepush-repositories.txt")
	writeStandIn := func(t *testing.T) {
		t.Helper()
		if err := execfile.Write(script, []byte(prepushStandIn), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeStandIn(t)
	legion := prepushLegion(t, script, list)
	bin := prepushBin(t)
	failingBin := gitOnRemote(t, "echo \"fatal: the stand-in git refuses git remote\" >&2\nexit 1")

	// repo is one case's repository, dir: the commit aPushOfARefusedLine makes and a tag v1 at it.
	// dest is an empty bare repository, the push's destination, and other a path no case pushes
	// to. lines are git's update lines for the push of main and v1.
	type repo struct {
		dir, dest, other, lines string
		fixture                 fixturegit.Runner
	}
	remotes := func(r repo, pairs ...string) {
		for i := 0; i < len(pairs); i += 2 {
			r.fixture.Run(r.dir, "git", "remote", "add", pairs[i], pairs[i+1])
		}
	}
	// byName is a push by origin, at dest, from a repository that also has a remote at a host,
	// so that the leak check does not clear it as local, with dest the list's one line.
	byName := func(_ *testing.T, r repo) (string, string, []string) {
		remotes(r, "origin", r.dest, "upstream", hostURL)
		return "origin", r.dest, []string{r.dest}
	}
	for _, tc := range []struct {
		name string
		// push adds to r what the case's repository holds, and answers the remote's name and the
		// URL git hands the hook, and the trusted list's lines.
		push func(t *testing.T, r repo) (remote, url string, listed []string)
		// unreadable makes the list's path a directory, a list that cannot be read.
		unreadable bool
		// refuses names the fixture rule file, which refuses the push's commit.
		refuses bool
		// noScript takes the step's file away for the case.
		noScript bool
		// noTemp gives the command a TMPDIR that names no directory.
		noTemp bool
		// failingRemote puts failingBin first on the command's PATH.
		failingRemote bool
		// ran is whether the step runs, and ref the third argument it gets.
		ran bool
		ref string
		// code is the hook's status, and printed a pattern of its whole standard error, where the
		// step does not run; where it runs, printed is a pattern of what comes before the step's
		// own line.
		code    int
		printed string
	}{
		{name: "a push by a remote's name", push: byName, ran: true, ref: "refs/remotes/origin/HEAD"},
		{
			name: "a push to the URL of configured remotes, the first of them in git remote order",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "origin", r.dest, "mirror", r.dest, "backup", r.other, "upstream", hostURL)
				return r.dest, r.dest, []string{r.other + ".unlisted", r.dest}
			},
			ran: true, ref: "refs/remotes/mirror/HEAD",
		},
		{
			name: "a push to a URL no remote has",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "backup", r.other, "upstream", hostURL)
				return r.dest, r.dest, []string{r.dest}
			},
			ran: true, ref: "",
		},
		{
			name: "a push whose git remote fails below the bound", push: byName, failingRemote: true,
			ran: true, ref: "",
			printed: regexp.QuoteMeta("prepush: the default branch's remote-tracking ref could not be read: ") +
				`[^\n]*` + regexp.QuoteMeta("fatal: the stand-in git refuses git remote") + `\n`,
		},
		{
			name: "a destination the list does not hold",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "origin", r.dest, "upstream", hostURL)
				return "origin", r.dest, []string{r.other}
			},
		},
		{
			name: "a push the leak check refuses", push: byName, refuses: true, code: leakguard.StatusRefused,
			printed: regexp.QuoteMeta("LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it\n" +
				"  " + leakguardtest.ReportLine(refusedFile, leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, refusedLine) + "\n"),
		},
		{
			name: "a push the leak check clears as local",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "origin", r.dest)
				return "origin", r.dest, []string{r.dest}
			},
		},
		{
			name: "a list that cannot be read", push: byName, unreadable: true,
			printed: regexp.QuoteMeta("prepush: the trusted list could not be read, so no repository is trusted: "+list) + ` .+\n`,
		},
		{
			name: "a TMPDIR that names no directory, where the update lines cannot be kept for the step", push: byName, noTemp: true,
			printed: regexp.QuoteMeta("prepush: the push step could not start (keep git's update lines for it: open /nonexistent/legion-test-no-tmpdir/") +
				`[^ ]+: no such file or directory\), not checked\n`,
		},
		{
			name: "a step that names no file", push: byName, noScript: true,
			printed: regexp.QuoteMeta("prepush: the push step could not start (run " + script + ": no such file or directory), not checked\n"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fixture, repoDir, line := aPushOfARefusedLine(t, root)
			fixture.Run(repoDir, "git", "tag", "v1")
			r := repo{dir: repoDir, dest: filepath.Join(root, "dest.git"), other: filepath.Join(root, "other.git"), fixture: fixture,
				lines: line + "refs/tags/v1 " + strings.Fields(line)[1] + " refs/tags/v1 " + noSHA + "\n"}
			fixture.Run(root, fixturegit.InitBare(r.dest, "main")...)
			remote, url, listed := tc.push(t, r)
			if err := os.RemoveAll(list); err != nil {
				t.Fatal(err)
			}
			if tc.unreadable {
				if err := os.Mkdir(list, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(list, []byte(strings.Join(listed, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.noScript {
				if err := os.Remove(script); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { writeStandIn(t) })
			}
			record, tmp := t.TempDir(), t.TempDir()
			if tc.noTemp {
				tmp = "/nonexistent/legion-test-no-tmpdir"
			}
			path := bin
			if tc.failingRemote {
				path = failingBin + string(os.PathListSeparator) + bin
			}
			cmd := exec.Command(legion, "leak-check", "pre-push", remote, url)
			cmd.Dir = r.dir
			cmd.Env = append(fixtureenv.Home(t.TempDir()),
				"PATH="+path, "TMPDIR="+tmp, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL=file",
				prepushRecordEnv+"="+record)
			if tc.refuses {
				cmd.Env = append(cmd.Env, leakguard.RulesFileVar+"="+leakguardtest.WriteRules(t, t.TempDir()))
			}
			code, stdout, stderr := runLegionCommand(t, cmd, r.lines)
			if stdout != "" {
				t.Errorf("printed %q on standard output, want nothing", stdout)
			}
			args, ppid, stdin := readRecord(t, filepath.Join(record, "args")), readRecord(t, filepath.Join(record, "ppid")), readRecord(t, filepath.Join(record, "stdin"))
			if !tc.ran {
				if args != "" || ppid != "" || stdin != "" {
					t.Errorf("the push step ran: argv %q, standard input %q", args, stdin)
				}
				if code != tc.code || !regexp.MustCompile(`^(?s:`+tc.printed+`)$`).MatchString(stderr) {
					t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr %q; want exit %d and stderr matching %q", remote, url, code, stderr, tc.code, tc.printed)
				}
				return
			}
			if code != prepushStandInStatus || !regexp.MustCompile(`^(?s:`+tc.printed+regexp.QuoteMeta("the stand-in ran\n")+`)$`).MatchString(stderr) {
				t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr %q; want the step's exit %d and its line after stderr matching %q", remote, url, code, stderr, prepushStandInStatus, tc.printed)
			}
			if want := strings.Join([]string{script, remote, url, tc.ref}, "\x00") + "\x00"; args != want {
				t.Errorf("the push step got argv %q, want %q", args, want)
			}
			if stdin != r.lines {
				t.Errorf("the push step read %q on its standard input, want git's update lines %q", stdin, r.lines)
			}
			if want := strconv.Itoa(cmd.Process.Pid) + "\n"; ppid != want {
				t.Errorf("the push step's parent was process %q, want the command's own %q: the command starts it as a child and rereads after it", ppid, want)
			}
		})
	}
}

// prepushBin is a command's whole PATH: git, which the leak check reads the push with, and cat and
// sleep, which the stand-in push steps run.
func prepushBin(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	links := map[string]string{"git": fixturegit.CompiledGit(t)}
	for _, name := range []string{"cat", "sleep"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		links[name] = path
	}
	for name, path := range links {
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// gitOnRemote is a directory, for a command's PATH before prepushBin's, whose git runs onRemote,
// lines of shell, for `git remote` alone, the listing of the remotes, and the real git for every
// other call. Its command is git's first argument that is no option of git's own, past each -c and
// its setting, since the guard puts its pins in front of every command (leakguard's gitArgv);
// `git remote get-url` passes through.
func gitOnRemote(t *testing.T, onRemote string) string {
	t.Helper()
	dir := t.TempDir()
	if err := execfile.Write(filepath.Join(dir, "git"), []byte(`#!/bin/sh
n=0 skip=
for a do
	n=$((n + 1))
	if [ -n "$skip" ]; then
		skip=
		continue
	fi
	case $a in
	-c) skip=1 ;;
	-*) ;;
	*)
		if [ "$a" = remote ] && [ "$n" -eq "$#" ]; then
`+onRemote+`
		fi
		break
		;;
	esac
done
exec `+shellprefix.Literal(fixturegit.CompiledGit(t))+` "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// prepushHoldingStandIn is the push step the signal rows link in place of prepush-check. It traps
// SIGINT, SIGTERM and SIGHUP as the real step does, writing the signal's name and adding the line
// `step ended` to the file order of its record directory, and ends with 128 plus the signal, or
// with 0 where that directory holds a file named exit-zero; then it writes its parent's process
// id and holds the push until its record directory holds a file named release.
var prepushHoldingStandIn = `#!/bin/sh
record=$` + prepushRecordEnv + `
stop() {
	echo "$1" >"$record/signal"
	echo "step ended" >>"$record/order"
	[ -f "$record/exit-zero" ] && exit 0
	exit "$2"
}
trap 'stop INT 130' INT
trap 'stop TERM 143' TERM
trap 'stop HUP 129' HUP
echo "$PPID" >"$record/ppid"
while [ ! -f "$record/release" ]; do sleep 0.05; done
`

// A signal that reaches `legion leak-check pre-push` stops its push step. A SIGINT that comes
// while the command reads the default branch's remote-tracking ref for a trusted destination
// starts no step, and the command ends with 130, a status git refuses the push for. A SIGTERM sent
// to the command's process alone while the step runs reaches the step at once, and the command
// ends with the step's status, 128 plus the signal; a step that exits 0 on that SIGTERM ends the
// command with 128 plus the signal as well, and no git starts after the step, so no source reread
// runs after a signal. The push is of origin, at hostURL, the trusted list's one line. In the
// SIGINT row a git first on PATH holds the ref read on `git remote` once it has said so, and the
// release is there before the push starts, so a step that starts after the signal ends at once and
// says it ran; in the SIGTERM rows the stand-in holds the push until the row releases it or the
// signal ends it, and in the last a git first on PATH adds the line `git` to the stand-in's order
// file before it runs the real git.
func TestASignalToThePrePushHookStopsItsPushStep(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, list := filepath.Join(dir, "prepush-check"), filepath.Join(dir, "prepush-repositories.txt")
	if err := execfile.Write(script, []byte(prepushHoldingStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list, []byte(hostURL+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	legion := prepushLegion(t, script, list)
	bin := prepushBin(t)
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	// start runs the command over a push of the commit aPushOfARefusedLine makes, with path as
	// its PATH and record as the step's record directory, and answers a channel closed once the
	// command has ended and its status then. The command is killed and waited for when the row
	// ends, its step released first.
	start := func(t *testing.T, path, record string) (cmd *exec.Cmd, ended <-chan struct{}, code func() int) {
		t.Helper()
		root := t.TempDir()
		fixture, repo, line := aPushOfARefusedLine(t, root)
		fixture.Run(repo, "git", "remote", "add", "origin", hostURL)
		cmd = exec.Command(legion, "leak-check", "pre-push", "origin", hostURL)
		cmd.Dir = repo
		cmd.Env = append(fixtureenv.Home(t.TempDir()),
			"PATH="+path, "TMPDIR="+t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL=file",
			prepushRecordEnv+"="+record)
		cmd.Stdin = strings.NewReader(line)
		// A file rather than a pipe, so nothing the step left running can hold the wait open.
		printed, err := os.Create(filepath.Join(t.TempDir(), "printed"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { printed.Close() })
		cmd.Stdout, cmd.Stderr = printed, printed
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		var waited error
		go func() {
			waited = cmd.Wait()
			close(done)
		}()
		t.Cleanup(func() {
			_ = os.WriteFile(filepath.Join(record, "release"), nil, 0o600)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				_ = cmd.Process.Kill()
				<-done
			}
			t.Logf("the command printed: %s", readRecord(t, printed.Name()))
		})
		return cmd, done, func() int {
			if exit, ok := waited.(*exec.ExitError); ok {
				return exit.ExitCode()
			}
			if waited != nil {
				t.Fatalf("legion leak-check pre-push: %v", waited)
			}
			return 0
		}
	}

	t.Run("a SIGINT while the command reads the default branch's ref starts no step", func(t *testing.T) {
		record := t.TempDir()
		if err := os.WriteFile(filepath.Join(record, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		reading := filepath.Join(t.TempDir(), "reading")
		holding := gitOnRemote(t, ": >"+shellprefix.Literal(reading)+"\nexec "+shellprefix.Literal(sleep)+" 600")
		cmd, ended, code := start(t, holding+string(os.PathListSeparator)+bin, record)
		testwait.Eventually(t, "the command to read the remotes for the default branch's ref", func() bool {
			_, err := os.Stat(reading)
			return err == nil
		})
		if err := syscall.Kill(cmd.Process.Pid, syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the command to end after its SIGINT", ended)
		if got := code(); got != 128+int(syscall.SIGINT) {
			t.Errorf("the command ended with %d after a SIGINT during its ref read, want %d", got, 128+int(syscall.SIGINT))
		}
		if ppid := readRecord(t, filepath.Join(record, "ppid")); ppid != "" {
			t.Errorf("the push step ran, as a child of %q, after a SIGINT during the command's ref read; want no step", ppid)
		}
	})

	t.Run("a SIGTERM to the command alone during the step stops the step", func(t *testing.T) {
		record := t.TempDir()
		cmd, ended, code := start(t, bin, record)
		ppid := testwait.Until(t, "the push step to start", func() (string, bool) {
			ppid := readRecord(t, filepath.Join(record, "ppid"))
			return ppid, strings.HasSuffix(ppid, "\n")
		})
		if want := strconv.Itoa(cmd.Process.Pid) + "\n"; ppid != want {
			t.Errorf("the push step's parent was process %q, want the command's own %q", ppid, want)
		}
		if err := syscall.Kill(cmd.Process.Pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		signal := filepath.Join(record, "signal")
		if !testwait.Holds(10*time.Second, testwait.Poll, func() bool { return readRecord(t, signal) == "TERM\n" }) {
			t.Errorf("the push step had %q, not TERM, 10 s after the command got a SIGTERM: want the command to pass the signal on", readRecord(t, signal))
		}
		if err := os.WriteFile(filepath.Join(record, "release"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the command to end after its SIGTERM", ended)
		if got := code(); got != 128+int(syscall.SIGTERM) {
			t.Errorf("the command ended with %d after a SIGTERM during its step, want the step's %d", got, 128+int(syscall.SIGTERM))
		}
	})

	t.Run("a SIGTERM during a step that exits 0 on it ends the command with the signal and starts no git after the step", func(t *testing.T) {
		record := t.TempDir()
		if err := os.WriteFile(filepath.Join(record, "exit-zero"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		order := filepath.Join(record, "order")
		noting := t.TempDir()
		if err := execfile.Write(filepath.Join(noting, "git"), []byte("#!/bin/sh\necho git >>"+shellprefix.Literal(order)+"\nexec "+shellprefix.Literal(fixturegit.CompiledGit(t))+" \"$@\"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		cmd, ended, code := start(t, noting+string(os.PathListSeparator)+bin, record)
		testwait.Eventually(t, "the push step to start", func() bool {
			return strings.HasSuffix(readRecord(t, filepath.Join(record, "ppid")), "\n")
		})
		if err := syscall.Kill(cmd.Process.Pid, syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the command to end after its SIGTERM", ended)
		if got := code(); got != 128+int(syscall.SIGTERM) {
			t.Errorf("the command ended with %d after a SIGTERM during a step that exits 0 on it, want %d", got, 128+int(syscall.SIGTERM))
		}
		// The default branch's ref read runs `git remote` before the step, so a git line before the
		// step's end shows the noting git is the one the command runs.
		lines := strings.Split(strings.TrimSuffix(readRecord(t, order), "\n"), "\n")
		if at := slices.Index(lines, "step ended"); at < 1 || at != len(lines)-1 || lines[0] != "git" {
			t.Errorf("the command's gits and the step's end came in the order %q; want gits, then the step's end last", lines)
		}
	})
}

// A signal that ends the command's context after its check before the push step and before the
// step's start keeps exec from starting the step: exec.Cmd.Start answers the context's error. The
// command reports that as the signal, 128 plus it, and prints no "could not start" line, since the
// step was stopped by the signal and not unable to run. The context here has ended with the SIGHUP
// hangupCancels names before run is called.
func TestASignalBeforeThePushStepStartsEndsTheHookWithTheSignal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(errHangup)
	var stderr strings.Builder
	step := &prepushStep{lines: []byte("refs/heads/main " + noSHA + " refs/heads/main " + noSHA + "\n"), remote: "origin", url: hostURL}
	if got, want := step.run(ctx, &stderr), 128+int(syscall.SIGHUP); got != want || stderr.String() != "" {
		t.Errorf("the push step's run under a context a SIGHUP ended = %d, printing %q; want %d and nothing printed", got, stderr.String(), want)
	}
}

// A push step that exits 0 on the signal that ended the command's context, which run sends it
// (prepushStepCancel), passed nothing: run answers 128 plus that signal itself, so the command
// ends there and no source reread starts a git after it. The stand-in exits 0 on the SIGHUP that
// hangupCancels names.
func TestAPushStepThatExitsZeroOnTheSignalEndsTheHookWithTheSignal(t *testing.T) {
	// Not parallel: it sets the package variable prepushCheckPath.
	dir := t.TempDir()
	script, started := filepath.Join(dir, "prepush-check"), filepath.Join(dir, "started")
	if err := execfile.Write(script, []byte("#!/bin/sh\ntrap 'exit 0' HUP\n: >"+shellprefix.Literal(started)+"\nwhile :; do sleep 0.05; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	linked := prepushCheckPath
	t.Cleanup(func() { prepushCheckPath = linked })
	prepushCheckPath = script
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	var stderr strings.Builder
	step := &prepushStep{lines: []byte("refs/heads/main " + noSHA + " refs/heads/main " + noSHA + "\n"), remote: "origin", url: hostURL}
	answered := make(chan int, 1)
	go func() { answered <- step.run(ctx, &stderr) }()
	testwait.Eventually(t, "the push step to start", func() bool {
		_, err := os.Stat(started)
		return err == nil
	})
	cancel(errHangup)
	if got, want := testwait.Receive(t, "the push step's run to answer", answered), 128+int(syscall.SIGHUP); got != want || stderr.String() != "" {
		t.Errorf("the push step's run, its step exiting 0 on the SIGHUP that ended the context = %d, printing %q; want %d and nothing printed", got, stderr.String(), want)
	}
}

// The guard's call record of `legion leak-check pre-push`, its legion_gh_calls lines, is the
// guard's alone: the call ends once the guard has answered, before the push step's decision, so
// its final line carries the guard's status, and its seconds end before the step starts, and the
// call's GitHub relays close before the step runs the pushed commit's own code. The push is of
// acme/widgets, whose visibility the guard reads through the relay (ghRelayRig), which is what
// makes the call write its lines; the trusted list holds it, and the stand-in step notes the
// moment it starts, takes a second and exits prepushStandInStatus, which is the hook's status.
func TestThePrePushCallRecordEndsBeforeThePushStep(t *testing.T) {
	t.Parallel()
	env, proxy := ghRelayRig(t)
	env[leakguard.RulesFileVar] = leakguardtest.WriteRules(t, t.TempDir())
	env[testCurlEnv] = ghRelayCurlProgram(t, proxy)
	dir := t.TempDir()
	step, list, started := filepath.Join(dir, "prepush-check"), filepath.Join(dir, "prepush-repositories.txt"), filepath.Join(dir, "started")
	if err := execfile.Write(step, []byte("#!/bin/sh\ndate +%s%N >"+shellprefix.Literal(started)+"\nsleep 1\nexit "+strconv.Itoa(prepushStandInStatus)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(list, []byte("https://github.com/acme/widgets.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env[testPrepushListEnv], env[testPrepushCheckEnv] = list, step
	repo, _, line := aPushFixture(t, "a fixture commit")
	env["PATH"] = gitWithNoAdvertisedTips(t) + ":" + ghWrapperDir(t) + ":" + os.Getenv("PATH")
	run := ghRelayPrePushRun(t, repo, env, line)
	if run.code != prepushStandInStatus {
		t.Fatalf("legion leak-check pre-push = exit %d, stderr %q; want the push step's %d", run.code, run.stderr, prepushStandInStatus)
	}
	nanos, err := strconv.ParseInt(strings.TrimSpace(readRecord(t, started)), 10, 64)
	if err != nil {
		t.Fatalf("the push step's start: %v", err)
	}
	stepStarted := time.Unix(0, nanos)
	lines := run.lines(t)
	if len(lines) == 0 {
		t.Fatalf("no legion_gh_calls line: %q", run.log.String())
	}
	last := lines[len(lines)-1]
	if status, ok := last["status"].(float64); last["final"] != true || !ok || int(status) != leakguard.StatusClean {
		t.Errorf("the call's last line has final %v and status %v; want the final line with the guard's status, %d", last["final"], last["status"], leakguard.StatusClean)
	}
	began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(last["started"]))
	seconds, ok := last["seconds"].(float64)
	if err != nil || !ok {
		t.Fatalf("the call's last line has started %v and seconds %v: %v", last["started"], last["seconds"], err)
	}
	if ended := began.Add(time.Duration(seconds * float64(time.Second))); ended.After(stepStarted) {
		t.Errorf("the call's seconds, %v from %s, end at %s, after the push step started at %s: the record takes in the step", seconds, began.Format(time.RFC3339Nano), ended.Format(time.RFC3339Nano), stepStarted.Format(time.RFC3339Nano))
	}
}

// prepushCheckBoundLines are prepush-check's lines that name bound, comment lines aside and each
// trimmed: the declaration first, then the lines that read it.
var prepushCheckBoundLines = []string{
	`bound=240 work=215 grace=10 each=3 kill=1`,
	`echo "prepush: started at $start, bound $bound s"`,
	`deadline=$((start + bound - kill - 1))`,
	`echo "prepush: worktree cleanup stopped at the bound; $unremoved of this push's worktrees left, with their registrations"`,
	`echo "prepush: worktree cleanup stopped at the bound; this push's worktree registrations left unread"`,
	`[ "$unremoved" -eq 0 ] || echo "prepush: worktree cleanup stopped at the bound; $unremoved of this push's worktree registrations left"`,
	`echo "prepush: $PREPUSH_DIR is left, the bound came first"`,
	`[ -s "$PREPUSH_DIR/started" ] || echo "prepush: stopped by the $bound-second bound before any commit started"`,
	`echo "prepush $c: incomplete, stopped by the $bound-second bound"`,
	`echo "prepush $c: not run, the $bound-second bound was reached"`,
}

// The command kills a push step a signal reached once prepushStepStopBound has passed since the
// signal: the step's own bound, bound= in prepush-check, by which every process of the step has
// ended, its cleanup after a signal included. The two numbers are written in two files, so this
// holds the script's lines that name bound to prepushCheckBoundLines, and the constant to the
// first of them, the declaration. A new or changed line that names bound can change the step's
// bound, so it fails the test until the list is updated.
func TestThePushStepsStopBoundIsTheStepsOwnBound(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("..", "..", "docker", "githooks", "prepush-check"))
	if err != nil {
		t.Fatal(err)
	}
	name := regexp.MustCompile(`\bbound\b`)
	var named []string
	for _, line := range strings.Split(string(script), "\n") {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "#") && name.MatchString(line) {
			named = append(named, line)
		}
	}
	if !slices.Equal(named, prepushCheckBoundLines) {
		t.Fatalf("prepush-check's lines that name bound, comment lines aside, are:\n\t%s\nwant prepushCheckBoundLines:\n\t%s\nIf the script's bound handling changed on purpose, check that prepushStepStopBound still equals the step's bound, and copy the lines found into prepushCheckBoundLines.", strings.Join(named, "\n\t"), strings.Join(prepushCheckBoundLines, "\n\t"))
	}
	declared := "bound=" + strconv.Itoa(int(prepushStepStopBound/time.Second))
	if first := strings.Fields(prepushCheckBoundLines[0])[0]; first != declared {
		t.Fatalf("prepush-check declares %s, want %s, prepushStepStopBound's seconds", first, declared)
	}
}
