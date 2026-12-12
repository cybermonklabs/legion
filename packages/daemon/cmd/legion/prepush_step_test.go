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
// SIGINT, SIGTERM and SIGHUP as the real step does, writing the signal's name and ending with 128
// plus the signal; then it writes its parent's process id and holds the push until its record
// directory holds a file named release.
var prepushHoldingStandIn = `#!/bin/sh
record=$` + prepushRecordEnv + `
trap 'echo INT >"$record/signal"; exit 130' INT
trap 'echo TERM >"$record/signal"; exit 143' TERM
trap 'echo HUP >"$record/signal"; exit 129' HUP
echo "$PPID" >"$record/ppid"
while [ ! -f "$record/release" ]; do sleep 0.05; done
`

// A signal that reaches `legion leak-check pre-push` stops its push step, as it did when the step
// ran in the hook's place. A SIGINT that comes while the command reads the default branch's
// remote-tracking ref for a trusted destination starts no step, and the command ends with 130, a
// status git refuses the push for. A SIGTERM sent to the command's process alone while the step
// runs reaches the step at once, and the command ends with the step's status, 128 plus the signal.
// The push is of origin, at hostURL, the trusted list's one line. In the SIGINT row a git first on
// PATH holds the ref read on `git remote` once it has said so, and the release is there before
// the push starts, so a step that starts after the signal ends at once and says it ran; in the
// SIGTERM row the stand-in holds the push until the row releases it.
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
}

// A signal that ends the command's context after its check before the push step and before the
// step's start keeps exec from starting the step: exec.Cmd.Start answers the context's error. The
// command reports that as the signal, 128 plus it, as the check before the step does, and prints
// no "could not start" line, since the step was stopped by the signal and not unable to run. The
// context here has ended with the SIGHUP hangupCancels names before run is called.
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

// The command kills a push step a signal reached once prepushStepStopBound has passed since the
// signal: the step's own bound, bound= in prepush-check, by which every process of the step has
// ended, its cleanup after a signal included. The two numbers are written in two files, so this
// reads the script's bound (prepushCheckBound) and holds the constant to it. Each edit in the
// table gives the script another bound, or sets its bound in another form, and the reader refuses
// it or reads another bound.
func TestThePushStepsStopBoundIsTheStepsOwnBound(t *testing.T) {
	t.Parallel()
	script, err := os.ReadFile(filepath.Join("..", "..", "docker", "githooks", "prepush-check"))
	if err != nil {
		t.Fatal(err)
	}
	bound, err := prepushCheckBound(string(script))
	if err != nil {
		t.Fatal(err)
	}
	if bound != prepushStepStopBound {
		t.Errorf("prepushStepStopBound = %s, want prepush-check's own bound, %s", prepushStepStopBound, bound)
	}
	lines := strings.Split(string(script), "\n")
	at := slices.IndexFunc(lines, prepushCheckDeclaration.MatchString)
	seconds := prepushCheckDeclaration.FindStringSubmatch(lines[at])[1]
	for _, tc := range []struct{ name, value, after string }{
		{name: "another bound declared", value: strconv.Itoa(int(prepushStepStopBound/time.Second) + 1)},
		{name: "a computed bound", value: "$((200 + 40))"},
		{name: "a bound from the environment", value: "${PREPUSH_BOUND:-240}"},
		{name: "a later bound=", after: "bound=300"},
		{name: "a later bound= among others", after: "bound=300 work=215"},
		{name: "an indented bound= in an if", after: "if :; then\n  bound=300\nfi"},
		{name: "a bound= after &&", after: `[ -n "${SLOW:-}" ] && bound=300`},
		{name: "readonly", after: "readonly bound=300"},
		{name: "declare", after: "declare -i bound=300"},
		{name: "local", after: "local bound=300"},
		{name: "export", after: "export bound=300"},
		{name: "an arithmetic command", after: "(( bound = 300 ))"},
		{name: "let", after: "let bound=300"},
		{name: "an arithmetic expansion's =", after: ": $((bound = 300))"},
		{name: "an arithmetic expansion's +=", after: ": $((bound += 60))"},
		{name: "an arithmetic expansion's ++", after: ": $((bound++))"},
		{name: "a bound= of a read in $(( ))", after: "bound=$((bound + 60))"},
		{name: "a quoted default expansion", after: `: "${bound:=300}"`},
		{name: "a default expansion", after: ": ${bound:=300}"},
		{name: "read", after: `read -r bound <"$PREPUSH_DIR/bound"`},
		{name: "for", after: "for bound in 300; do :; done"},
		{name: "echo's text read back", after: `echo "bound=300" >"$PREPUSH_DIR/b" && . "$PREPUSH_DIR/b"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edited := slices.Clone(lines)
			if tc.value != "" {
				edited[at] = "bound=" + tc.value + strings.TrimPrefix(lines[at], "bound="+seconds)
			}
			if tc.after != "" {
				edited = slices.Insert(edited, at+1, tc.after)
			}
			if got, err := prepushCheckBound(strings.Join(edited, "\n")); err == nil && got == prepushStepStopBound {
				t.Errorf("prepush-check edited to %q reads as the constant's bound, %s; want it refused or read as another bound", edited[at:at+2], got)
			}
		})
	}
}

var (
	// prepushCheckDeclaration is prepush-check's declaration of the step's bound:
	// bound=<seconds> at the start of a line, then a blank or the line's end.
	prepushCheckDeclaration = regexp.MustCompile(`^bound=([0-9]+)(?:[ \t]|$)`)
	// prepushCheckName is the name bound, touching no letter, digit or _ of a longer name.
	prepushCheckName = regexp.MustCompile(`\bbound\b`)
	// prepushCheckArithmetic is an arithmetic expression of names, numbers, $, blanks and
	// + - * / %, which sets nothing unless it holds ++ or --.
	prepushCheckArithmetic = regexp.MustCompile(`^[A-Za-z0-9_$ \t+*/%-]*$`)
)

// prepushCheckBound is the step's bound as prepush-check declares it. The shell takes the last
// assignment of bound it runs, and an assignment has many forms: bound= anywhere on a line,
// after export, readonly, local or declare, let, (( )), = in $(( )), ${bound:=…}, and the name
// as an operand of read or for, which no pattern tells from prose. So the reader fails closed.
// It takes one declaration, prepushCheckDeclaration, and refuses every other mention of the
// name bound but those that cannot set it: on a comment line, in an echo's text
// (prepushCheckEchoesBound), and a read (prepushCheckReadsBound).
func prepushCheckBound(script string) (time.Duration, error) {
	var declared, unknown []string
	for n, line := range strings.Split(script, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		for _, at := range prepushCheckName.FindAllStringIndex(line, -1) {
			if m := prepushCheckDeclaration.FindStringSubmatch(line); at[0] == 0 && m != nil {
				declared = append(declared, m[1])
			} else if !prepushCheckReadsBound(line, at[0], at[1]) && !prepushCheckEchoesBound(line, at[0], at[1]) {
				unknown = append(unknown, fmt.Sprintf("line %d: %s", n+1, line))
				break
			}
		}
	}
	if len(unknown) > 0 {
		return 0, fmt.Errorf("prepush-check names bound where it may set it: not as bound=<seconds> at a line's start, on a comment line, in an echo's text, or as $bound, ${bound} or a read in $(( )):\n%s", strings.Join(unknown, "\n"))
	}
	if len(declared) != 1 {
		return 0, fmt.Errorf("prepush-check declares bound=<seconds> at a line's start %d times, want once", len(declared))
	}
	seconds, err := strconv.Atoi(declared[0])
	if err != nil {
		return 0, fmt.Errorf("prepush-check's bound=%s: %w", declared[0], err)
	}
	return time.Duration(seconds) * time.Second, nil
}

// prepushCheckReadsBound reports whether the name bound at line[start:end] is read and not set:
// $bound, ${bound}, or a name in an arithmetic expansion of names, numbers, blanks and + - * / %
// with no ++ or --, which sets nothing.
func prepushCheckReadsBound(line string, start, end int) bool {
	before, after := line[:start], line[end:]
	if strings.HasSuffix(before, "$") || strings.HasSuffix(before, "${") && strings.HasPrefix(after, "}") {
		return true
	}
	open, closing := strings.LastIndex(before, "$(("), strings.Index(after, "))")
	if open < 0 || closing < 0 || strings.Contains(before[open+len("$(("):], "))") {
		return false
	}
	expression := line[open+len("$((") : end+closing]
	return prepushCheckArithmetic.MatchString(expression) && !strings.Contains(expression, "++") && !strings.Contains(expression, "--")
}

// prepushCheckEchoesBound reports whether the name bound at line[start:end] is prose an echo
// prints: in the double-quoted text of an echo at a line's start or after || or &&, with no
// quote, backslash, backquote, $( or ${ between the text's start and the name, and the name
// followed by a blank, a comma, a full stop, a colon, a semicolon or the closing quote, so not
// by =.
func prepushCheckEchoesBound(line string, start, end int) bool {
	const echo = `echo "`
	open := strings.LastIndex(line[:start], echo)
	if open < 0 {
		return false
	}
	command, text := strings.TrimRight(line[:open], " \t"), line[open+len(echo):start]
	return (command == "" || strings.HasSuffix(command, "||") || strings.HasSuffix(command, "&&")) &&
		!strings.ContainsAny(text, "\"\\`") && !strings.Contains(text, "$(") && !strings.Contains(text, "${") &&
		end < len(line) && strings.IndexByte(" \t,.:;\"", line[end]) >= 0 && strings.Contains(line[end:], `"`)
}
