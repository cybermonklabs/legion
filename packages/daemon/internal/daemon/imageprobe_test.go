package daemon

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/envlisting"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type imageOmp struct{ dir, invocation string }

func newImageOmp(t *testing.T, agents, names, session []string) imageOmp {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o644) })
	for kind, plan := range map[string][]string{"agents": agents, "names": names, "session": session} {
		if err := os.WriteFile(filepath.Join(dir, kind+".plan"), []byte(strings.Join(plan, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write the %s plan: %v", kind, err)
		}
	}
	script := `#!/bin/sh
dir=` + shellprefix.Literal(dir) + `
# held stands in for a process that hangs: it runs until a signal ends it, the test's cleanup
# writes release, or the test process is gone, and never ends on a timer of its own.
held() { while [ ! -e "$dir/release" ] && kill -0 ` + strconv.Itoa(os.Getpid()) + ` 2>/dev/null; do sleep 0.05; done; }
case "$*" in
"models --no-extensions --extension "*" --json") kind=agents ;;
"models --extension "*" --json") kind=names ;;
"--mode rpc --no-session --no-extensions --no-skills --no-rules --no-lsp --no-tools") kind=session ;;
*) echo "fake omp: unexpected argv: $*" >&2; exit 64 ;;
esac
n=$(( $(cat "$dir/$kind.count" 2>/dev/null || echo 0) + 1 ))
echo "$n" >"$dir/$kind.count"
echo "$kind" >>"$dir/calls"
# Each argument ends with a NUL byte: the probe's path is a temporary one, which can
# hold a space, and an argument can hold a newline, which no path or flag holds.
printf '%s\0' "$@" >"$dir/$kind.argv.$n"
env >"$dir/$kind.env.$n"
step=$(sed -n "${n}p" "$dir/$kind.plan")
[ -n "$step" ] || step=$(tail -n 1 "$dir/$kind.plan")
case "$kind:$step" in
agents:available) echo LEGION_OMP_AGENTS=available >&2; exit 0 ;;
agents:missing) echo LEGION_OMP_AGENTS=missing >&2; exit 0 ;;
agents:silent) exit 0 ;;
agents:available-then-die) echo LEGION_OMP_AGENTS=available >&2; echo "database is locked" >&2; exit 1 ;;
# A pass that takes its time, as Oh My Pi does on a loaded machine: longer than a budget of a
# second or two, and far inside the rig's.
agents:available-slowly) sleep 2; echo LEGION_OMP_AGENTS=available >&2; exit 0 ;;
# Answers, then hangs (held), so the budget cuts it only after the answer.
agents:missing-then-hang) echo LEGION_OMP_AGENTS=missing >&2; held; exit 0 ;;
names:yes) echo LEGION_LAUNCH_PROBE=loaded >&2; exit 0 ;;
names:silent) exit 0 ;;
names:no-skills) echo LEGION_LAUNCH_PROBE=loaded >&2; echo "LEGION_PROMPT_SKILLS_MISSING=$LEGION_PROMPT_SKILLS" >&2; exit 0 ;;
session:refuses) echo "Invalid OMP_SESSION_STORAGE: legion-launch-probe (expected file or sql)" >&2; exit 1 ;;
session:accepts) exit 0 ;;
session:dies) echo "database is locked" >&2; exit 1 ;;
session:killed) echo "database is locked" >&2; kill -KILL $$ ;;
*:denied) echo "secrets: ANTHROPIC_API_KEY was denied" >&2; exit 3 ;;
# Writes that the kind's attempt n hangs, the fact a row's budget passes at (hangsUnderFacts).
*:hang) : >"$dir/$kind.hanging.$n"; held; exit 0 ;;
esac
echo "fake omp: no step $step for $kind" >&2; exit 65
`
	path := filepath.Join(dir, "omp")
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write the fake omp: %v", err)
	}
	return imageOmp{dir: dir, invocation: shellprefix.Word(path)}
}

func (f imageOmp) calls(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, "calls"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the calls: %v", err)
	}
	return strings.Fields(string(raw))
}

func (f imageOmp) attempts(t *testing.T, kind string) int {
	t.Helper()
	n := 0
	for _, call := range f.calls(t) {
		if call == kind {
			n++
		}
	}
	return n
}

func (f imageOmp) read(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	return string(raw)
}

func (f imageOmp) args(t *testing.T, name string) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(f.read(t, name), "\x00"), "\x00")
}

func imageHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	mkdir(t, filepath.Join(home, ".omp", "profiles", "legion"))
	for _, role := range []string{"implementer", "planner"} {
		roleFilesAt(t, home, role, nil)
	}
	return home
}

func imageRoleFiles(home string) string { return filepath.Join(home, "role-files") }

func imageRoots(home string) string {
	return filepath.Join(imageRoleFiles(home), "implementer", "omp") + ":" + filepath.Join(imageRoleFiles(home), "planner", "omp")
}

func imageEnv(home string) map[string]string {
	return map[string]string{"HOME": home, "OMP_PROFILE": "legion", "PATH": os.Getenv("PATH"), "LEGION_OMP_PATH": "/opt/omp/bin/omp"}
}

func imageGateUnder(t *testing.T, f imageOmp, attempts int) (ompGate, *bytes.Buffer) {
	t.Helper()
	var logged bytes.Buffer
	home := imageHome(t)
	return ompGate{
		env:        imageEnv(home),
		workDir:    t.TempDir(),
		invocation: f.invocation,
		roleFiles:  imageRoleFiles(home),
		timeout:    answerBudget,
		retry:      bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 40 * time.Millisecond, Attempts: attempts},
		log:        slog.New(slog.NewTextHandler(&logged, nil)),
	}, &logged
}

const (
	answerBudget = 20 * time.Second
	hangBudget   = 500 * time.Millisecond
)

func hangsUnder(gate *ompGate, plan []string, attempts int) {
	if slices.Contains(plan, "hang") {
		gate.timeout, gate.retry.Attempts = hangBudget, attempts
	}
}

func hangsUnderFacts(t *testing.T, gate *ompGate, plan []string, attempts int, hanging func(n int) string) {
	t.Helper()
	if !slices.Contains(plan, "hang") {
		return
	}
	gate.retry.Attempts = attempts
	until := time.Now().Add(testwait.Bounded(t, answerBudget, cutRunMargin))
	var started, missed atomic.Int32
	gate.expire = func(ctx context.Context) (context.Context, context.CancelFunc) {
		attempt, pass, cancel := testwait.StandInDeadline(ctx)
		marker := hanging(int(started.Add(1)))
		hung := func() bool {
			_, err := os.Stat(marker)
			return err == nil
		}
		go func() {
			ended := testwait.Holds(time.Until(until), testwait.Poll, func() bool { return attempt.Err() != nil || hung() })
			switch {
			case hung():
				pass(context.DeadlineExceeded)
			case !ended:
				missed.Add(1)
				cancel()
			}
		}()
		return attempt, cancel
	}
	t.Cleanup(func() {
		if n := missed.Load(); n > 0 {
			t.Errorf("%d attempts' stand-ins had not hung by the end of the row's bound, so their budgets passed at no fact of the run", n)
		}
	})
}

func TestProbeImageLooksForTheNamesInTheRoleFilesAsAPodDoes(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Env: imageEnv(home), WorkDir: t.TempDir(), RoleFiles: imageRoleFiles(home),
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage = %v, want every probe to pass", err)
	}
	if args := f.args(t, "names.argv.1"); len(args) != 4 || args[0] != "models" || args[1] != "--extension" || args[3] != "--json" {
		t.Errorf("the launch probe ran `omp %q`, want models --extension <probe> --json, with discovery on", args)
	}
	if got, want := envlisting.Vars(f.read(t, "names.env.1"))["LEGION_PROMPT_ROOTS"], imageRoots(home); got != want {
		t.Errorf("the launch probe was told LEGION_PROMPT_ROOTS=%q, want each role's files, %q", got, want)
	}
	for _, testCase := range []struct {
		name, roleFiles, want string
	}{
		{"no role files", "", "ImageProbe.RoleFiles is required"},
		{"a directory that holds no role", t.TempDir(), "holds no <role>/omp"},
	} {
		f = newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
		err = ProbeImage(context.Background(), ImageProbe{
			Omp: f.invocation, Env: imageEnv(home), WorkDir: t.TempDir(), RoleFiles: testCase.roleFiles,
			RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		})
		if err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Fatalf("ProbeImage with %s = %v, want it refused saying %q", testCase.name, err, testCase.want)
		}
		if n := f.attempts(t, "names"); n != 0 {
			t.Errorf("ProbeImage with %s looked for the names %d times, want no look", testCase.name, n)
		}
	}
}

func TestTheImageProbesRefusalNamesTheRoleFiles(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"no-skills"}, []string{"refuses"})
	gate, _ := imageGateUnder(t, f, 0)
	gate.roleReferences = promptrefs.New()
	gate.roleReferences.Text("roles/planner.md", []byte("Follow skill://planning.\n"))

	err := gate.verifyImage(context.Background())

	want := "Oh My Pi, with the role files in " + gate.roleFiles + ", as a role in a pod has them, finds no skill planning (loaded by roles/planner.md)"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("verifyImage = %v, want it to say %q", err, want)
	}
	if strings.Contains(err.Error(), "OMP profile") {
		t.Errorf("verifyImage = %v, which names a profile, where a pod's role has none of these", err)
	}
}

func TestTheImageProbeRequiresTheRolePromptsReferences(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Env: imageEnv(home), WorkDir: t.TempDir(), RoleFiles: imageRoleFiles(home),
		Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err == nil || !strings.Contains(err.Error(), "ImageProbe.RoleReferences is required") {
		t.Fatalf("ProbeImage without role references = %v, want it refused naming RoleReferences", err)
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Errorf("ProbeImage without role references ran %v, want no probe", calls)
	}
}

func TestTheImageProbeResolvesARelativeDirectoryOfRoleFiles(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t)
	t.Chdir(home)
	if real, err := os.Getwd(); err != nil {
		t.Fatal(err)
	} else {
		home = real
	}

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Env: imageEnv(home), WorkDir: home, RoleFiles: "role-files",
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage with a relative directory of role files = %v, want every probe to pass", err)
	}
	if got, want := envlisting.Vars(f.read(t, "names.env.1"))["LEGION_PROMPT_ROOTS"], imageRoots(home); got != want {
		t.Errorf("the launch probe was told LEGION_PROMPT_ROOTS=%q, want absolute directories, %q", got, want)
	}
}

func TestProbeImageRunsTheThreeProbesUnderTheImagesEnvironment(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t)
	env := imageEnv(home)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Env: env, WorkDir: t.TempDir(), RoleFiles: imageRoleFiles(home),
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage = %v, want every probe to pass", err)
	}
	if got := strings.Join(f.calls(t), " "); got != "agents names session" {
		t.Fatalf("probes ran as %q, want pi.agents, the launch, then the session-storage setting", got)
	}
	for _, kind := range []string{"agents", "names"} {
		argv := f.args(t, kind+".argv.1")
		probe := argv[len(argv)-2]
		if _, err := os.Stat(probe); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the %s probe file %s outlived the probe: %v", kind, probe, err)
		}
	}
	for _, kind := range []string{"agents", "names", "session"} {
		probeEnv := envlisting.Vars(f.read(t, kind+".env.1"))
		for name, value := range env {
			if got, set := probeEnv[name]; !set || got != value {
				t.Errorf("the %s probe ran without the image's %s=%s", kind, name, value)
			}
		}
	}
	if got := envlisting.Vars(f.read(t, "session.env.1"))["OMP_SESSION_STORAGE"]; got != "legion-launch-probe" {
		t.Errorf("the session-storage probe ran with OMP_SESSION_STORAGE=%q, want legion-launch-probe", got)
	}
	if _, set := envlisting.Vars(f.read(t, "agents.env.1"))["OMP_SESSION_STORAGE"]; set {
		t.Error("the pi.agents probe ran with the session-storage probe's variable")
	}
}

func TestTheAgentsProbeClassifiesWhatOhMyPiSaid(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		plan     []string
		attempts int
		refusal  []string
	}{
		{[]string{"available"}, 1, nil},
		{[]string{"missing"}, 1, []string{"does not expose pi.agents", "LEGION_OMP_AGENTS=missing"}},
		{[]string{"silent"}, 1, []string{"does not expose pi.agents"}},
		{[]string{"denied"}, 1, []string{"does not expose pi.agents", "secrets: ANTHROPIC_API_KEY was denied"}},
		{[]string{"missing-then-hang"}, 1, []string{"does not expose pi.agents", "LEGION_OMP_AGENTS=missing"}},
		{[]string{"available-then-die", "available-then-die", "available-slowly", "available"}, 3, nil},
	} {
		t.Run(strings.Join(testCase.plan, ","), func(t *testing.T) {
			f := newImageOmp(t, testCase.plan, []string{"yes"}, []string{"refuses"})
			gate, logged := imageGateUnder(t, f, 0)

			err := gate.verifyImage(testwait.Context(t))

			if testCase.refusal == nil && err != nil {
				t.Fatalf("verifyImage = %v, want a pass", err)
			}
			for _, want := range testCase.refusal {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("verifyImage = %v, want a refusal saying %q", err, want)
				}
			}
			if testCase.refusal != nil && !strings.Contains(err.Error(), strconv.Quote(f.invocation)) {
				t.Errorf("the refusal does not name the launch command %s: %v", f.invocation, err)
			}
			if n := f.attempts(t, "agents"); n != testCase.attempts {
				t.Errorf("the pi.agents probe ran %d times, want %d", n, testCase.attempts)
			}
			if got, want := strings.Count(logged.String(), "failed transiently"), testCase.attempts-1; got != want {
				t.Errorf("logged %d transient failures, want %d:\n%s", got, want, logged.String())
			}
		})
	}
}

func TestTheSessionStorageProbeClassifiesWhatOhMyPiSaid(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		plan     []string
		attempts int
		refusal  []string
	}{
		{[]string{"refuses"}, 1, nil},
		{[]string{"accepts"}, 1, []string{"started with OMP_SESSION_STORAGE=legion-launch-probe (exit 0)", "predates the session.storage setting"}},
		{[]string{"dies", "dies", "refuses"}, 3, nil},
		{[]string{"hang"}, 3, []string{"never completed within its retry budget (3 attempts)", "timed out after"}},
	} {
		t.Run(strings.Join(testCase.plan, ","), func(t *testing.T) {
			f := newImageOmp(t, []string{"available"}, []string{"yes"}, testCase.plan)
			gate, logged := imageGateUnder(t, f, 0)
			hangsUnderFacts(t, &gate, testCase.plan, testCase.attempts, func(n int) string { return filepath.Join(f.dir, "session.hanging."+strconv.Itoa(n)) })

			err := gate.verifySessionStorage(context.Background())

			if testCase.refusal == nil && err != nil {
				t.Fatalf("verifySessionStorage = %v, want a pass", err)
			}
			for _, want := range testCase.refusal {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("verifySessionStorage = %v, want a refusal saying %q", err, want)
				}
			}
			if n := f.attempts(t, "session"); n != testCase.attempts {
				t.Errorf("the session-storage probe ran %d times, want %d", n, testCase.attempts)
			}
			if got, want := strings.Count(logged.String(), "failed transiently"), testCase.attempts-1; got != want {
				t.Errorf("logged %d transient failures, want %d:\n%s", got, want, logged.String())
			}
		})
	}
	t.Run("hang,on the gate's own clock", func(t *testing.T) {
		plan, attempts := []string{"hang"}, 3
		f := newImageOmp(t, []string{"available"}, []string{"yes"}, plan)
		gate, logged := imageGateUnder(t, f, 0)
		hangsUnder(&gate, plan, attempts)

		err := gate.verifySessionStorage(testwait.Context(t))

		for _, want := range []string{"never completed within its retry budget (3 attempts)", "timed out after"} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("verifySessionStorage = %v, want a refusal saying %q", err, want)
			}
		}
		if n := f.attempts(t, "session"); n > attempts {
			t.Errorf("the session-storage probe ran %d times, want %d", n, attempts)
		}
		if got, want := strings.Count(logged.String(), "failed transiently"), attempts-1; got != want {
			t.Errorf("logged %d transient failures, want %d:\n%s", got, want, logged.String())
		}
	})
}

func TestTheImageProbeGivesUpAfterItsAttempts(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name                  string
		agents, session, want []string
		kind                  string
	}{
		{"pi.agents cut off every time", []string{"hang"}, []string{"refuses"},
			[]string{"the OMP pi.agents probe never completed within its retry budget (3 attempts)", "timed out after " + answerBudget.String()}, "agents"},
		{"Oh My Pi dying before the resolver every time", []string{"available"}, []string{"dies"},
			[]string{"the OMP session storage setting probe never completed within its retry budget (3 attempts)", "exited 1 without naming OMP_SESSION_STORAGE", "database is locked"}, "session"},
		{"Oh My Pi killed before the resolver every time", []string{"available"}, []string{"killed"},
			[]string{"the OMP session storage setting probe never completed within its retry budget (3 attempts)", "was ended by signal: killed without naming OMP_SESSION_STORAGE", "database is locked"}, "session"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := newImageOmp(t, testCase.agents, []string{"yes"}, testCase.session)
			gate, logged := imageGateUnder(t, f, 3)
			hangsUnderFacts(t, &gate, testCase.agents, 3, func(n int) string { return filepath.Join(f.dir, testCase.kind+".hanging."+strconv.Itoa(n)) })

			err := gate.verifyImage(context.Background())

			for _, want := range append(testCase.want, strconv.Quote(f.invocation)) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("verifyImage = %v, want an error saying %q", err, want)
				}
			}
			if n := f.attempts(t, testCase.kind); n != 3 {
				t.Errorf("the %s probe ran %d times, want the bound, 3", testCase.kind, n)
			}
			if got := strings.Count(logged.String(), "failed transiently"); got != 2 {
				t.Errorf("logged %d transient failures, want 2 before the bound:\n%s", got, logged.String())
			}
		})
	}
	t.Run("pi.agents cut off every time,on the gate's own clock", func(t *testing.T) {
		plan := []string{"hang"}
		f := newImageOmp(t, plan, []string{"yes"}, []string{"refuses"})
		gate, logged := imageGateUnder(t, f, 3)
		hangsUnder(&gate, plan, 3)

		err := gate.verifyImage(testwait.Context(t))

		for _, want := range []string{"the OMP pi.agents probe never completed within its retry budget (3 attempts)", "timed out after 500ms", strconv.Quote(f.invocation)} {
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("verifyImage = %v, want an error saying %q", err, want)
			}
		}
		if n := f.attempts(t, "agents"); n > 3 {
			t.Errorf("the agents probe ran %d times, want the bound, 3", n)
		}
		if got := strings.Count(logged.String(), "failed transiently"); got != 2 {
			t.Errorf("logged %d transient failures, want 2 before the bound:\n%s", got, logged.String())
		}
	})
}

func TestTheImageProbesBootRunMakesOnlyTheLaunchProbe(t *testing.T) {
	t.Parallel()
	const claudeLine = "the Claude Code pin is one a pod can install and verify"
	for _, testCase := range []struct {
		name                   string
		agents, names, session string
		unreadablePin          bool
		bootRun                bool
		prompt                 string
		calls, refusal         []string
		logged, unlogged       string
		promptAgents           string
	}{
		{name: "the build's run", agents: "available", names: "yes", session: "refuses",
			calls: []string{"agents", "names", "session"}, logged: claudeLine},
		{name: "the boot run", agents: "available", names: "yes", session: "refuses", bootRun: true,
			calls: []string{"names"}, unlogged: claudeLine},
		{name: "boot, no pi.agents", agents: "missing", names: "yes", session: "refuses", bootRun: true,
			calls: []string{"names"}},
		{name: "build, no pi.agents", agents: "missing", names: "yes", session: "refuses",
			calls: []string{"agents"}, refusal: []string{"does not expose pi.agents"}},
		{name: "boot, a build before session.storage", agents: "available", names: "yes", session: "accepts", bootRun: true,
			calls: []string{"names"}},
		{name: "build, a build before session.storage", agents: "available", names: "yes", session: "accepts",
			calls: []string{"agents", "names", "session"}, refusal: []string{"predates the session.storage setting"}},
		{name: "boot, a Claude Code pin that cannot be read", agents: "available", names: "yes", session: "refuses", unreadablePin: true, bootRun: true,
			calls: []string{"names"}},
		{name: "build, a Claude Code pin that cannot be read", agents: "available", names: "yes", session: "refuses", unreadablePin: true,
			calls: []string{"agents", "names", "session"}, refusal: []string{"installs Claude Code from that pin at launch"}},
		{name: "boot, an Oh My Pi that loads no extension", agents: "available", names: "silent", session: "refuses", bootRun: true,
			calls: []string{"names"}, refusal: []string{"loaded no extension that --extension names"}},
		{name: "boot, role prompts naming a task agent", agents: "available", names: "yes", session: "refuses", bootRun: true,
			prompt: "Consult `task(agent=\"oracle\")`.\n",
			calls:  []string{"names"},
			refusal: []string{
				"the load probe gave no answer on the task agents Legion's prompts name (oracle)",
				"the load probe gave no answer on the models of the task agents Legion's prompts name (oracle)",
			},
			promptAgents: "oracle"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			f := newImageOmp(t, []string{testCase.agents}, []string{testCase.names}, []string{testCase.session})
			home := imageHome(t)
			pin := capabilitiestest.ClaudeCodePin(t)
			if testCase.unreadablePin {
				pin = t.TempDir()
			}
			names := promptrefs.New()
			names.Text("roles/planner.md", []byte(testCase.prompt))
			var logged bytes.Buffer

			err := ProbeImage(context.Background(), ImageProbe{
				Omp: f.invocation, Env: imageEnv(home), WorkDir: t.TempDir(),
				RoleFiles: imageRoleFiles(home), ClaudeCodePin: pin,
				RoleReferences: names, BootRun: testCase.bootRun, Log: slog.New(slog.NewTextHandler(&logged, nil)),
			})

			if calls := f.calls(t); !slices.Equal(calls, testCase.calls) {
				t.Errorf("probes ran as %v, want %v", calls, testCase.calls)
			}
			if testCase.refusal == nil && err != nil {
				t.Errorf("ProbeImage = %v, want a pass", err)
			}
			for _, want := range testCase.refusal {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("ProbeImage = %v, want a refusal saying %q", err, want)
				}
			}
			if testCase.logged != "" && !strings.Contains(logged.String(), testCase.logged) {
				t.Errorf("the log does not say %q:\n%s", testCase.logged, logged.String())
			}
			if testCase.unlogged != "" && strings.Contains(logged.String(), testCase.unlogged) {
				t.Errorf("the log says %q, of a probe this run does not make:\n%s", testCase.unlogged, logged.String())
			}
			if testCase.promptAgents != "" {
				env := f.read(t, "names.env.1")
				vars := envlisting.Vars(env)
				if vars["LEGION_PROMPT_AGENTS"] != testCase.promptAgents {
					t.Errorf("the launch probe's environment has no LEGION_PROMPT_AGENTS=%s:\n%s", testCase.promptAgents, env)
				}
				if _, set := vars["LEGION_SKIP_AGENT_MODELS"]; set {
					t.Errorf("the launch probe ran with LEGION_SKIP_AGENT_MODELS, so it did not resolve the agents' models:\n%s", env)
				}
			}
		})
	}
}
