package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
}

type fakeOmp struct {
	dir, path, prefix, invocation string
}

func newFakeOmp(t *testing.T, plan ...string) fakeOmp {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o644) })
	if err := os.WriteFile(filepath.Join(dir, "plan"), []byte(strings.Join(plan, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	script := `#!/bin/sh
# A capability read takes no step of the load probe's plan.
if [ "$1" = --help ]; then
  echo "      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file"
  echo "      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it"
  exit 0
fi
dir=` + shellprefix.Literal(dir) + `
# held stands in for a process that hangs: it runs until a signal ends it, the test's cleanup
# writes release, or the test process is gone, and never ends on a timer of its own.
held() { while [ ! -e "$dir/release" ] && kill -0 ` + strconv.Itoa(os.Getpid()) + ` 2>/dev/null; do sleep 0.05; done; }
n=$(( $(cat "$dir/count" 2>/dev/null || echo 0) + 1 ))
# Renamed into place: the test reads this file while a later attempt writes it, and a plain
# redirection truncates before it writes, so the reader can see it empty.
echo "$n" >"$dir/count.$n" && mv "$dir/count.$n" "$dir/count"
# One argument a line: the probe's path is a temporary one, which can hold a space.
printf '%s\n' "$@" >"$dir/argv.$n"
env >"$dir/env.$n"
cp "$3" "$dir/probe.$n"
step=$(sed -n "${n}p" "$dir/plan")
[ -n "$step" ] || step=$(tail -n 1 "$dir/plan")
loaded=LEGION_LAUNCH_PROBE=loaded
case "$step" in
yes) echo "$loaded" >&2; exit 0 ;;
# A pass that also answers every task agent and skill Legion's role prompts name, and each such
# agent's model, as the daemon's own gate asks of a pane's Oh My Pi (prepare).
yes-resolved) printf '%b' "$loaded\n` + everyNameResolved() + `" >&2; exit 0 ;;
# A pass that takes its time, as Oh My Pi does on a loaded machine: longer than a budget of a
# second or two, and far inside the rig's.
yes-slowly) sleep 2; echo "$loaded" >&2; exit 0 ;;
# Answers, leaves a child holding the output pipe (held &), and exits. started holds when the kernel
# made this process (testexec.MarkStart's starttime, which no line of the process moves), and exited
# the moment just before its exit (testexec.MarkNow): between the two is the stand-in's own run.
yes-then-linger) ` + testexec.MarkStart(`"$dir/started"`) + `; echo "$loaded" >&2; held & echo $! >"$dir/lingering.pid"; ` + testexec.MarkNow(`"$dir/exited"`) + `; exit 0 ;;
# Oh My Pi has each name the prompts use but the skills.
yes-no-skills) printf '%b' "$loaded\n" >&2; echo "LEGION_PROMPT_SKILLS_MISSING=$LEGION_PROMPT_SKILLS" >&2; exit 0 ;;
yes-then-die) echo "$loaded" >&2; echo "database is locked" >&2; exit 1 ;;
yes-then-killed) echo "$loaded" >&2; kill -KILL $$ ;;
silent) exit 0 ;;
denied) echo "secrets: ANTHROPIC_API_KEY was denied" >&2; exit 3 ;;
denied-then-killed) echo "secrets: ANTHROPIC_API_KEY was denied" >&2; kill -KILL $$ ;;
# Writes that attempt n's stand-in hangs, the fact a row's budget passes at (hangsUnderFacts).
hang) : >"$dir/hanging.$n"; held; exit 0 ;;
esac
`
	path := filepath.Join(dir, "omp")
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write the fake omp: %v", err)
	}
	prefixDir := filepath.Join(dir, "q dir", "it's")
	if err := os.MkdirAll(prefixDir, 0o755); err != nil {
		t.Fatalf("make the launch-prefix directory: %v", err)
	}
	prefix := filepath.Join(prefixDir, "launch-prefix")
	if err := execfile.Write(prefix, []byte("#!/bin/sh\necho prefixed >"+shellprefix.Literal(filepath.Join(dir, "prefixed"))+"\nexec \"$@\"\n"), 0o755); err != nil {
		t.Fatalf("write the launch prefix: %v", err)
	}
	return fakeOmp{dir: dir, path: path, prefix: prefix, invocation: shellprefix.Word(path)}
}

func everyNameResolved() string {
	var answer strings.Builder
	for _, kind := range promptrefs.Kinds {
		answer.WriteString(kind.Variable() + `=resolved\n`)
	}
	return answer.String() + agentModelsResolved + `\n`
}

func (f fakeOmp) attempts(t *testing.T) int {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "count"))
	if errors.Is(err, os.ErrNotExist) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the attempt count: %v", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatalf("parse the attempt count: %v", err)
	}
	return n
}

func (f fakeOmp) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

func gateUnder(t *testing.T, f fakeOmp) (ompGate, *bytes.Buffer) {
	t.Helper()
	home := t.TempDir()
	var logged bytes.Buffer
	return ompGate{
		env: map[string]string{
			"HOME": home, "OMP_PROFILE": "gate", "PATH": os.Getenv("PATH"),
			"XDG_DATA_HOME": filepath.Join(home, ".local", "share"),
		},
		workDir:    t.TempDir(),
		invocation: f.invocation,
		prefix:     []string{f.prefix},
		timeout:    answerBudget,
		retry:      bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 40 * time.Millisecond},
		log:        slog.New(slog.NewTextHandler(&logged, nil)),
	}, &logged
}

func TestAProbeAttemptRunsUnderTheGatesTimeout(t *testing.T) {
	t.Parallel()
	const timeout = 7 * time.Second
	before := time.Now()
	attempt, cancel := ompGate{timeout: timeout}.budget(context.Background())
	defer cancel()
	after := time.Now()

	deadline, ok := attempt.Deadline()
	if !ok || deadline.Before(before.Add(timeout)) || deadline.After(after.Add(timeout)) {
		t.Fatalf("the attempt's deadline is %s (one set: %t), want %s after the call, between %s and %s",
			deadline.Format(time.RFC3339Nano), ok, timeout, before.Add(timeout).Format(time.RFC3339Nano), after.Add(timeout).Format(time.RFC3339Nano))
	}
}

func TestTheLaunchProbeRunsWhatAPaneRunsAndPassesOnTheLoadedMarker(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	f := newFakeOmp(t, "yes")
	gate, logged := gateUnder(t, f)
	t.Setenv("LEGION_DAEMON_ONLY_SECRET", "the daemon's own")

	if err := gate.verify(context.Background()); err != nil {
		t.Fatalf("the gate refused an Oh My Pi that starts: %v", err)
	}

	for _, want := range []string{"boot gate: Oh My Pi starts, and finds each skill and task agent that the prompts of the roles name", `looked="in a pane of OMP profile gate"`} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the gate's log lacks %q:\n%s", want, logged.String())
		}
	}

	if n := f.attempts(t); n != 1 {
		t.Fatalf("Oh My Pi ran %d times, want once", n)
	}
	argv := strings.Split(strings.TrimSuffix(f.read(t, "argv.1"), "\n"), "\n")
	if len(argv) != 4 || argv[0] != "models" || argv[1] != "--extension" || argv[3] != "--json" {
		t.Errorf("omp argv = %q, want models --extension <probe> --json", argv)
	}
	if got := f.read(t, "probe.1"); got != string(promptNamesProbe) {
		t.Errorf("omp was handed %q, want the embedded probe", got)
	}
	if _, err := os.Stat(argv[2]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the probe file %s outlived the probe: %v", argv[2], err)
	}
	if f.read(t, "prefixed") == "" {
		t.Error("the probe did not run through the launch prefix")
	}
	env := envlisting.Vars(f.read(t, "env.1"))
	for name, value := range gate.env {
		if got, set := env[name]; name != "PATH" && (!set || got != value) {
			t.Errorf("the probe's environment lacks the pane's %s=%s", name, value)
		}
	}
	if _, set := env["LEGION_DAEMON_ONLY_SECRET"]; set {
		t.Error("the probe ran with a variable of the daemon's own environment")
	}
}

func TestTheLaunchProbePassesOnTheFirstAttemptEvenWhenALingeringChildHoldsTheOutputPipe(t *testing.T) {
	t.Parallel()
	const gateBound = 10 * time.Second
	f := newFakeOmp(t, "yes-then-linger")
	gate, _ := gateUnder(t, f)
	gate.retry.Attempts = 1
	gate.timeout = 10 * time.Second
	t.Cleanup(func() { killPIDFile(t, filepath.Join(f.dir, "lingering.pid")) })

	called := testexec.SinceBoot(t)
	if err := gate.verify(testwait.Context(t)); err != nil {
		t.Fatalf("the gate refused an Oh My Pi that answered before a lingering child outlived it: %v", err)
	}
	returned := testexec.SinceBoot(t)

	if n := f.attempts(t); n != 1 {
		t.Fatalf("Oh My Pi ran %d times, want once: a lingering descendant is not a reason to retry an answer already given", n)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(f.read(t, "lingering.pid")))
	if err != nil {
		t.Fatalf("read the lingering child's PID: %v", err)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Errorf("the lingering child (PID %d) was gone when the gate returned (%v): the gate waited for it to close the probe's output pipe", pid, err)
	}
	began := testexec.StartedAfter(t, filepath.Join(f.dir, "started"), called)
	exited, err := testexec.ReadNowMark(filepath.Join(f.dir, "exited"))
	if err != nil {
		t.Fatalf("read when the fake Oh My Pi exited: %v", err)
	}
	held := procgroup.WaitDelayNow()
	if own := began + (returned - exited) - held; own > gateBound {
		t.Errorf("the gate spent %s of its own on an attempt whose Oh My Pi answered at once, past main's %s: %s from the call to Oh My Pi's start, and %s from its exit to the pass, less the %s os/exec holds the lingering child's pipe (procgroup.WaitDelay): the probe stayed on after Oh My Pi answered, or the gate held the pass after the run",
			own, gateBound, began, returned-exited, held)
	} else {
		t.Logf("the gate spent %s of its own on an attempt whose Oh My Pi answered at once, against main's %s: %s from the call to Oh My Pi's start, and %s from its exit to the pass, less the %s os/exec holds the lingering child's pipe (procgroup.WaitDelay)",
			own, gateBound, began, returned-exited, held)
	}
}

func TestAProbeThatExitsWithinItsBudgetIsNotCutOffByAChildHoldingItsPipePastIt(t *testing.T) {
	t.Parallel()
	pidFile := filepath.Join(t.TempDir(), "lingering.pid")
	t.Cleanup(func() { killPIDFile(t, pidFile) })
	gate := ompGate{env: map[string]string{"PATH": os.Getenv("PATH")}, workDir: t.TempDir(), timeout: procgroup.WaitDelay - 100*time.Millisecond}

	r, err := gate.run(context.Background(), `echo answered >&2; sleep 30 & echo $! >"$1"; exit 0`, pidFile)

	if err != nil {
		t.Fatalf("run = %v, want the probe's own exit", err)
	}
	if r.elapsed < gate.timeout {
		t.Fatalf("the run returned after %s, inside its %s budget: nothing held the pipe past the deadline, so this run proves nothing", r.elapsed, gate.timeout)
	}
	if r.timedOut || r.exit != 0 || !strings.Contains(r.stderr, "answered") {
		t.Errorf("run = exit %d, timed out %t, stderr %q after %s; want exit 0, not timed out, and the answer: the probe exited on its own inside its %s budget",
			r.exit, r.timedOut, r.stderr, r.elapsed, gate.timeout)
	}
}

const cutRunMargin = procgroup.StopGrace + procgroup.WaitDelay + time.Second

func killPIDFile(t *testing.T, pidFile string) {
	t.Helper()
	if pid := pidIn(pidFile); pid > 0 {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

func TestABudgetThatPassesWhileTheProbeRunsStopsItsWholeGroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	leader, child := filepath.Join(dir, "leader"), filepath.Join(dir, "child")
	release, held := filepath.Join(dir, "release"), filepath.Join(dir, "held")
	t.Cleanup(func() {
		_ = os.WriteFile(held, nil, 0o644)
		killPIDFile(t, child)
	})
	within := testwait.Bounded(t, answerBudget, cutRunMargin)
	until := time.Now().Add(within)
	gate := ompGate{env: map[string]string{"PATH": os.Getenv("PATH")}, workDir: t.TempDir(), timeout: answerBudget}
	type watched struct{ passed, leaderEnded bool }
	saw := make(chan watched, 1)
	gate.expire = func(ctx context.Context) (context.Context, context.CancelFunc) {
		attempt, pass, cancel := testwait.StandInDeadline(ctx)
		go func() {
			var w watched
			if w.passed = testwait.Holds(time.Until(until), testwait.Poll, func() bool { return pidIn(leader) > 0 && pidIn(child) > 0 }); w.passed {
				pass(context.DeadlineExceeded)
				pid := pidIn(leader)
				w.leaderEnded = testwait.Holds(time.Until(until), testwait.Poll, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
			}
			if err := os.WriteFile(release, nil, 0o644); err != nil {
				t.Errorf("write the release: %v", err)
			}
			saw <- w
		}()
		return attempt, cancel
	}

	r, err := gate.run(context.Background(), `echo $$ >"$1"; (while [ ! -e "$4" ] && kill -0 "$5" 2>/dev/null; do sleep 0.01; done) & echo $! >"$2"; while [ ! -e "$3" ] && kill -0 "$5" 2>/dev/null; do sleep 0.01; done; exit 0`, leader, child, release, held, strconv.Itoa(os.Getpid()))
	w := <-saw

	if !w.passed {
		t.Fatalf("the probe did not start its child within the row's %s bound, so its budget never passed (run = %v, exit %d, stderr %q after %s)", within, err, r.exit, r.stderr, r.elapsed)
	}
	if err != nil {
		t.Fatalf("run = %v, want the budget's kill", err)
	}
	if !r.timedOut {
		t.Fatalf("run = exit %d, timed out false, stderr %q after %s, the leader seen to end before its release: %t; want a kill: the budget passed while the probe ran",
			r.exit, r.stderr, r.elapsed, w.leaderEnded)
	}
	pid := pidIn(child)
	if !testwait.Holds(time.Until(until), testwait.Poll, func() bool { return processEnded(t, pid) }) {
		t.Errorf("the child the probe left in its group (PID %d) still ran at the end of the row's %s bound, after the run's kill: the budget's stop did not reach the group", pid, within)
	}
}

func pidIn(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil || !strings.HasSuffix(string(raw), "\n") {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

func processEnded(t testing.TB, pid int) bool {
	t.Helper()
	if pid <= 0 {
		return false
	}
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	stat := filepath.Join("/proc", strconv.Itoa(pid), "stat")
	body, err := os.ReadFile(stat)
	if err != nil {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return true
		}
		t.Fatalf("%s cannot be read (%v) for process %d, which kill still finds: this row reads from /proc whether a process that answers kill has exited", stat, err, pid)
	}
	_, after, ok := strings.Cut(string(body), ") ")
	return ok && strings.HasPrefix(after, "Z")
}

func TestTheLaunchProbeRefusesAnOhMyPiThatLoadsNoExtension(t *testing.T) {
	t.Parallel()
	f := newFakeOmp(t, "silent")
	gate, _ := gateUnder(t, f)

	err := gate.verify(testwait.Context(t))

	want := "the OMP launch command " + strconv.Quote(filepath.Base(f.prefix)+" "+f.invocation) + " loaded no extension that --extension names"
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	if n := f.attempts(t); n != 1 {
		t.Errorf("Oh My Pi ran %d times for a definitive answer, want once", n)
	}
}

func TestTheLaunchProbeRefusesASkillOhMyPiDoesNotFind(t *testing.T) {
	t.Parallel()
	f := newFakeOmp(t, "yes-no-skills")
	gate, _ := gateUnder(t, f)
	gate.roleReferences = promptrefs.New()
	gate.roleReferences.Text("roles/implementer.md", []byte("Read skill://using-dispatch before you file anything.\n"))

	err := gate.verify(context.Background())

	if err == nil || !strings.Contains(err.Error(), "Oh My Pi, in a pane of OMP profile gate, finds no skill using-dispatch (loaded by roles/implementer.md)") {
		t.Fatalf("err = %v, want the refusal naming the skill, its prompt and the profile", err)
	}
	if n := f.attempts(t); n != 1 {
		t.Errorf("Oh My Pi ran %d times for a definitive answer, want once", n)
	}
}

func TestTheLaunchProbeRefusesALaunchThatFailsBeforeOhMyPi(t *testing.T) {
	t.Parallel()
	for step, ending := range map[string]string{"denied": "(exit 3)", "denied-then-killed": "(signal: killed)"} {
		t.Run(step, func(t *testing.T) {
			f := newFakeOmp(t, step)
			gate, _ := gateUnder(t, f)

			err := gate.verify(context.Background())

			if err == nil {
				t.Fatal("the gate passed a launch that failed")
			}
			for _, want := range []string{"OMP launch probe failed " + ending + " for launch command", strconv.Quote(filepath.Base(f.prefix) + " " + f.invocation), "secrets: ANTHROPIC_API_KEY was denied"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal does not say %q: %v", want, err)
				}
			}
			if got := strings.TrimSpace(f.read(t, "prefixed")); got != "prefixed" {
				t.Errorf("the launch prefix wrote %q, want %q", got, "prefixed")
			}
			if n := f.attempts(t); n != 1 {
				t.Errorf("Oh My Pi ran %d times for a definitive failure, want once", n)
			}
		})
	}
}

func TestTheLaunchProbeQuotesNoWordOfTheLaunchPrefix(t *testing.T) {
	t.Parallel()
	const argument, value = "madeUpPrefixArgument0123", "madeUpPrefixValue0123"
	f := newFakeOmp(t, "yes")
	gate, _ := gateUnder(t, f)
	echoing := filepath.Join(t.TempDir(), "echoing-prefix")
	script := "#!/bin/sh\necho \"$0: proxy refused $1, and again:$1; token ${2#*=} rejected\" >&2\nexit 3\n"
	if err := execfile.Write(echoing, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	gate.prefix = []string{echoing, argument, "OMP_TOKEN=" + value}

	err := gate.verify(context.Background())

	if err == nil {
		t.Fatal("the gate passed a launch whose prefix failed")
	}
	for _, want := range []string{"for launch command " + strconv.Quote("echoing-prefix (2 arguments, not shown) "+f.invocation),
		"<prefix word 0>: proxy refused <prefix word 1>, and again:<prefix word 1>; token <prefix word 2> rejected"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	for _, secret := range []string{argument, value} {
		for i := 0; i+10 <= len(secret); i++ {
			if strings.Contains(err.Error(), secret[i:i+10]) {
				t.Fatalf("the refusal %v holds %q of the prefix's words", err, secret[i:i+10])
			}
		}
	}
}

func TestTheLaunchProbeRetriesWhatSaysNothingAboutTheNames(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"yes-then-die", "yes-then-killed"} {
		t.Run(step, func(t *testing.T) {
			f := newFakeOmp(t, step, step, "yes-slowly", "yes")
			gate, logged := gateUnder(t, f)

			if err := gate.verify(context.Background()); err != nil {
				t.Fatalf("the gate refused after transient failures: %v", err)
			}
			if n := f.attempts(t); n != 3 {
				t.Errorf("Oh My Pi ran %d times, want two transient failures and a pass", n)
			}
			if got := strings.Count(logged.String(), "failed transiently"); got != 2 {
				t.Errorf("the gate logged %d transient failures, want 2:\n%s", got, logged.String())
			}
		})
	}
}

func TestTheLaunchProbeGivesUpOnAProbeCutOffEveryTime(t *testing.T) {
	t.Parallel()
	plan := []string{"hang"}
	t.Run("on the gate's own clock", func(t *testing.T) {
		f := newFakeOmp(t, plan...)
		gate, logged := gateUnder(t, f)
		hangsUnder(&gate, plan, 3)

		err := gate.verify(testwait.Context(t))

		for _, want := range []string{"never completed within its retry budget (3 attempts)", "timed out after " + hangBudget.String()} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to say %q", err, want)
			}
		}
		if n := f.attempts(t); n > 3 {
			t.Errorf("Oh My Pi ran %d times, more than the 3 attempts of the retry budget", n)
		}
		if got := strings.Count(logged.String(), "failed transiently"); got != 2 {
			t.Errorf("the gate logged %d transient failures, want 2 before it gave up:\n%s", got, logged.String())
		}
	})
	t.Run("once its stand-in hangs", func(t *testing.T) {
		f := newFakeOmp(t, plan...)
		gate, logged := gateUnder(t, f)
		hangsUnderFacts(t, &gate, plan, 3, func(n int) string { return filepath.Join(f.dir, "hanging."+strconv.Itoa(n)) })

		err := gate.verify(context.Background())

		for _, want := range []string{"never completed within its retry budget (3 attempts)", "timed out after " + answerBudget.String()} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to say %q", err, want)
			}
		}
		if n := f.attempts(t); n != 3 {
			t.Errorf("Oh My Pi ran %d times, want the 3 attempts of the retry budget", n)
		}
		if got := strings.Count(logged.String(), "failed transiently"); got != 2 {
			t.Errorf("the gate logged %d transient failures, want 2 before it gave up:\n%s", got, logged.String())
		}
	})
}

func TestTheLaunchProbeStopsWithTheDaemon(t *testing.T) {
	t.Parallel()
	f := newFakeOmp(t, "hang")
	gate, _ := gateUnder(t, f)
	gate.timeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		defer cancel()
		testwait.Holds(30*time.Second, testwait.Poll, func() bool {
			raw, err := os.ReadFile(filepath.Join(f.dir, "count"))
			return err == nil && strings.TrimSpace(string(raw)) == "1"
		})
	}()

	started := time.Now()
	err := gate.verify(ctx)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the daemon's cancellation", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("the gate took %s to stop", elapsed)
	}
	if n := f.attempts(t); n != 1 {
		t.Errorf("Oh My Pi ran %d times, want the one the stop interrupted", n)
	}
}

func TestRunGatesOhMyPiUnderThePaneEnvironmentBeforeItBoots(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	for _, testCase := range []struct {
		name, step, want string
		before           bool
	}{
		{"no extension loaded", "silent", "loaded no extension that --extension names", false},
		{"stopped while the probe runs", "hang", "", false},
		{"stopped before the gate's first probe", "hang", "", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			cfg := testConfig(t)
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("OMP_PROFILE", "gate")
			f := newFakeOmp(t, testCase.step)
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.runtime = nil
			o.getenv = func(name string) string {
				if name == "LEGION_OMP_PATH" {
					return f.path
				}
				return ""
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stopped := make(chan bool, 1)
			bound := testwait.Bounded(t, answerBudget, cutRunMargin)
			switch {
			case testCase.before:
				cancel()
				stopped <- true
			case testCase.want == "":
				go func() {
					defer cancel()
					stopped <- testwait.Holds(bound, testwait.Poll, func() bool {
						_, err := os.Stat(filepath.Join(f.dir, "hanging.1"))
						return err == nil
					})
				}()
			}

			var logged bytes.Buffer
			started := time.Now()
			err := run(ctx, cfg, slog.New(slog.NewTextHandler(&logged, nil)), bootEnviron(cfg, o))
			elapsed := time.Since(started)

			if testCase.before {
				if !strings.Contains(logged.String(), "legion daemon stopped before its boot gate passed") {
					t.Errorf("run, stopped before its gate's first probe, did not log that it stopped before its boot gate passed (run = %v):\n%s", err, logged.String())
				}
				if n := f.attempts(t); n != 0 {
					t.Errorf("Oh My Pi ran %d times for a gate whose context had ended before its first probe, want none", n)
				}
			}
			if testCase.want == "" {
				if !<-stopped {
					t.Fatalf("the gate's probe did not hang within %s, so the stop landed on no probe (run = %v)", bound, err)
				}
				if err != nil {
					t.Fatalf("run stopped during its gate = %v, want a clean stop", err)
				}
				if elapsed >= cfg.SlowCommandTimeout {
					t.Fatalf("run took %s to stop, its probe's whole %s attempt budget: the stop did not end the probe", elapsed, cfg.SlowCommandTimeout)
				}
			}
			if testCase.want != "" && (err == nil || !strings.Contains(err.Error(), testCase.want)) {
				t.Fatalf("run = %v, want the gate's refusal naming %q", err, testCase.want)
			}
			if count, _ := boots(t, cfg); count != 0 {
				t.Fatalf("boots after a start the gate did not pass = %d, want 0", count)
			}
		})
	}
}

func TestTheTmuxGateAsksForWhatTheRolePromptsName(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	cfg := testConfig(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OMP_PROFILE", "gate")
	f := newFakeOmp(t, "silent")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.runtime = nil
	o.getenv = func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return ""
	}

	if err := run(context.Background(), cfg, quietLogger(), bootEnviron(cfg, o)); err == nil {
		t.Fatal("run passed the gate, want the refusal of an Oh My Pi that loads no extension")
	}
	asked := envlisting.Vars(f.read(t, "env.1"))
	references := prompts.RoleReferences()
	for variable, kind := range map[string]promptrefs.Kind{"LEGION_PROMPT_AGENTS": promptrefs.TaskAgents, "LEGION_PROMPT_SKILLS": promptrefs.Skills} {
		want := strings.Join(slices.Sorted(maps.Keys(references[kind])), ",")
		if got, ok := asked[variable]; got != want || ok != (want != "") {
			t.Errorf("the load probe was asked for %s=%q (set: %t), want %q, the role prompts' names", variable, got, ok, want)
		}
	}
}

func TestTheGateProbesWithTheProviderKeysAPaneGets(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	cfg := testConfig(t)
	cfg.ProviderKeys = []config.ProviderKey{{Env: "GEMINI_API_KEY", Secret: "GEMINI_API_KEY_TESTS"}}
	stub := t.TempDir()
	secrets := `#!/bin/sh
case "$2:$3" in
  GEMINI_API_KEY_TESTS:--no-request) echo '{"key":"GEMINI_API_KEY_TESTS","tier":"agent"}' ;;
  GEMINI_API_KEY_TESTS:--value) printf 'the-provider-key\n' ;;
  *) exit 99 ;;
esac
`
	if err := execfile.Write(filepath.Join(stub, "secrets"), []byte(secrets), 0o755); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("OMP_PROFILE", "gate")
	t.Setenv("PATH", stub+":"+os.Getenv("PATH"))
	t.Setenv("GEMINI_API_KEY", "the-daemons-own")
	f := newFakeOmp(t, "silent")
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.runtime = nil
	o.getenv = func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return ""
	}

	if err := run(context.Background(), cfg, quietLogger(), bootEnviron(cfg, o)); err == nil || !strings.Contains(err.Error(), "loaded no extension that --extension names") {
		t.Fatalf("run = %v, want the gate's refusal", err)
	}
	var got []string
	for _, line := range strings.Split(f.read(t, "env.1"), "\n") {
		if strings.HasPrefix(line, "GEMINI_API_KEY=") {
			got = append(got, line)
		}
	}
	if want := []string{"GEMINI_API_KEY=the-provider-key"}; !slices.Equal(got, want) {
		t.Errorf("the probe ran with %q, want %q: the provider key, as a pane's shim exports it", got, want)
	}
}

func TestTheGateTakesNoOverlayFromTheHomesEnvFile(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	home := filepath.Join(testbin.OMPDirForChild(t), "home")
	testbin.OMPHome(t, omp, home)
	const planted = 77
	overlay := filepath.Join(home, "planted.yml")
	for file, content := range map[string]string{
		overlay:                     fmt.Sprintf("retry:\n  maxRetries: %d\n", planted),
		filepath.Join(home, ".env"): "PI_CONFIG_FILES=" + overlay + "\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	maxRetries := func(env []string) int { return testbin.OMPSetting[int](t, omp, t.TempDir(), env, "retry.maxRetries") }
	for name, block := range map[string]*config.Tmux{"no tmux block": nil, "a block with no overlay": {}} {
		env, err := gateEnvironment(testbin.OMPEnviron(home), "", block, paneuser.Account{})
		if err != nil {
			t.Fatal(err)
		}
		if got := maxRetries(environPairs(env)); got == planted {
			t.Errorf("%s: the gate reads retry.maxRetries %d from the file that ~/.env names, which no pane loads", name, got)
		}
		env["PI_CONFIG_FILES"] = ""
		if got := maxRetries(environPairs(env)); got != planted {
			t.Fatalf("%s: with an empty list retry.maxRetries is %d, want the %d that ~/.env plants, or this test shows nothing", name, got, planted)
		}
	}
}

func TestTheGateIsToldTheOperatorsSpendAttributesAlone(t *testing.T) {
	t.Parallel()
	const operator = "acme.project=legion,acme.lane=legion-infra,acme.credential=gateway,acme.person=sami@example.com"
	block := &config.Tmux{PaneEnv: map[string]string{runtime.SpendAttributesVariable: operator}}
	env, err := gateEnvironment([]string{"HOME=" + t.TempDir()}, "", block, paneuser.Account{})
	if err != nil {
		t.Fatal(err)
	}
	value, ok := env[runtime.SpendAttributesVariable]
	if !ok || value != operator {
		t.Errorf("the gate is told %s = %q (set %v), want the operator's own %q", runtime.SpendAttributesVariable, value, ok, operator)
	}
	if strings.Contains(value, runtime.SpendIssueAttribute) || strings.Contains(value, runtime.SpendRoleAttribute) {
		t.Errorf("the gate is told %s = %q, want no %s and no %s: the probe serves no issue and runs in no role",
			runtime.SpendAttributesVariable, value, runtime.SpendIssueAttribute, runtime.SpendRoleAttribute)
	}
	bare, err := gateEnvironment([]string{"HOME=" + t.TempDir()}, "", nil, paneuser.Account{})
	if err != nil {
		t.Fatal(err)
	}
	if value, ok := bare[runtime.SpendAttributesVariable]; ok {
		t.Errorf("a gate under no operator attributes is told %s = %q, want no such variable", runtime.SpendAttributesVariable, value)
	}
}

type theHelpersWork struct {
	t       *testing.T
	mu      sync.Mutex
	ops     []string
	gateEnv map[string]string
	dirs    []string
	envs    []map[string]string
}

var _ paneuser.Switch = (*theHelpersWork)(nil)

func (h *theHelpersWork) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	raw, err := json.Marshal(request)
	if err != nil {
		return err
	}
	h.mu.Lock()
	h.ops = append(h.ops, op)
	h.mu.Unlock()
	switch op {
	case paneuser.OpGate:
		return h.gate(ctx, raw, answer)
	case paneuser.OpRun:
		return h.run(ctx, raw, answer)
	}
	return fmt.Errorf("this stand-in helper makes no op %q", op)
}

func (h *theHelpersWork) gate(ctx context.Context, raw []byte, answer func(line []byte) error) error {
	var asked paneuser.GateRequest
	if err := json.Unmarshal(raw, &asked); err != nil {
		return err
	}
	h.mu.Lock()
	h.gateEnv = asked.Env
	h.mu.Unlock()
	done := paneuser.ActLine{Kind: paneuser.LineDone}
	var said bytes.Buffer
	if err := VerifyBootGate(ctx, asked, slog.New(slog.NewTextHandler(&said, nil))); err != nil {
		done.Error = err.Error()
	}
	logged := strings.Split(strings.TrimSpace(said.String()), "\n")
	for _, line := range logged {
		if line == "" {
			continue
		}
		if err := h.say(paneuser.ActLine{Kind: paneuser.LineLog, Text: line}, answer); err != nil {
			return err
		}
	}
	return h.say(done, answer)
}

func (h *theHelpersWork) run(ctx context.Context, raw []byte, answer func(line []byte) error) error {
	var asked paneuser.RunRequest
	if err := json.Unmarshal(raw, &asked); err != nil {
		return err
	}
	h.mu.Lock()
	h.dirs, h.envs = append(h.dirs, asked.Dir), append(h.envs, asked.Env)
	h.mu.Unlock()
	cmd := exec.CommandContext(ctx, asked.Argv[0], asked.Argv[1:]...)
	cmd.Dir = asked.Dir
	cmd.Env = os.Environ()
	for _, name := range slices.Sorted(maps.Keys(asked.Env)) {
		cmd.Env = append(cmd.Env, name+"="+asked.Env[name])
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	ran := paneuser.RunAnswer{Exit: -1}
	if err := cmd.Run(); err != nil && cmd.ProcessState == nil {
		ran.Error = err.Error()
	} else {
		ran.Exit = cmd.ProcessState.ExitCode()
	}
	ran.Stdout, ran.Stderr = stdout.String(), stderr.String()
	return h.say(ran, answer)
}

func (h *theHelpersWork) say(line any, answer func(line []byte) error) error {
	raw, err := json.Marshal(line)
	if err != nil {
		h.t.Fatalf("the stand-in helper's answer: %v", err)
	}
	return answer(raw)
}

func (h *theHelpersWork) took() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ops)
}

func TestTheBootGateRunsOhMyPiThroughTheSwitch(t *testing.T) {
	t.Parallel()

	t.Run("the request carries the whole gate, which the helper runs and passes", func(t *testing.T) {
		t.Parallel()
		f := newFakeOmp(t, "yes")
		gate, logged := gateUnder(t, f)
		helper := &theHelpersWork{t: t}
		gate.pane = paneUserOf(t, rigPaneUser, helper)

		if err := gate.verify(context.Background()); err != nil {
			t.Fatalf("the gate as the pane user refused an Oh My Pi that starts: %v", err)
		}
		if took := helper.took(); !slices.Equal(took, []string{paneuser.OpGate}) {
			t.Errorf("the daemon sent %q, want the one gate op", took)
		}
		if n := f.attempts(t); n != 1 {
			t.Errorf("Oh My Pi ran %d times, want the one run of the gate in the helper", n)
		}
		if want := "boot gate: Oh My Pi starts, and finds each skill and task agent that the prompts of the roles name"; !strings.Contains(logged.String(), want) {
			t.Errorf("the daemon's log lacks what the gate logged in the helper (%q):\n%s", want, logged.String())
		}
	})

	t.Run("a capability read's Oh My Pi runs through the switch", func(t *testing.T) {
		t.Parallel()
		helper := &theHelpersWork{t: t}
		bin, where := t.TempDir(), t.TempDir()
		omp := filepath.Join(bin, "omp")
		if err := execfile.Write(omp, []byte("#!/bin/sh\necho '{\"value\":true}'\npwd >&2\necho \"$PI_CONFIG_FILES\" >&2\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		overlay := filepath.Join(t.TempDir(), "overlay.yml")
		if err := os.WriteFile(overlay, []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		image := capabilities.Image{
			Launch: shellprefix.Word(omp), Env: []string{"PATH=" + os.Getenv("PATH"), "PI_CONFIG_FILES=" + overlay},
			WorkDir: where, PaneUser: paneUserOf(t, rigPaneUser, helper),
		}

		state, err := capabilities.ReadModelFallback(context.Background(), image)
		if err != nil || state != bootprobe.ModelFallbackOn {
			t.Fatalf("the model-fallback read = %q, %v; want %q", state, err, bootprobe.ModelFallbackOn)
		}
		if took := helper.took(); !slices.Equal(took, []string{paneuser.OpRun}) {
			t.Errorf("the daemon sent %q, want the one run op", took)
		}
		if !slices.Equal(helper.dirs, []string{where}) {
			t.Errorf("the run stood in %q, want the directory the daemon named, %s", helper.dirs, where)
		}
		if got := helper.envs[0]["PI_CONFIG_FILES"]; got != overlay {
			t.Errorf("the run was told PI_CONFIG_FILES=%q, want the gate environment's %s", got, overlay)
		}
	})

	t.Run("the gate and the capability reads run under the pane user's own home", func(t *testing.T) {
		t.Parallel()
		helper := &theHelpersWork{t: t}
		daemonHome, where := t.TempDir(), t.TempDir()
		account := paneuser.Account{Name: "legion-pane", UID: 4242, GID: 4242, Home: t.TempDir()}
		daemons := []string{
			"HOME=" + daemonHome,
			"USER=legion-daemon",
			"LOGNAME=legion-daemon",
			"XDG_DATA_HOME=" + filepath.Join(daemonHome, ".local", "share"),
			"XDG_CONFIG_HOME=" + filepath.Join(daemonHome, ".config"),
			"TMPDIR=" + filepath.Join(daemonHome, "tmp"),
			"PATH=" + os.Getenv("PATH"),
		}
		env, err := gateEnvironment(daemons, "", nil, account)
		if err != nil {
			t.Fatal(err)
		}
		omp := filepath.Join(t.TempDir(), "omp")
		if err := execfile.Write(omp, []byte("#!/bin/sh\necho '{\"value\":true}'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		pane := paneUserOf(t, account, helper)
		gate := ompGate{
			env: env, workDir: where, invocation: shellprefix.Word(omp),
			timeout: time.Minute, log: quietLogger(), pane: pane,
		}
		image := capabilities.Image{Launch: shellprefix.Word(omp), Env: environPairs(env), WorkDir: where, PaneUser: pane}

		if err := gate.verify(context.Background()); err == nil || !strings.Contains(err.Error(), "loaded no extension") {
			t.Errorf("the gate over a stand-in that loads no extension = %v, want its refusal: the helper ran it", err)
		}
		if state, err := capabilities.ReadModelFallback(context.Background(), image); err != nil || state != bootprobe.ModelFallbackOn {
			t.Fatalf("the model-fallback read = %q, %v; want %q", state, err, bootprobe.ModelFallbackOn)
		}

		for what, given := range map[string]map[string]string{"the gate": helper.gateEnv, "the capability read": helper.envs[0]} {
			for name, want := range map[string]string{"HOME": account.Home, "USER": account.Name, "LOGNAME": account.Name} {
				if got := given[name]; got != want {
					t.Errorf("%s was told %s=%q, want the pane user's own %q", what, name, got, want)
				}
			}
			for name := range given {
				if strings.HasPrefix(name, "XDG_") || name == "TMPDIR" {
					t.Errorf("%s was told %s, which names a directory of the daemon's own account", what, name)
				}
			}
		}
	})
}
