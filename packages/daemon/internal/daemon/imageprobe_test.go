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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// imageOmp is an `omp` that answers each of the image's probes by its own plan, one step per
// attempt of that probe (the last step repeats), telling them apart by argv as a real Oh My Pi
// would run them, and recording the order they ran in and each attempt's argv and environment.
// invocation is the fake's path as ImageProbe.Omp holds it, one shell word (shellprefix.Word): a
// temporary path can hold a space or a quote.
type imageOmp struct{ dir, invocation string }

func newImageOmp(t *testing.T, agents, load, session []string) imageOmp {
	t.Helper()
	dir := t.TempDir()
	// What the fake leaves running ends at the test's cleanup, if no stop has ended it first (held).
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o644) })
	for kind, plan := range map[string][]string{"agents": agents, "load": load, "session": session} {
		if err := os.WriteFile(filepath.Join(dir, kind+".plan"), []byte(strings.Join(plan, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write the %s plan: %v", kind, err)
		}
	}
	script := `#!/bin/sh
dir=` + shellprefix.Literal(dir) + `
# held stands in for a process that hangs: it runs until a signal ends it, the test's cleanup
# writes release, or the test process is gone, and never ends on a timer of its own.
held() { while [ ! -e "$dir/release" ] && kill -0 ` + strconv.Itoa(os.Getpid()) + ` 2>/dev/null; do sleep 0.05; done; }
# The pod's load arm, three extensions, comes before the pane's, one, whose glob would swallow it.
case "$*" in
"models --extension "*" --extension "*" --extension "*" --json") kind=load lane=pod ;;
"models --no-extensions --extension "*" --json") kind=agents ;;
"models --extension "*" --json") kind=load lane=pane ;;
"--mode rpc --no-session --no-extensions --no-skills --no-rules --no-lsp --no-tools") kind=session ;;
*) echo "fake omp: unexpected argv: $*" >&2; exit 64 ;;
esac
n=$(( $(cat "$dir/$kind.count" 2>/dev/null || echo 0) + 1 ))
echo "$n" >"$dir/$kind.count"
echo "$kind" >>"$dir/calls"
# Each argument ends with a NUL byte: the probe's and the roots' paths are temporary ones, which can
# hold a space, and an argument can hold a newline, which no path or flag holds.
printf '%s\0' "$@" >"$dir/$kind.argv.$n"
env >"$dir/$kind.env.$n"
step=$(sed -n "${n}p" "$dir/$kind.plan")
[ -n "$step" ] || step=$(tail -n 1 "$dir/$kind.plan")
root="$HOME/.omp"
[ -n "${OMP_PROFILE:-}" ] && root="$root/profiles/$OMP_PROFILE"
installed=$(cd "$root/plugins/node_modules/@sjawhar/pi-legion" 2>/dev/null && pwd -P)
envoy=$(cd "$root/plugins/node_modules/@sjawhar/pi-envoy" 2>/dev/null && pwd -P)
# A pod's lane hands Oh My Pi the Envoy plugin root, then the Legion plugin root, as its explicit
# extensions beside its discovery: each loads from its root.
if [ "${lane:-}" = pod ]; then envoy=$(cd "$3" && pwd -P); installed=$(cd "$5" && pwd -P); fi
legion="LEGION_PLUGIN_LOADED=yes\nLEGION_PLUGIN_LOADED_FROM=file://$installed/dist/legion.js?mtime=1\nLEGION_PLUGIN_ENVOY_INTERFACE=1\n"
# As the real probe answers: the first publisher, then one line per Envoy entry that published.
with_envoy="LEGION_ENVOY_INTERFACE=1\nLEGION_ENVOY_LOADED_FROM=file://$envoy/dist/envoy.js?mtime=1\nLEGION_ENVOY_PUBLISHER=file://$envoy/dist/envoy.js?mtime=1\n"
case "$kind:$step" in
agents:available) echo LEGION_OMP_AGENTS=available >&2; exit 0 ;;
agents:missing) echo LEGION_OMP_AGENTS=missing >&2; exit 0 ;;
agents:silent) exit 0 ;;
agents:available-then-die) echo LEGION_OMP_AGENTS=available >&2; echo "database is locked" >&2; exit 1 ;;
# A pass that takes its time, as Oh My Pi does on a loaded machine: longer than a budget of a
# second or two, and far inside the rig's.
agents:available-slowly) sleep 2; echo LEGION_OMP_AGENTS=available >&2; exit 0 ;;
# Answers, then hangs (held), so the budget cuts it only after the answer. Once it has answered it
# writes that the kind's attempt n hangs, the fact the row's budget passes at (hangsUnderFacts).
agents:missing-then-hang) echo LEGION_OMP_AGENTS=missing >&2; : >"$dir/$kind.hanging.$n"; held; exit 0 ;;
load:yes) printf "$legion$with_envoy" >&2; exit 0 ;;
load:no) echo LEGION_PLUGIN_LOADED=no >&2; exit 0 ;;
load:elsewhere) printf "LEGION_PLUGIN_LOADED=yes\nLEGION_PLUGIN_LOADED_FROM=file://$dir/elsewhere/pi-legion/dist/legion.js\nLEGION_PLUGIN_ENVOY_INTERFACE=1\n$with_envoy" >&2; exit 0 ;;
load:no-envoy) printf "${legion}LEGION_ENVOY_INTERFACE=none\n" >&2; exit 0 ;;
load:envoy-mismatch) printf "${legion}LEGION_ENVOY_INTERFACE=2\nLEGION_ENVOY_LOADED_FROM=file://$envoy/dist/envoy.js?mtime=1\n" >&2; exit 0 ;;
load:legacy) printf "$legion${with_envoy}LEGION_LEGACY_PLUGIN_LOADED_FROM=file://$dir/legacy/dist/legion.js\n" >&2; exit 0 ;;
load:envoy-elsewhere) printf "${legion}LEGION_ENVOY_INTERFACE=1\nLEGION_ENVOY_LOADED_FROM=file://$dir/elsewhere/pi-envoy/dist/envoy.js\n" >&2; exit 0 ;;
# The profile links the Envoy plugin beside the explicit root: Oh My Pi imports the one file twice,
# by two paths, and the Envoy entry publishes from each module instance.
load:twice) printf "${legion}LEGION_ENVOY_INTERFACE=1\nLEGION_ENVOY_LOADED_FROM=file://$envoy/dist/envoy.js?mtime=1\nLEGION_ENVOY_PUBLISHER=file://$envoy/dist/envoy.js?mtime=1\nLEGION_ENVOY_PUBLISHER=file://$envoy/dist/envoy.js?mtime=2\n" >&2; exit 0 ;;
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

// calls are the probes the fake ran, in order.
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

// args are the arguments one attempt of a probe ran Oh My Pi with, as the fake recorded them, each
// ended by a NUL byte, in name: an argument that holds a space or a newline is one argument here.
func (f imageOmp) args(t *testing.T, name string) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(f.read(t, name), "\x00"), "\x00")
}

// imageHome is a HOME laid out as the worker image lays it out: the Legion plugin's manifest
// declaring legion (raw JSON) under opt-legion/pi-legion and the Envoy plugin's under
// opt-legion/pi-envoy, the two roots a pod names as its explicit extensions, and a `legion` profile
// that links neither — with discovery on, a plugin both linked and explicit would load twice.
func imageHome(t *testing.T, legion string) string {
	t.Helper()
	home := t.TempDir()
	mkdir(t, filepath.Join(home, ".omp", "profiles", "legion"))
	writeManifest(t, filepath.Join(legionRootOf(home), "package.json"), legion)
	writeEnvoyManifest(t, filepath.Join(envoyRootOf(home), "package.json"))
	return home
}

// legionRootOf and envoyRootOf are the image's two plugin roots under home, which a pod passes
// as its explicit extensions.
func legionRootOf(home string) string { return filepath.Join(home, "opt-legion", "pi-legion") }
func envoyRootOf(home string) string  { return filepath.Join(home, "opt-legion", "pi-envoy") }

func imageEnv(home string) map[string]string {
	return map[string]string{"HOME": home, "OMP_PROFILE": "legion", "PATH": os.Getenv("PATH"), "LEGION_OMP_PATH": "/opt/omp/bin/omp"}
}

// imageGateUnder is the image probe's gate over the image's HOME, loading the image's plugin roots
// as a pod does, run through f, with a retry that costs the suite little: attempts bounds it (0
// for none). Its attempt budget is answerBudget, so an attempt that answers races no clock.
func imageGateUnder(t *testing.T, f imageOmp, legion string, attempts int) (pluginGate, *bytes.Buffer) {
	t.Helper()
	var logged bytes.Buffer
	home := imageHome(t, legion)
	return pluginGate{
		env:             imageEnv(home),
		pluginRoot:      legionRootOf(home),
		envoyPluginRoot: envoyRootOf(home),
		workDir:         t.TempDir(),
		invocation:      f.invocation,
		timeout:         answerBudget,
		retry:           bootprobe.Retry{Initial: 10 * time.Millisecond, Max: 40 * time.Millisecond, Attempts: attempts},
		contract:        3,
		log:             slog.New(slog.NewTextHandler(&logged, nil)),
	}, &logged
}

// The two attempt budgets of the gate rigs, the boot gate's (gateUnder) and the image probe's
// (imageGateUnder). answerBudget is one no attempt of a fake that answers comes near, however
// loaded the machine: a pass that ran past a budget of a second or two was cut off and asked
// again, and the probe ran once more than its case said. The slowest answering attempt measured
// was about 8 s, at a load average of 1,200 on 288 CPUs. An attempt that answers and then hangs
// keeps it, and its hang outlasts it, so the budget cuts it only after the answer: the boot gate's
// such case (no-then-hang) takes the budget's length, on the gate's own clock, and the image
// probe's (missing-then-hang) has its attempt's budget pass once its stand-in has answered and
// hangs (hangsUnderFacts). hangBudget is the budget of a case whose cut attempts answer nothing
// (hangsUnder), short so that each attempt it cuts off costs the suite little; such a case runs no
// attempt that must answer in time, so no probe that answers runs before the one that hangs, and
// its attempts are counted from the gate (its refusal and its transient lines), since an attempt
// cut off before the fake wrote its count leaves none. Beside each such case, the same case runs
// with each attempt cut at a fact of its run instead (hangsUnderFacts).
const (
	answerBudget = 20 * time.Second
	hangBudget   = 500 * time.Millisecond
)

// hangsUnder gives gate hangBudget, bounded to attempts, where plan holds a step that hangs before
// it answers anything, and leaves it as it is otherwise.
func hangsUnder(gate *pluginGate, plan []string, attempts int) {
	if slices.Contains(plan, "hang") {
		gate.timeout, gate.retry.Attempts = hangBudget, attempts
	}
}

// hangingSteps are the fakes' steps that hang (held), each writing hanging(n), for its attempt n,
// as it begins to: hang, before it answers anything, and missing-then-hang, once it has answered.
var hangingSteps = []string{"hang", "missing-then-hang"}

// hangsUnderFacts bounds gate to attempts, where plan holds a step that hangs (hangingSteps), and
// has each attempt's budget pass, as the gate's own budget does (testwait.StandInDeadline), once
// that attempt's stand-in hangs: the fake's step writes hanging(n), for its attempt n, before it
// hangs, and the k-th attempt the gate runs passes once hanging(k) exists. That is a fact of the
// run, never a time, so no load can pass a budget before its stand-in has started, where the run
// would answer the context's error in place of a cut, or before a stand-in that answers has
// answered, and the fake runs every attempt the gate counts. gate.timeout stays answerBudget, the
// budget the gate's refusal names. An attempt that ends on its own is left to end; one whose
// stand-in has not hung by the end of the row's bound is cancelled instead, and the row fails
// naming it at its cleanup. A plan with no step that hangs leaves gate as it is.
func hangsUnderFacts(t *testing.T, gate *pluginGate, plan []string, attempts int, hanging func(n int) string) {
	t.Helper()
	if !slices.ContainsFunc(plan, func(step string) bool { return slices.Contains(hangingSteps, step) }) {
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

// A pod loads the Envoy and Legion plugins as its two explicit extension roots, in that order,
// with discovery on, so the probe that certifies the image loads them the same way: a packaging
// or pin change that broke only that lane would otherwise pass the probe whose job is to refuse
// such an image, and every pod would start without the Legion tool.
func TestProbeImageLoadsThePluginTheWayAPodDoes(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t, contractCurrent)
	root, envoyRoot := legionRootOf(home), envoyRootOf(home)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: t.TempDir(), PluginRoot: root, EnvoyPluginRoot: envoyRoot,
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage = %v, want every probe to pass", err)
	}
	// The arguments are compared as a list, as Oh My Pi receives them, so a flag and a root passed
	// as one argument fail as they did when main's row read the raw line.
	args, want := f.args(t, "load.argv.1"), []string{"models", "--extension", envoyRoot, "--extension", root, "--extension"}
	if len(args) < len(want) || !slices.Equal(args[:len(want)], want) {
		t.Errorf("the load probe ran `omp %q`, want it to run as a pod does: %q …, the two roots first and discovery on", args, want)
	}
	// The two plugin roots are also the extension roots the probe's own discovery of task agents
	// and skills reads: exported as the roots, never as the probe's own path.
	if env := f.read(t, "load.env.1"); !slices.Contains(strings.Split(env, "\n"), "LEGION_PROMPT_ROOTS="+envoyRoot+":"+root) {
		t.Errorf("the load probe's environment has no LEGION_PROMPT_ROOTS=%s:%s, the plugin roots:\n%s", envoyRoot, root, env)
	}
	// Without either plugin root the image probe has no lane a pod uses, and is refused before any
	// probe runs; so is a Claude lane given the claude-envoy root without the Claude Code pin, or
	// the pin without the root, since a worker on the `claude` backend needs both.
	for _, testCase := range []struct {
		name  string
		probe ImageProbe
		want  string
	}{
		{"no plugin root", ImageProbe{EnvoyPluginRoot: envoyRoot}, "ImageProbe.PluginRoot is required"},
		{"no Envoy plugin root", ImageProbe{PluginRoot: root}, "ImageProbe.EnvoyPluginRoot is required"},
		{"a Claude root without a pin", ImageProbe{PluginRoot: root, EnvoyPluginRoot: envoyRoot, ClaudeRoot: t.TempDir()}, "ImageProbe.ClaudeRoot and ImageProbe.ClaudeCodePin go together"},
		{"a Claude Code pin without a root", ImageProbe{PluginRoot: root, EnvoyPluginRoot: envoyRoot, ClaudeCodePin: t.TempDir()}, "ImageProbe.ClaudeRoot and ImageProbe.ClaudeCodePin go together"},
	} {
		f = newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
		probe := testCase.probe
		probe.Omp, probe.Contract, probe.Env, probe.WorkDir = f.invocation, 3, imageEnv(home), t.TempDir()
		probe.RoleReferences, probe.Log = promptrefs.New(), slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
		err = ProbeImage(context.Background(), probe)
		if err == nil || !strings.Contains(err.Error(), testCase.want) {
			t.Fatalf("ProbeImage with %s = %v, want it refused saying %q", testCase.name, err, testCase.want)
		}
		if calls := f.calls(t); len(calls) != 0 {
			t.Errorf("ProbeImage with %s ran %v, want no probe", testCase.name, calls)
		}
	}
}

// Without the references of the role prompts a pod is handed, the image probe would resolve the
// plugin's names alone, so it is refused before any probe runs.
func TestTheImageProbeRequiresTheRolePromptsReferences(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t, contractCurrent)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: t.TempDir(), PluginRoot: legionRootOf(home), EnvoyPluginRoot: envoyRootOf(home),
		Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err == nil || !strings.Contains(err.Error(), "ImageProbe.RoleReferences is required") {
		t.Fatalf("ProbeImage without role references = %v, want it refused naming RoleReferences", err)
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Errorf("ProbeImage without role references ran %v, want no probe", calls)
	}
}

// A relative plugin root is the one the caller's working directory names: the probe hands Oh My Pi
// each directory, absolute, and holds what it loaded to those directories' manifests.
func TestTheImageProbeResolvesARelativePluginRoot(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t, contractCurrent)
	t.Chdir(home)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: home,
		PluginRoot: filepath.Join("opt-legion", "pi-legion"), EnvoyPluginRoot: filepath.Join("opt-legion", "pi-envoy"),
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage with relative plugin roots = %v, want every probe to pass", err)
	}
	// The roots are found as a run of whole arguments with one more after it, as main's row found
	// them in the raw line followed by a space.
	args, want := f.args(t, "load.argv.1"), []string{"--extension", envoyRootOf(home), "--extension", legionRootOf(home)}
	found := false
	for i := 0; i+len(want) < len(args) && !found; i++ {
		found = slices.Equal(args[i:i+len(want)], want)
	}
	if !found {
		t.Errorf("the load probe ran `omp %q`, want the plugin roots as the absolute %s and %s, as the run %q followed by another argument", args, envoyRootOf(home), legionRootOf(home), want)
	}
}

// In a pod's lane the plugins come from the image's plugin roots, which its profile must not also
// link, so no refusal there sends the operator to the profile's plugin install: each names the
// roots a pod loads, and sends the operator to rebuild the worker image. An Envoy plugin that
// published twice — the profile linking it beside the explicit root, which a pod with discovery on
// loads once by each path — is refused naming every copy and the root.
func TestTheImageProbesRefusalsNameThePluginRootAPodLoads(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name, legion string
		load         []string
		want         []string
		notWant      string
	}{
		{"another contract", contractPrevious, []string{"yes"},
			[]string{"speaks daemon API contract 2; this daemon requires 3", "into the plugin root @ROOT, which a pod loads as an explicit extension beside the Envoy plugin root @ENVOY"}, "OMP profile"},
		{"not loaded", contractCurrent, []string{"no"},
			[]string{"pi-legion 1.57.0 at @ROOT did not load with @ROOT as one of Oh My Pi's two explicit extensions, discovery on, as a pod loads it"}, "omp plugin list"},
		{"loaded from another copy", contractCurrent, []string{"elsewhere"},
			[]string{"pi-legion loads from @DIR/elsewhere/pi-legion/package.json, but the probe passed @ROOT as one of Oh My Pi's two explicit extensions"}, "dotenv"},
		{"no Envoy plugin", contractCurrent, []string{"no-envoy"},
			[]string{"pi-legion 1.57.0 loaded from @ROOT, but no pi-envoy loaded from @ENVOY, the other explicit extension a pod passes: the worker image is incomplete; build it from this daemon's commit"}, "install the @sjawhar/pi-envoy"},
		{"an Envoy plugin at another interface", contractCurrent, []string{"envoy-mismatch"},
			[]string{"pi-envoy at file://@REALENVOY/dist/envoy.js?mtime=1 publishes plugin interface 2; the pi-legion at @ROOT speaks 1: build the worker image from this daemon's commit"}, "install both"},
		{"the old package beside it", contractCurrent, []string{"legacy"},
			[]string{"the worker image loads @sjawhar/pi-legion-envoy from file://@RAWDIR/legacy/dist/legion.js beside pi-legion: build the worker image from this daemon's commit"}, "plugin uninstall"},
		{"an Envoy plugin from another copy", contractCurrent, []string{"envoy-elsewhere"},
			[]string{"pi-envoy loads from @DIR/elsewhere/pi-envoy/package.json, but the probe passed @ENVOY as one of Oh My Pi's two explicit extensions"}, "dotenv"},
		{"an Envoy plugin loaded twice", contractCurrent, []string{"twice"},
			[]string{"pi-envoy loaded 2 times (file://@REALENVOY/dist/envoy.js?mtime=1, file://@REALENVOY/dist/envoy.js?mtime=2): the worker image's profile links it beside the explicit root @ENVOY, so a pod would load it twice — build the worker image from this daemon's commit"}, "plugin uninstall"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := newImageOmp(t, []string{"available"}, testCase.load, []string{"refuses"})
			writeManifest(t, filepath.Join(f.dir, "elsewhere", "pi-legion", "package.json"), contractCurrent)
			writeEnvoyManifest(t, filepath.Join(f.dir, "elsewhere", "pi-envoy", "package.json"))
			gate, _ := imageGateUnder(t, f, testCase.legion, 0)

			err := gate.verifyImage(context.Background())

			if err == nil {
				t.Fatal("verifyImage passed, want a refusal")
			}
			dir, _ := filepath.EvalSymlinks(f.dir)
			realEnvoy, _ := filepath.EvalSymlinks(gate.envoyPluginRoot)
			for _, want := range testCase.want {
				want = strings.NewReplacer("@ROOT", gate.pluginRoot, "@ENVOY", gate.envoyPluginRoot, "@REALENVOY", realEnvoy, "@DIR", dir, "@RAWDIR", f.dir).Replace(want)
				if !strings.Contains(err.Error(), want) {
					t.Errorf("verifyImage = %v, want it to say %q", err, want)
				}
			}
			if strings.Contains(err.Error(), testCase.notWant) {
				t.Errorf("verifyImage = %v, which names %q, a remedy of the lane a pod does not load", err, testCase.notWant)
			}
		})
	}
}

// `legion probe-image` runs the image's three launch probes — pi.agents, the plugin load held to
// the contract, the session-storage setting — each as a pod runs Oh My Pi, under the image's own
// environment, and leaves no probe file behind.
func TestProbeImageRunsTheThreeProbesUnderTheImagesEnvironment(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	home := imageHome(t, contractCurrent)
	env := imageEnv(home)

	err := ProbeImage(context.Background(), ImageProbe{
		Omp: f.invocation, Contract: 3, Env: env, WorkDir: t.TempDir(), PluginRoot: legionRootOf(home), EnvoyPluginRoot: envoyRootOf(home),
		RoleReferences: promptrefs.New(), Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	if err != nil {
		t.Fatalf("ProbeImage = %v, want every probe to pass", err)
	}
	if got := strings.Join(f.calls(t), " "); got != "agents load session" {
		t.Fatalf("probes ran as %q, want pi.agents, the plugin load, then the session-storage setting", got)
	}
	for _, kind := range []string{"agents", "load"} {
		argv := f.args(t, kind+".argv.1")
		probe := argv[len(argv)-2]
		if _, err := os.Stat(probe); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the %s probe file %s outlived the probe: %v", kind, probe, err)
		}
	}
	// Each variable is read whole, by name (envlisting): a listing also holds PWD and TMPDIR,
	// whose values can contain any text, and env can print any variable first.
	for _, kind := range []string{"agents", "load", "session"} {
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

// The image's plugin is held to the contract the caller names — the daemon's, passed to the probe
// Sandbox's pod — and refused naming both numbers before the plugin load is probed.
func TestTheImageProbeHoldsThePluginToTheContractItIsGiven(t *testing.T) {
	t.Parallel()
	f := newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	gate, _ := imageGateUnder(t, f, contractPrevious, 0)
	gate.contract = 2
	if err := gate.verifyImage(context.Background()); err != nil {
		t.Fatalf("a plugin declaring contract 2 against contract 2: %v", err)
	}

	f = newImageOmp(t, []string{"available"}, []string{"yes"}, []string{"refuses"})
	gate, _ = imageGateUnder(t, f, contractPrevious, 0)
	err := gate.verifyImage(context.Background())

	if err == nil || !strings.Contains(err.Error(), "speaks daemon API contract 2; this daemon requires 3") {
		t.Fatalf("verifyImage = %v, want the contract refusal naming 2 and 3", err)
	}
	if got := strings.Join(f.calls(t), " "); got != "agents" {
		t.Errorf("probes ran as %q, want only pi.agents before the contract refused", got)
	}
}

// The pi.agents probe: a pass needs the capability marker and a clean exit; an answer — the
// `missing` marker, a clean exit without a marker, a launch that fails before Oh My Pi — is
// refused at once; Oh My Pi dying after it answered is waited out, as is a probe the budget cut
// off before it answered (TestTheImageProbeGivesUpAfterItsAttempts). A pass slower than a second
// or two passes on the first attempt that answers, as it does on a loaded machine.
// missing-then-hang answers and then hangs, and only the gate's budget ends it: the budget passes
// once its stand-in has answered and hangs (hangsUnderFacts), so the answer is in before the cut
// however loaded the machine, and no clock is waited out; the boot gate's no-then-hang holds such
// a cut on the gate's own clock. Each row runs under testwait.Context, so a budget that never fires
// fails the row by name before the test binary's deadline.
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
			gate, logged := imageGateUnder(t, f, contractCurrent, 0)
			hangsUnderFacts(t, &gate, testCase.plan, testCase.attempts, func(n int) string { return filepath.Join(f.dir, "agents.hanging."+strconv.Itoa(n)) })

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

// The session-storage probe, run on its own (verifySessionStorage), so no other probe's attempt
// runs under a case's budget: a build that carries the setting refuses the probe's nonsense value,
// naming the variable; a clean start is a build that predates the setting, refused; any other
// failure is the launch dying before the setting's resolver ran, waited out. The case whose
// stand-in hangs runs twice: with each attempt cut once its stand-in hangs (hangsUnderFacts), and
// on the gate's own clock, hangBudget (hangsUnder), as main's form ran it, its attempts counted
// from the gate, since an attempt cut off before the fake wrote its count leaves none. The stand-in
// hangs until a signal ends it (held), so the clock's run is under testwait.Context, and a gate
// whose clock never fires fails it by name.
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
			gate, logged := imageGateUnder(t, f, contractCurrent, 0)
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
		gate, logged := imageGateUnder(t, f, contractCurrent, 0)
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

// The image probe's retry is bounded: an image build has no supervisor, so a probe that never
// answers ends the build naming the budget and what the last attempt said. A probe cut off every
// time has each attempt cut once its stand-in hangs (hangsUnderFacts), so the fake ran each
// attempt; beside it, the same case runs on the gate's own clock, hangBudget (hangsUnder), as main's
// form ran it, its attempts counted from the gate, since an attempt cut off before the fake wrote
// its count leaves none. The stand-in hangs until a signal ends it (held), so the clock's run is
// under testwait.Context, and a gate whose clock never fires fails it by name.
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
		// A signal's death has no status: read as one, it was `exited -1 without naming …`.
		{"Oh My Pi killed before the resolver every time", []string{"available"}, []string{"killed"},
			[]string{"the OMP session storage setting probe never completed within its retry budget (3 attempts)", "was ended by signal: killed without naming OMP_SESSION_STORAGE", "database is locked"}, "session"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			f := newImageOmp(t, testCase.agents, []string{"yes"}, testCase.session)
			gate, logged := imageGateUnder(t, f, contractCurrent, 3)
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
		gate, logged := imageGateUnder(t, f, contractCurrent, 3)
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

// The daemon's boot run (ImageProbe.BootRun) makes the contract probe and the plugin load probe
// alone: it passes an image that would fail the pi.agents probe, the session-storage probe or the
// Claude lane, and still refuses a plugin of another contract, a plugin Oh My Pi did not load, and
// a load probe that gave no answer on the task agents the role prompts name or on their models.
// The image build's run still makes pi.agents, the session-storage probe and the Claude lane, and
// still fails an image that fails one of them.
func TestTheImageProbesBootRunMakesOnlyThePluginLoadProbe(t *testing.T) {
	t.Parallel()
	const claudeLine = "the claude-envoy root speaks this daemon's contract"
	for _, testCase := range []struct {
		name string
		// agents, load and session are the stand-in's one step for each probe.
		agents, load, session string
		// claude is the contract the claude-envoy root's manifest declares, and legion the Legion
		// plugin's manifest.
		claude, legion string
		bootRun        bool
		// prompt is the role prompt roles/core/planner.md, whose references ProbeImage is given; an
		// empty one names nothing.
		prompt string
		// calls are the probes the stand-in ran, in order; refusal the texts the error holds, nil
		// for a pass, with @ROOT the Legion plugin root and @CLAUDE the claude-envoy root.
		calls, refusal []string
		// logged is a line the log holds, and unlogged a line it does not; empty asks nothing.
		logged, unlogged string
		// promptAgents are the task agents the load probe's env names (LEGION_PROMPT_AGENTS),
		// with no LEGION_SKIP_AGENT_MODELS beside them; empty asks nothing.
		promptAgents string
	}{
		{name: "the build's run", agents: "available", load: "yes", session: "refuses", claude: "3", legion: contractCurrent,
			calls: []string{"agents", "load", "session"}, logged: claudeLine},
		{name: "the boot run", agents: "available", load: "yes", session: "refuses", claude: "3", legion: contractCurrent, bootRun: true,
			calls: []string{"load"}, unlogged: claudeLine},
		{name: "boot, no pi.agents", agents: "missing", load: "yes", session: "refuses", claude: "3", legion: contractCurrent, bootRun: true,
			calls: []string{"load"}},
		{name: "build, no pi.agents", agents: "missing", load: "yes", session: "refuses", claude: "3", legion: contractCurrent,
			calls: []string{"agents"}, refusal: []string{"does not expose pi.agents"}},
		{name: "boot, a build before session.storage", agents: "available", load: "yes", session: "accepts", claude: "3", legion: contractCurrent, bootRun: true,
			calls: []string{"load"}},
		{name: "build, a build before session.storage", agents: "available", load: "yes", session: "accepts", claude: "3", legion: contractCurrent,
			calls: []string{"agents", "load", "session"}, refusal: []string{"predates the session.storage setting"}},
		{name: "boot, a claude-envoy root of contract 2", agents: "available", load: "yes", session: "refuses", claude: "2", legion: contractCurrent, bootRun: true,
			calls: []string{"load"}},
		{name: "build, a claude-envoy root of contract 2", agents: "available", load: "yes", session: "refuses", claude: "2", legion: contractCurrent,
			calls:   []string{"agents", "load", "session"},
			refusal: []string{"claude-envoy at @CLAUDE/package.json (package 1.0.0) speaks daemon API contract 2; this daemon requires 3"}},
		{name: "boot, a plugin Oh My Pi did not load", agents: "available", load: "no", session: "refuses", claude: "3", legion: contractCurrent, bootRun: true,
			calls: []string{"load"}, refusal: []string{"did not load with @ROOT as one of Oh My Pi's two explicit extensions"}},
		{name: "boot, a Legion plugin of contract 2", agents: "available", load: "yes", session: "refuses", claude: "3", legion: contractPrevious, bootRun: true,
			calls: nil, refusal: []string{"speaks daemon API contract 2; this daemon requires 3"}},
		{name: "boot, role prompts naming a task agent", agents: "available", load: "yes", session: "refuses", claude: "3", legion: contractCurrent, bootRun: true,
			prompt: "Consult `task(agent=\"oracle\")`.\n",
			calls:  []string{"load"},
			refusal: []string{
				"the load probe gave no answer on the task agents Legion's prompts name (oracle)",
				"the load probe gave no answer on the models of the task agents Legion's prompts name (oracle)",
			},
			promptAgents: "oracle"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			f := newImageOmp(t, []string{testCase.agents}, []string{testCase.load}, []string{testCase.session})
			home := imageHome(t, testCase.legion)
			claudeRoot := capabilitiestest.ClaudeRoot(t, testCase.claude)
			names := promptrefs.New()
			names.Text("roles/core/planner.md", []byte(testCase.prompt))
			var logged bytes.Buffer

			err := ProbeImage(context.Background(), ImageProbe{
				Omp: f.invocation, Contract: 3, Env: imageEnv(home), WorkDir: t.TempDir(),
				PluginRoot: legionRootOf(home), EnvoyPluginRoot: envoyRootOf(home),
				ClaudeRoot: claudeRoot, ClaudeCodePin: capabilitiestest.ClaudeCodePin(t),
				RoleReferences: names, BootRun: testCase.bootRun, Log: slog.New(slog.NewTextHandler(&logged, nil)),
			})

			if calls := f.calls(t); !slices.Equal(calls, testCase.calls) {
				t.Errorf("probes ran as %v, want %v", calls, testCase.calls)
			}
			if testCase.refusal == nil && err != nil {
				t.Errorf("ProbeImage = %v, want a pass", err)
			}
			paths := strings.NewReplacer("@ROOT", legionRootOf(home), "@CLAUDE", claudeRoot)
			for _, want := range testCase.refusal {
				want = paths.Replace(want)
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
				env := f.read(t, "load.env.1")
				vars := envlisting.Vars(env)
				if vars["LEGION_PROMPT_AGENTS"] != testCase.promptAgents {
					t.Errorf("the load probe's environment has no LEGION_PROMPT_AGENTS=%s:\n%s", testCase.promptAgents, env)
				}
				if _, set := vars["LEGION_SKIP_AGENT_MODELS"]; set {
					t.Errorf("the load probe ran with LEGION_SKIP_AGENT_MODELS, so it did not resolve the agents' models:\n%s", env)
				}
			}
		})
	}
}
