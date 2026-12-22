package main

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// imageOmp is an `omp` that passes the image's three probes as a working image's Oh My Pi does:
// pi.agents is there, the Envoy and Legion plugins handed to it as its two explicit extensions
// beside its discovery load from those roots, pi-envoy publishing the interface pi-legion speaks
// from the one module instance, and Oh My Pi finds every task agent and skill Legion's prompts
// name; and the session-storage setting refuses a value it does not know, naming the variable.
// Each of the three fails, as an image that fails it does, under a switch of its own: under
// $LEGION_TEST_AGENTS_MISSING the pi.agents probe's run (`models --no-extensions --extension *
// --json`) answers LEGION_OMP_AGENTS=missing; under $LEGION_TEST_LOAD_NO the pod's load probe (its
// three --extension) answers LEGION_PLUGIN_LOADED=no alone, a plugin Oh My Pi did not load; and
// under $LEGION_TEST_SESSION_ACCEPTS the session storage probe's run (`--mode rpc --no-session
// --no-extensions --no-skills --no-rules --no-lsp --no-tools`) exits 0, as a build that predates
// the setting does.
// Asked for task agents, it resolves their models too, unless told to skip them. It answers the
// capability check's two commands as this pod's omp does: `setup python --check --json` says
// Python is available when python3 is on its PATH and $LEGION_TEST_NO_PYTHON is unset, else
// `available: false` and exit 1; `config get retry.modelFallback --json` refuses an overlay whose
// path holds `malformed` at once, with Oh My Pi's parse error, sleeps (`exec sleep 30`) under one
// whose path holds `slow`, so only a stop ends it, and under one whose path holds `refuses-late`
// answers like a refusal (`malformed overlay` on stderr, exit 1) once a SIGTERM reaches it, as the
// probe's deadline sends one; otherwise it says the setting is false, or true under
// $LEGION_TEST_FALLBACK_ON, or fails with a message on stderr and exit 1 under
// $LEGION_TEST_FALLBACK_FAIL. `--version` prints omp/18.18.6 on its first line, or fails under
// $LEGION_TEST_VERSION_FAIL, or sleeps (`exec sleep 30`) under $LEGION_TEST_VERSION_SLOW, so only
// a stop ends it; `--help` prints a flags table that lists --session-id and --resume-in-cwd, or,
// under $LEGION_TEST_NO_SESSION_ID or $LEGION_TEST_NO_RESUME_IN_CWD, one that lists no such flag
// but mentions it in a description, or fails under $LEGION_TEST_HELP_FAIL, or sleeps the same way
// under $LEGION_TEST_HELP_SLOW. With $LEGION_TEST_WAITING set, each run that waits appends there
// what it is once it waits, after its trap is set where it has one: `config get <overlay>` for a
// read under a `slow` or `refuses-late` overlay, `omp --version` and `omp --help` for the slow
// ones. With $LEGION_TEST_SEEN set, each run appends the environment it saw there:
// PI_CONFIG_FILES, whether the first overlay it names exists, and OMP_SESSION_STORAGE; with
// $LEGION_TEST_KEY_SEEN, the provider key TEST_PROVIDER_KEY. With $LEGION_TEST_CALLS set, each run
// appends its arguments there ($*), one line a run, before it answers, whichever command they are.
func imageOmp(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "omp")
	script := `#!/bin/sh
# url is a path as a file: URL, percent-encoded as Oh My Pi's import.meta.url encodes it
# (testbin.FileURLShell), so a reader that parses the URL reads back the whole path. It runs no
# other program: the image's PATH here names only the image's stubs.
` + testbin.FileURLShell + `if [ -n "${LEGION_TEST_SEEN:-}" ]; then
  first=${PI_CONFIG_FILES%%:*}
  if [ -n "$first" ] && [ -f "$first" ]; then written=written; else written=absent; fi
  printf '%s %s %s\n' "${PI_CONFIG_FILES:-none}" "$written" "${OMP_SESSION_STORAGE:-unset}" >>"$LEGION_TEST_SEEN"
fi
[ -z "${LEGION_TEST_KEY_SEEN:-}" ] || printf '%s\n' "${TEST_PROVIDER_KEY:-unset}" >>"$LEGION_TEST_KEY_SEEN"
[ -z "${LEGION_TEST_CALLS:-}" ] || printf '%s\n' "$*" >>"$LEGION_TEST_CALLS"
waiting() { [ -z "${LEGION_TEST_WAITING:-}" ] || printf '%s\n' "$1" >>"$LEGION_TEST_WAITING"; }
case "$*" in
"models --extension "*" --extension "*" --extension "*" --json")
  if [ -n "${LEGION_TEST_LOAD_NO:-}" ]; then echo LEGION_PLUGIN_LOADED=no >&2; exit 0; fi
  envoy=$(cd "$3" && pwd -P)
  root=$(cd "$5" && pwd -P)
  printf 'LEGION_PLUGIN_LOADED=yes\nLEGION_PLUGIN_LOADED_FROM=%s\nLEGION_PLUGIN_ENVOY_INTERFACE=1\n' "$(url "$root/dist/legion.js")" >&2
  printf 'LEGION_ENVOY_INTERFACE=1\nLEGION_ENVOY_LOADED_FROM=%s\nLEGION_ENVOY_PUBLISHER=%s\n' "$(url "$envoy/dist/envoy.js")" "$(url "$envoy/dist/envoy.js")" >&2
  if [ -n "${LEGION_PROMPT_AGENTS:-}" ]; then echo LEGION_PROMPT_AGENTS=resolved >&2; fi
  if [ -n "${LEGION_PROMPT_AGENTS:-}" ] && [ -z "${LEGION_SKIP_AGENT_MODELS:-}" ]; then echo LEGION_AGENT_MODELS=resolved >&2; fi
  if [ -n "${LEGION_PROMPT_SKILLS:-}" ]; then echo LEGION_PROMPT_SKILLS=resolved >&2; fi ;;
"models --no-extensions --extension "*" --json")
  if [ -n "${LEGION_TEST_AGENTS_MISSING:-}" ]; then echo LEGION_OMP_AGENTS=missing >&2; else echo LEGION_OMP_AGENTS=available >&2; fi ;;
"setup python --check --json")
  if [ -n "${LEGION_TEST_NO_PYTHON:-}" ] || ! command -v python3 >/dev/null 2>&1; then
    echo '{"available": false, "usingManagedEnv": false, "managedEnvPath": ""}'; exit 1
  fi
  echo '{"available": true}' ;;
"config get retry.modelFallback --json")
  IFS=:
  for overlay in $PI_CONFIG_FILES; do
    case "$overlay" in
    *malformed*)
      printf '%s\n          ^\nerror: Failed to parse config overlay %s: SyntaxError: YAML Parse error\n' "` + strings.Repeat("x", 400) + `" "$overlay" >&2; exit 1 ;;
    *refuses-late*) trap 'echo "malformed overlay" >&2; exit 1' TERM; waiting "config get $overlay"; sleep 30 & wait ;;
    *slow*) waiting "config get $overlay"; exec sleep 30 ;;
    esac
  done
  unset IFS
  if [ -n "${LEGION_TEST_FALLBACK_FAIL:-}" ]; then
    echo "fake omp: config get retry.modelFallback failed" >&2; exit 1
  fi
  if [ -n "${LEGION_TEST_FALLBACK_ON:-}" ]; then value=true; else value=false; fi
  printf '{"key":"retry.modelFallback","value":%s,"type":"boolean"}\n' "$value" ;;
"--version")
  if [ -n "${LEGION_TEST_VERSION_FAIL:-}" ]; then echo "fake omp: --version failed" >&2; exit 1; fi
  if [ -n "${LEGION_TEST_VERSION_SLOW:-}" ]; then waiting 'omp --version'; exec sleep 30; fi
  printf 'omp/18.18.6\nthe fake omp of probe_image_test.go\n' ;;
"--help")
  if [ -n "${LEGION_TEST_HELP_FAIL:-}" ]; then echo "fake omp: --help failed" >&2; exit 1; fi
  if [ -n "${LEGION_TEST_HELP_SLOW:-}" ]; then waiting 'omp --help'; exec sleep 30; fi
  printf 'omp v18.18.6\n\nFLAGS\n  -r, --resume=<value>      Resume a session (by ID prefix, path, or picker if omitted)\n'
  if [ -n "${LEGION_TEST_NO_SESSION_ID:-}" ]; then
    printf '      --fork=<value>        Start a session under a new id, as --session-id does\n'
  else
    printf '      --session-id=<value>  Start a new session under this id (a lowercase UUID)\n'
  fi
  if [ -n "${LEGION_TEST_NO_RESUME_IN_CWD:-}" ]; then
    printf '      --fork=<value>        Resume in the current working directory, as --resume-in-cwd does\n'
  else
    printf '      --resume-in-cwd       Resume in the current working directory\n'
  fi ;;
"--mode rpc --no-session --no-extensions --no-skills --no-rules --no-lsp --no-tools")
  if [ -n "${LEGION_TEST_SESSION_ACCEPTS:-}" ]; then exit 0; fi
  echo "Invalid $OMP_SESSION_STORAGE for OMP_SESSION_STORAGE" >&2; exit 1 ;;
*) echo "Invalid $OMP_SESSION_STORAGE for OMP_SESSION_STORAGE" >&2; exit 1 ;;
esac
`
	if err := execfile.Write(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write the fake omp: %v", err)
	}
	return path
}

// thisBinarysContract is the daemon API contract this binary speaks, as a manifest writes it.
var thisBinarysContract = strconv.Itoa(api.DaemonAPIVersion())

// image is the worker image's two plugin roots, which every probe-image run is given, the
// claude-envoy root and Claude Code pin the Claude lane and the claude-code row check, its bin of
// stubbed binaries, first on PATH, and its profile's plugin lock.
type image struct{ legion, envoy, claude, pin, bin, lock string }

// flags are the run's two root flags and its two Claude flags, then extra.
func (i image) flags(extra ...string) []string {
	return append([]string{"--plugin-root", i.legion, "--envoy-plugin-root", i.envoy, "--claude-root", i.claude, "--claude-code-pin", i.pin}, extra...)
}

// without removes a stubbed binary from the image's PATH.
func (i image) without(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(i.bin, name)); err != nil {
		t.Fatal(err)
	}
}

// install writes an executable stub over one of the image's stubbed binaries.
func (i image) install(t *testing.T, name, script string) {
	t.Helper()
	if err := execfile.Write(filepath.Join(i.bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// inImage sets this process's environment to the worker image's: a HOME whose `legion` profile
// links neither plugin (a pod names both as explicit extensions, and a linked one would load
// twice) and whose plugin lock enables the CodeGraph plugin, the Legion manifest and the
// claude-envoy manifest declaring contract, the Claude Code pin, LEGION_OMP_PATH set to omp, and a
// PATH that is one bin alone, stubbing every binary the capability check's image rows look for —
// alone, not ahead of the process's PATH, since a runner's own python3 behind the stubs would
// answer for one a test removed. No `claude` is among them: the image carries none. The `sh` the
// probes run their scripts with, and the `sleep` a stand-in that must be stopped runs, are linked
// into that bin from the ones on the process's PATH.
func inImage(t *testing.T, contract, omp string) image {
	t.Helper()
	home := t.TempDir()
	roots := image{
		legion: filepath.Join(home, "pi-legion"), envoy: filepath.Join(home, "pi-envoy"),
		claude: capabilitiestest.ClaudeRoot(t, contract), pin: capabilitiestest.ClaudeCodePin(t),
		bin: t.TempDir(), lock: capabilitiestest.LockPath(home),
	}
	for _, plugin := range []struct{ root, manifest string }{
		{roots.legion, `{"name":"@sjawhar/pi-legion","version":"1.57.0","legion":{"daemonApiVersion":` + contract + `}}`},
		{roots.envoy, `{"name":"@sjawhar/pi-envoy","version":"1.57.0"}`},
	} {
		if err := os.MkdirAll(plugin.root, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(plugin.root, "package.json"), []byte(plugin.manifest), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	capabilitiestest.WriteLock(t, home, capabilitiestest.CodeGraphLock)
	capabilitiestest.InstallBinaries(t, roots.bin)
	for _, name := range []string{"sh", "sleep"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(roots.bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("OMP_PROFILE", "legion")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("LEGION_OMP_PATH", omp)
	t.Setenv("PATH", roots.bin)
	t.Chdir(t.TempDir())
	return roots
}

// ompMarks are the OK line's omp-version, omp-session-id and omp-resume-in-cwd marks under a
// stubbed image whose omp prints omp/18.18.6 for --version and lists both flags in its help.
const ompMarks = " omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken"

// capabilityMarks are the OK line's marks after agent-models under a stubbed image whose omp
// says model fallback is off, with ompMarks after them.
const capabilityMarks = " capabilities=checked model-fallback=off" + ompMarks + " daemon-api-version="

// okLineOf is the OK line of a run that passes over the stubbed image, session-storage in state.
func okLineOf(omp, state string) string {
	return "probe-image: OK (" + omp + ") session-storage=" + state + " extensions=discovered agent-models=resolved" + capabilityMarks + thisBinarysContract + "\n"
}

// probeImage runs `legion probe-image` with args and answers its exit code, stdout and stderr.
func probeImage(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "probe-image"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// With --role-namespaces the probe runs a role generation's namespaces first
// (launcher.CheckRoleNamespaces, whose own test runs a whole generation) and refuses, exit 1,
// naming the check, when it fails; here its layout cannot be made, since the directory named is a
// file. Nothing of the image's launch probes runs: no Oh My Pi is named at all.
func TestProbeImageRefusesWhenTheRoleNamespaceCheckFails(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_OMP_PATH", "")
	code, stdout, stderr := probeImage("--plugin-root", t.TempDir(), "--envoy-plugin-root", t.TempDir(), "--role-namespaces", file)
	if code != 1 || !strings.Contains(stderr, "legion probe-image: role namespaces: make the probe's layout") || stdout != "" {
		t.Errorf("probe-image with a failing role-namespace check = %d, stdout %q, stderr %q; want exit 1 naming the check", code, stdout, stderr)
	}
}

func TestProbeImageRefusesANegativeProbeBudget(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := probeImage("--plugin-root", t.TempDir(), "--envoy-plugin-root", t.TempDir(), "--probe-budget", "-1s")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "--probe-budget must not be negative") {
		t.Fatalf("probe-image with a negative budget = %d, stdout %q, stderr %q; want exit 1 naming --probe-budget", code, stdout, stderr)
	}
}

// tableLines are stdout's lines before the NATS user line and the OK line: the capability table.
// Each is one row of capabilities.Table, rendered by its Line, so stdout is split on the row shape.
func tableLines(stdout string) []string {
	var lines []string
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, "probe-image: capability ") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

// As the worker image's build runs it, with no contract named, the command holds the image's plugin
// to the contract this binary speaks, prints the capability table — one line per row of the
// declared list, in its order, every image row present, codegraph with the CLI on PATH and the
// plugin enabled in profile's lock — and then the OK line the daemon's probe Sandbox reads,
// carrying the capabilities and model-fallback marks, with nothing between them.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImagePrintsTheTableAndTheOKLineWithThisBinarysContract(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)

	code, stdout, stderr := probeImage(img.flags()...)

	if code != 0 {
		t.Fatalf("probe-image exited %d: %s", code, stderr)
	}
	table := tableLines(stdout)
	if len(table) != len(capabilities.Table) {
		t.Fatalf("stdout carries %d capability lines, want one per row (%d):\n%s", len(table), len(capabilities.Table), stdout)
	}
	for i, row := range capabilities.Table {
		if prefix := "probe-image: capability " + string(row.Name) + ": "; !strings.HasPrefix(table[i], prefix) {
			t.Errorf("capability line %d = %q, want row %s: the table's order", i, table[i], row.Name)
		}
		if row.Site == capabilities.SiteImage && !strings.HasPrefix(table[i], "probe-image: capability "+string(row.Name)+": "+capabilities.StatusPresent+" (") {
			t.Errorf("capability line %d = %q, want %s %s", i, table[i], row.Name, capabilities.StatusPresent)
		}
	}
	codegraph := "probe-image: capability codegraph: present (" + filepath.Join(img.bin, "codegraph") + " on PATH; @bopstack/pi-codegraph enabled in " + img.lock + ")"
	if !slices.Contains(table, codegraph) {
		t.Errorf("table = %q, want the codegraph line %q", table, codegraph)
	}
	okLine := "probe-image: OK (" + omp + ") session-storage=probed extensions=discovered agent-models=resolved" + capabilityMarks + thisBinarysContract + "\n"
	if want := strings.Join(table, "\n") + "\n" + okLine; stdout != want {
		t.Fatalf("stdout = %q, want the table, then the OK line %q, and nothing else", stdout, okLine)
	}
}

// The daemon's probe Sandbox passes its own contract, which the image's plugin must declare.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageHoldsThePluginToTheContractItIsAskedFor(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, "2", omp)

	code, stdout, stderr := probeImage(img.flags("--daemon-api-version", "2")...)
	if code != 0 || !strings.HasSuffix(stdout, " daemon-api-version=2\n") {
		t.Fatalf("probe-image --daemon-api-version 2 over a plugin declaring 2 = %d %q %q, want the OK line confirming 2", code, stdout, stderr)
	}

	code, stdout, stderr = probeImage(img.flags("--daemon-api-version", "4")...)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "speaks daemon API contract 2; this daemon requires 4") {
		t.Fatalf("probe-image --daemon-api-version 4 over a plugin declaring 2 = %d %q %q, want exit 1 naming both contracts and no OK line", code, stdout, stderr)
	}
}

// lastContractWithoutDefaultBranch is the last daemon API contract whose pod `workspace-init
// provision` took no `--default-branch`: the `legion` of an image built at it exits 2 on the flag
// every issue pod's init container now passes.
const lastContractWithoutDefaultBranch = 25

// An image built before the init container named the repository's default branch carries a
// pi-legion declaring that older contract, so the daemon's probe Sandbox, asking for this binary's
// own, refuses it by both numbers before any issue pod runs that image's `workspace-init`.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageRefusesAnImageWhoseWorkspaceInitTakesNoDefaultBranch(t *testing.T) {
	if api.DaemonAPIVersion() <= lastContractWithoutDefaultBranch {
		t.Fatalf("DaemonAPIVersion is %d: the pod's --default-branch needs a contract above %d, or an image whose workspace-init rejects the flag passes the probe",
			api.DaemonAPIVersion(), lastContractWithoutDefaultBranch)
	}
	old := strconv.Itoa(lastContractWithoutDefaultBranch)
	img := inImage(t, old, imageOmp(t))
	code, stdout, stderr := probeImage(img.flags("--daemon-api-version", thisBinarysContract)...)
	if want := "speaks daemon API contract " + old + "; this daemon requires " + thisBinarysContract; code != 1 || stdout != "" || !strings.Contains(stderr, want) {
		t.Fatalf("probe-image --daemon-api-version %s over an image at %s = %d %q %q, want exit 1 with %q and no OK line", thisBinarysContract, old, code, stdout, stderr, want)
	}
}

// lastContractWithoutGhBundles is the last daemon API contract whose image carries no `gh`
// wrapper at /opt/legion/bin/gh and whose `legion` has no `gh` or `git-credential` command: 29,
// main's contract when this work took the number above it (pi-legion v10.5.0 declares it). A
// role of an image built at it runs the real gh on one owner's files, and its clone's
// `legion git-credential` helper exits 2.
const lastContractWithoutGhBundles = 29

// An image built before per-owner gh bundles carries a pi-legion declaring that older contract, so
// the daemon's probe Sandbox, asking for this binary's own, refuses it by both numbers before any
// issue pod runs that image's git.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageRefusesAnImageWithoutTheGhWrapper(t *testing.T) {
	if api.DaemonAPIVersion() <= lastContractWithoutGhBundles {
		t.Fatalf("DaemonAPIVersion is %d: per-owner gh bundles need a contract above %d, or an image without legion gh and legion git-credential passes the probe",
			api.DaemonAPIVersion(), lastContractWithoutGhBundles)
	}
	old := strconv.Itoa(lastContractWithoutGhBundles)
	img := inImage(t, old, imageOmp(t))
	code, stdout, stderr := probeImage(img.flags("--daemon-api-version", thisBinarysContract)...)
	if want := "speaks daemon API contract " + old + "; this daemon requires " + thisBinarysContract; code != 1 || stdout != "" || !strings.Contains(stderr, want) {
		t.Fatalf("probe-image --daemon-api-version %s over an image at %s = %d %q %q, want exit 1 with %q and no OK line", thisBinarysContract, old, code, stdout, stderr, want)
	}
}

// lastContractWithoutRepositoryCache is the last daemon API contract whose image's `legion` has no
// `workspace-init cache`, which every repository cache pod runs: 31, the issue repository's.
const lastContractWithoutRepositoryCache = 31

// An image built before the repository cache carries a pi-legion declaring that older contract, so
// the daemon's probe Sandbox, asking for this binary's own, refuses it by both numbers before any
// cache pod runs that image's `legion workspace-init cache` and exits 2 on the unknown subcommand.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageRefusesAnImageWithoutTheRepositoryCache(t *testing.T) {
	if api.DaemonAPIVersion() <= lastContractWithoutRepositoryCache {
		t.Fatalf("DaemonAPIVersion is %d: the cache pod's workspace-init cache needs a contract above %d, or an image without it passes the probe",
			api.DaemonAPIVersion(), lastContractWithoutRepositoryCache)
	}
	old := strconv.Itoa(lastContractWithoutRepositoryCache)
	img := inImage(t, old, imageOmp(t))
	code, stdout, stderr := probeImage(img.flags("--daemon-api-version", thisBinarysContract)...)
	if want := "speaks daemon API contract " + old + "; this daemon requires " + thisBinarysContract; code != 1 || stdout != "" || !strings.Contains(stderr, want) {
		t.Fatalf("probe-image --daemon-api-version %s over an image at %s = %d %q %q, want exit 1 with %q and no OK line", thisBinarysContract, old, code, stdout, stderr, want)
	}
}

//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageProbesTheOmpItIsGiven(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, "/nonexistent/omp")

	code, stdout, stderr := probeImage(img.flags("--omp", omp)...)

	if code != 0 || !strings.HasSuffix(stdout, "\nprobe-image: OK ("+omp+") session-storage=probed extensions=discovered agent-models=resolved"+capabilityMarks+thisBinarysContract+"\n") {
		t.Fatalf("probe-image --omp = %d %q %q, want the OK line naming %s", code, stdout, stderr, omp)
	}
}

// --omp and LEGION_OMP_PATH name the OMP executable, a path, as LEGION_OMP_PATH does for the
// daemon: one whose directory's name holds a space, a quote or a glob character is probed as the
// one file it names, every probe running it as one shell word, and the OK line names it as given.
// Each glob name has a sibling its pattern also matches, holding an omp that fails, so a probe
// that let the shell expand the path would run the other file or hand it the first as an argument.
func TestProbeImageProbesAnOmpWhosePathHoldsAShellCharacter(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	for _, testCase := range []struct{ name, sibling string }{
		{"x y", ""}, {"sq'x", ""}, {"q?x", "qax"}, {"glob[x]", "globx"},
	} {
		for _, how := range []string{"LEGION_OMP_PATH", "--omp"} {
			t.Run(testCase.name+" by "+how, func(t *testing.T) {
				dir := t.TempDir()
				omp := filepath.Join(dir, testCase.name, "omp")
				if err := os.MkdirAll(filepath.Dir(omp), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(imageOmp(t), omp); err != nil {
					t.Fatal(err)
				}
				if testCase.sibling != "" {
					other := filepath.Join(dir, testCase.sibling, "omp")
					if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := execfile.Write(other, []byte("#!/bin/sh\necho 'the omp a glob matched ran' >&2\nexit 97\n"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				var args []string
				if how == "--omp" {
					args = inImage(t, thisBinarysContract, "/nonexistent/omp").flags("--omp", omp)
				} else {
					args = inImage(t, thisBinarysContract, omp).flags()
				}

				code, stdout, stderr := probeImage(args...)

				if code != 0 || !strings.HasSuffix(stdout, "\nprobe-image: OK ("+omp+") session-storage=probed extensions=discovered agent-models=resolved"+capabilityMarks+thisBinarysContract+"\n") {
					t.Fatalf("probe-image with the omp at %s named by %s = %d %q %q, want the OK line naming it", omp, how, code, stdout, stderr)
				}
				if strings.Contains(stderr, "the omp a glob matched ran") {
					t.Errorf("probe-image ran the omp the glob %s also matches: %q", testCase.name, stderr)
				}
			})
		}
	}

	// The other boundary that runs the OMP path: the role overlay read (--role-config-files,
	// capabilities.CheckOverlays), with the omp and the role's overlay under one directory whose
	// name holds a space, a quote and a '?'.
	t.Run("the role overlays under x y'q?x", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "x y'q?x")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		omp, overlay := filepath.Join(dir, "omp"), filepath.Join(dir, "implementer.yml")
		if err := os.Rename(imageOmp(t), omp); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(overlay, []byte("retry:\n  modelFallback: true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		seen := filepath.Join(t.TempDir(), "seen")
		t.Setenv("LEGION_TEST_SEEN", seen)
		// No PI_CONFIG_FILES of the operator's: the caller's own (a dev box's omp config) would be
		// the role's list's head, and Oh My Pi would read the role's file alone only once.
		t.Setenv("PI_CONFIG_FILES", "")

		code, stdout, stderr := probeImage(inImage(t, thisBinarysContract, "/nonexistent/omp").flags("--omp", omp, "--pod-safety", "--role-config-files", "implementer="+overlay)...)

		if code != 0 || !strings.Contains(stdout, "\nprobe-image: OK ("+omp+") ") {
			t.Fatalf("probe-image with the omp at %s and its overlay = %d %q %q, want the OK line naming it", omp, code, stdout, stderr)
		}
		raw, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal(err)
		}
		// With no PI_CONFIG_FILES of the operator's (emptied above), the role's whole list is its
		// one file, so Oh My Pi reads it twice: alone, and as the whole list.
		if got := len(regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(overlay)+` written file$`).FindAllString(string(raw), -1)); got != 2 {
			t.Errorf("Oh My Pi ran %d times on the implementer's overlay %s, want twice (alone and as the whole list): %q", got, overlay, raw)
		}
	})
}

// The image build's probe, which has none of the operator's model configuration, skips the agents'
// models, and its OK line says so, which the daemon's probe Sandbox refuses at boot.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageWithSkipAgentModelsSaysSoOnTheOKLine(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)

	code, stdout, stderr := probeImage(img.flags("--skip-agent-models")...)

	if want := "\nprobe-image: OK (" + omp + ") session-storage=probed extensions=discovered agent-models=skipped" + capabilityMarks + thisBinarysContract + "\n"; code != 0 || !strings.HasSuffix(stdout, want) {
		t.Fatalf("probe-image --skip-agent-models = %d %q %q, want the OK line %q", code, stdout, stderr, want)
	}
}

// An image built for a deployment that turns Oh My Pi's browser off carries no Chromium: without
// --skip-browser the probe refuses it on the browser row, and with the flag it passes, its table's
// browser row unchecked and its OK line's capabilities mark browser-skipped, which the daemon's
// probe Sandbox refuses (bootprobe.Capabilities is not CapabilitiesAll).
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageWithSkipBrowserPassesAnImageWithNoBrowser(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	img.without(t, "chromium")

	code, stdout, stderr := probeImage(img.flags("--skip-agent-models")...)
	if code != 1 || !strings.HasSuffix(stderr, "legion probe-image: capability browser is missing: chromium is not on PATH, and PUPPETEER_EXECUTABLE_PATH names no executable\n") {
		t.Fatalf("probe-image without --skip-browser = %d %q %q, want exit 1 on the browser row", code, stdout, stderr)
	}

	code, stdout, stderr = probeImage(img.flags("--skip-agent-models", "--skip-browser")...)

	want := "\nprobe-image: OK (" + omp + ") session-storage=probed extensions=discovered agent-models=skipped capabilities=browser-skipped model-fallback=off" + ompMarks + " daemon-api-version=" + thisBinarysContract + "\n"
	if code != 0 || !strings.HasSuffix(stdout, want) {
		t.Fatalf("probe-image --skip-browser = %d %q %q, want the OK line %q", code, stdout, stderr, want)
	}
	if row := "probe-image: capability browser: " + capabilities.StatusUnchecked + " (not checked (--skip-browser): "; !strings.Contains(stdout, row) {
		t.Errorf("stdout = %q, want the browser row %q…", stdout, row)
	}
	if got := bootprobe.Capabilities(stdout); got != bootprobe.CapabilitiesBrowserSkipped {
		t.Errorf("Capabilities(%q) = %q, want %q, which the daemon's probe refuses", stdout, got, bootprobe.CapabilitiesBrowserSkipped)
	}
}

// The OK line's model-fallback mark is what the image's Oh My Pi answers for retry.modelFallback
// under the probe's environment: off by default, on when the operator's configuration turns it
// on, and "unread" when Oh My Pi cannot answer at all — the probe does not refuse the run for
// that alone, so a broken omp (or a transient one) never blocks the build; it warns on stderr
// instead and still certifies the image, leaving the capability report's own row open.
func TestProbeImageMarksTheOKLineWithTheModelFallbackItRead(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	for mark, on := range map[string]bool{"off": false, "on": true} {
		t.Run(mark, func(t *testing.T) {
			if on {
				t.Setenv("LEGION_TEST_FALLBACK_ON", "1")
			}

			code, stdout, stderr := probeImage(img.flags()...)

			if want := " capabilities=checked model-fallback=" + mark + ompMarks + " daemon-api-version=" + thisBinarysContract + "\n"; code != 0 || !strings.HasSuffix(stdout, want) {
				t.Fatalf("probe-image = %d %q %q, want the OK line ending %q", code, stdout, stderr, want)
			}
		})
	}
	t.Run("unread", func(t *testing.T) {
		t.Setenv("LEGION_TEST_FALLBACK_FAIL", "1")

		code, stdout, stderr := probeImage(img.flags()...)

		if want := " capabilities=checked model-fallback=unread" + ompMarks + " daemon-api-version=" + thisBinarysContract + "\n"; code != 0 || !strings.HasSuffix(stdout, want) {
			t.Fatalf("probe-image = %d %q %q, want the OK line ending %q", code, stdout, stderr, want)
		}
		if !strings.Contains(stderr, "legion probe-image: model-fallback not read; the deployment's capability report shows the row open: ") {
			t.Errorf("stderr = %q, want it to warn that model-fallback was not read", stderr)
		}
	})
}

// The OK line's omp-session-id and omp-resume-in-cwd marks say whether the image's Oh My Pi's own
// help lists each flag in its flags table, under the probe's environment, read from one help, and
// its omp-version mark the first line that Oh My Pi prints for --version: taken when the help
// lists the flag; absent when it lists none, though a description mentions it; unread for both
// when the help fails, which the probe does not refuse the run for — it warns on stderr and still
// prints its OK line, exit 0, so the daemon that reads the marks decides. A version it cannot read
// is unread the same way.
func TestProbeImageMarksTheOKLineWithWhetherOhMyPiTakesSessionFlags(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	// A read's failure names the omp as probe-image launches it, one shell word (shellprefix.Word):
	// a path holding a space, a quote or a '?' is quoted there.
	launch := shellprefix.Word(omp)
	for _, tc := range []struct {
		name     string
		env      string
		marks    string
		warnings []string
	}{
		{"both taken", "", " omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken", nil},
		{"--session-id absent", "LEGION_TEST_NO_SESSION_ID", " omp-version=omp/18.18.6 omp-session-id=absent omp-resume-in-cwd=taken", nil},
		{"--resume-in-cwd absent", "LEGION_TEST_NO_RESUME_IN_CWD", " omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=absent", nil},
		{"help unread", "LEGION_TEST_HELP_FAIL", " omp-version=omp/18.18.6 omp-session-id=unread omp-resume-in-cwd=unread", []string{
			"legion probe-image: whether Oh My Pi takes --session-id not read; the OK line says omp-session-id=unread, which a daemon that sets runtime.kubernetes.agent_secrets.exchange_audience refuses: " + launch + " --help exited 1: fake omp: --help failed\n",
			"legion probe-image: whether Oh My Pi takes --resume-in-cwd not read; the OK line says omp-resume-in-cwd=unread, which a daemon with an Oh My Pi role refuses: " + launch + " --help exited 1: fake omp: --help failed\n",
		}},
		{"version unread", "LEGION_TEST_VERSION_FAIL", " omp-version=unread omp-session-id=taken omp-resume-in-cwd=taken", []string{
			"legion probe-image: Oh My Pi's version not read; the OK line says omp-version=unread: " + launch + " --version exited 1: fake omp: --version failed\n",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv(tc.env, "1")
			}

			code, stdout, stderr := probeImage(img.flags()...)

			if want := " model-fallback=off" + tc.marks + " daemon-api-version=" + thisBinarysContract + "\n"; code != 0 || !strings.HasSuffix(stdout, want) {
				t.Fatalf("probe-image = %d %q %q, want exit 0 and the OK line ending %q", code, stdout, stderr, want)
			}
			if len(tc.warnings) == 0 && strings.Contains(stderr, " not read;") {
				t.Errorf("stderr = %q, want no warning of a mark not read", stderr)
			}
			for _, warning := range tc.warnings {
				if !strings.Contains(stderr, warning) {
					t.Errorf("stderr = %q, want the warning %q", stderr, warning)
				}
			}
		})
	}
}

// A capability the image lacks fails the probe after the launch probes passed: the whole table is
// printed, the rows the image carries saying so (present), the missing row saying why; stderr names
// the missing capability; exit 1; no OK line. Each image row is checked where it is checked: Python
// by Oh My Pi's own answer — which, as in the image, says unavailable without a python3, and under
// $LEGION_TEST_NO_PYTHON says so with python3 on PATH, so the row is the answer, not the PATH — the
// browser by running what PUPPETEER_EXECUTABLE_PATH names, as Oh My Pi would, CodeGraph by the
// profile's plugin lock, the toolchain by PATH.
//
//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
func TestProbeImageRefusesAnImageMissingACapability(t *testing.T) {
	for name, testCase := range map[string]struct {
		setup   func(t *testing.T, img image)
		missing []string
	}{
		"python3 off PATH":                         {func(t *testing.T, img image) { img.without(t, "python3") }, []string{"eval-python", "toolchain"}},
		"Oh My Pi's Python unavailable":            {func(t *testing.T, img image) { t.Setenv("LEGION_TEST_NO_PYTHON", "1") }, []string{"eval-python"}},
		"PUPPETEER_EXECUTABLE_PATH naming nothing": {func(t *testing.T, img image) { t.Setenv("PUPPETEER_EXECUTABLE_PATH", "/nonexistent/chromium") }, []string{"browser"}},
		"the CodeGraph plugin not in the lock": {func(t *testing.T, img image) {
			if err := os.WriteFile(img.lock, []byte(`{"plugins":{"@sjawhar/pi-legion":{"enabled":true}}}`), 0o644); err != nil {
				t.Fatal(err)
			}
		}, []string{"codegraph"}},
		"gopls off PATH": {func(t *testing.T, img image) { img.without(t, "gopls") }, []string{"lsp"}},
	} {
		t.Run(name, func(t *testing.T) {
			omp := imageOmp(t)
			img := inImage(t, thisBinarysContract, omp)
			testCase.setup(t, img)

			code, stdout, stderr := probeImage(img.flags()...)

			if code != 1 || strings.Contains(stdout, "probe-image: OK") {
				t.Fatalf("probe-image = %d %q %q, want exit 1 and no OK line", code, stdout, stderr)
			}
			for _, missing := range testCase.missing {
				if !strings.Contains(stderr, "capability "+missing+" is missing: ") {
					t.Errorf("stderr = %q, want it to name capability %s missing", stderr, missing)
				}
				if !strings.Contains(stdout, "probe-image: capability "+missing+": missing (") {
					t.Errorf("stdout = %q, want the %s row saying missing", stdout, missing)
				}
			}
			if len(tableLines(stdout)) != len(capabilities.Table) {
				t.Errorf("stdout carries %d capability lines, want the whole table (%d) however many rows are missing", len(tableLines(stdout)), len(capabilities.Table))
			}
			for _, row := range capabilities.Table {
				if row.Site == capabilities.SiteImage && !slices.Contains(testCase.missing, string(row.Name)) && !strings.Contains(stdout, "probe-image: capability "+string(row.Name)+": "+capabilities.StatusPresent+" (") {
					t.Errorf("stdout = %q, want the %s row still %s", stdout, row.Name, capabilities.StatusPresent)
				}
			}
		})
	}
}

// A probe pod's NATS_NKEY_SEED_FILE names the providers Secret's seed: the command names that seed's
// user, by its public key alone, on the line before the OK line and after the capability table,
// for the daemon to compare with its own; a seed that is not a user's is refused before any probe
// runs. Neither output carries a seed.
func TestProbeImageNamesTheUserOfTheSeedItsPointerNames(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	seed, public := testnkeys.User(t)
	t.Setenv("NATS_NKEY_SEED_FILE", testnkeys.SeedFile(t, seed+"\n"))

	code, stdout, stderr := probeImage(img.flags()...)

	table := tableLines(stdout)
	want := strings.Join(table, "\n") + "\nprobe-image: nats-nkey-user=" + public + "\nprobe-image: OK (" + omp + ") session-storage=probed extensions=discovered agent-models=resolved" + capabilityMarks + thisBinarysContract + "\n"
	if code != 0 || len(table) != len(capabilities.Table) || stdout != want || strings.Contains(stdout+stderr, seed) {
		t.Fatalf("probe-image with a user seed = %d %q %q, want the table, then the user and OK lines %q, and no seed", code, stdout, stderr, want)
	}

	account := testnkeys.Account(t)
	file := testnkeys.SeedFile(t, account)
	t.Setenv("NATS_NKEY_SEED_FILE", file)
	code, stdout, stderr = probeImage(img.flags()...)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "NATS_NKEY_SEED_FILE ("+file+") holds an nkey seed that is not a user's") || strings.Contains(stderr, account) {
		t.Fatalf("probe-image with an account seed = %d %q %q, want exit 1 naming the pointer, no OK line and no seed", code, stdout, stderr)
	}
}

// The pointer is read as the daemon reads its seed (natsauth.Seed): the pod's mount, root's and
// 0440 under fsGroup, is read through the group (config.ReadGroupSecretPointer's test; a test
// cannot make a file root's), and a file the probe's own uid owns is held to 0600.
func TestProbeImageReadsTheSeedPointerByTheDaemonsModeRule(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	seed, _ := testnkeys.User(t)
	file := testnkeys.SeedFile(t, seed+"\n")
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NATS_NKEY_SEED_FILE", file)

	code, stdout, stderr := probeImage(img.flags()...)

	if want := "NATS_NKEY_SEED_FILE " + file + " is readable by its group or others (mode 0640); chmod 0600 it"; code != 1 || stdout != "" || !strings.Contains(stderr, want) || strings.Contains(stderr, seed) {
		t.Fatalf("probe-image with a 0640 seed it owns = %d %q %q, want exit 1 saying %q and no seed", code, stdout, stderr, want)
	}
}

// With --provider-env-dir, as the probe Sandbox runs it when provider keys are configured, every
// probe's Oh My Pi gets each key as a worker's shim exports it, so an agent keyed only through the
// providers Secret resolves as it would in a worker; a key the environment already names is refused
// as the shim refuses it, before any probe runs.
func TestProbeImageWithAProviderEnvDirExportsTheKeysAsTheShimDoes(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	providers := t.TempDir()
	if err := os.WriteFile(filepath.Join(providers, "TEST_PROVIDER_KEY"), []byte("from-the-secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("LEGION_TEST_KEY_SEEN", seen)

	code, stdout, stderr := probeImage(img.flags("--provider-env-dir", providers)...)

	if code != 0 || !strings.Contains(stdout, "\nprobe-image: OK (") {
		t.Fatalf("probe-image --provider-env-dir = %d %q %q, want the OK line", code, stdout, stderr)
	}
	raw, err := os.ReadFile(seen)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range strings.Fields(string(raw)) {
		if key != "from-the-secret" {
			t.Errorf("a probe's Oh My Pi had TEST_PROVIDER_KEY=%q, want the Secret's", key)
		}
	}
	if len(strings.Fields(string(raw))) < 3 {
		t.Fatalf("Oh My Pi ran %d times, want the three probes: %q", len(strings.Fields(string(raw))), raw)
	}

	t.Setenv("TEST_PROVIDER_KEY", "already-set")
	if err := os.Remove(seen); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = probeImage(img.flags("--provider-env-dir", providers)...)
	if code != 1 || stdout != "" || !strings.Contains(stderr, "TEST_PROVIDER_KEY") {
		t.Fatalf("probe-image --provider-env-dir over a set TEST_PROVIDER_KEY = %d %q %q, want exit 1 naming the key", code, stdout, stderr)
	}
	if _, err := os.Stat(seen); !os.IsNotExist(err) {
		t.Errorf("Oh My Pi ran before the refusal (%v)", err)
	}
}

// With --pod-safety, as the daemon's probe Sandbox runs it, every probe runs Oh My Pi on the pod's
// baseline, as a pod's shim starts it: PI_CONFIG_FILES the operator's own, which the baseline
// leaves alone, and OMP_SESSION_STORAGE set to file where the pod
// leaves it unset. Without it, as the image's build runs it, the probes run on the environment as
// it is. The session-storage probe exports its own OMP_SESSION_STORAGE over either, on its one
// run, so that value is counted once and the baseline's (or none) on every other run.
func TestProbeImageWithPodSafetyProbesOnThePodsBaseline(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	// The operator's overlay, at a path nothing on this machine holds, so "absent" is the probe's
	// doing and not the machine's.
	operator := filepath.Join(t.TempDir(), "operator.yml")
	t.Setenv("PI_CONFIG_FILES", operator)
	for name, tc := range map[string]struct {
		args     []string
		overlays *regexp.Regexp
		sessions string
	}{
		"--pod-safety": {img.flags("--pod-safety"), regexp.MustCompile(`^` + regexp.QuoteMeta(operator) + ` absent$`), "file"},
		"bare":         {img.flags(), regexp.MustCompile(`^` + regexp.QuoteMeta(operator) + ` absent$`), "unset"},
	} {
		t.Run(name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "seen")
			t.Setenv("LEGION_TEST_SEEN", seen)
			code, stdout, stderr := probeImage(tc.args...)
			if code != 0 || !strings.Contains(stdout, "\nprobe-image: OK (") {
				t.Fatalf("probe-image %v = %d %q %q, want the OK line", tc.args, code, stdout, stderr)
			}
			raw, err := os.ReadFile(seen)
			if err != nil {
				t.Fatal(err)
			}
			runs := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(runs) < 3 {
				t.Fatalf("Oh My Pi ran %d times, want the three probes: %q", len(runs), runs)
			}
			sessions := map[string]int{}
			for _, run := range runs {
				// The record is PI_CONFIG_FILES, whether its first overlay exists, and
				// OMP_SESSION_STORAGE, a space apart: the overlays are paths, which hold a space
				// wherever the test's temporary directory does, so the record is read from its end.
				last := strings.LastIndexByte(run, ' ')
				if last < 0 || strings.LastIndexByte(run[:last], ' ') < 0 || !tc.overlays.MatchString(run[:last]) {
					t.Errorf("a probe ran Oh My Pi with %q, want %s", run, tc.overlays)
					continue
				}
				sessions[run[last+1:]]++
			}
			if want := map[string]int{tc.sessions: len(runs) - 1, "legion-launch-probe": 1}; !maps.Equal(sessions, want) {
				t.Errorf("the probes ran Oh My Pi with OMP_SESSION_STORAGE %v, want %v: the session-storage probe's own value once, %q otherwise", sessions, want, tc.sessions)
			}
		})
	}
}

// With --role-config-files, as the daemon's probe Sandbox passes it for each role role_config_files
// names, the probe reads that role's PI_CONFIG_FILES as the role's Oh My Pi starts on it — the
// operator's overlays, then the role's own — and runs Oh My Pi on each
// of the role's files alone and then on the whole list, once each; an empty entry of the operator's
// value is skipped, as Oh My Pi skips it. A file it names that the probe cannot read, or Oh My Pi
// exiting non-zero on it, exits 1 after the capability table with the line the daemon refuses its
// boot on, naming the role, the file and Oh My Pi's own error line, and prints no OK line.
func TestProbeImageReadsEachRolesOwnOverlaysAsTheRoleStarts(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	dir := t.TempDir()
	operator, fallback, missing, malformed := filepath.Join(dir, "operator.yml"), filepath.Join(dir, "fallback.yml"), filepath.Join(dir, "missing.yml"), filepath.Join(dir, "malformed.yml")
	for _, file := range []string{operator, fallback, malformed} {
		if err := os.WriteFile(file, []byte("retry:\n  modelFallback: true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{"the operator's overlay": operator, "with a trailing empty entry": operator + ":"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PI_CONFIG_FILES", value)
			seen := filepath.Join(t.TempDir(), "seen")
			t.Setenv("LEGION_TEST_SEEN", seen)
			code, stdout, stderr := probeImage(img.flags("--pod-safety", "--role-config-files", "implementer="+fallback)...)
			if code != 0 || !strings.Contains(stdout, "\nprobe-image: OK (") {
				t.Fatalf("probe-image with the implementer's overlay = %d %q %q, want the OK line", code, stdout, stderr)
			}
			raw, err := os.ReadFile(seen)
			if err != nil {
				t.Fatal(err)
			}
			for what, run := range map[string]*regexp.Regexp{
				"the implementer's PI_CONFIG_FILES": regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(operator+":"+fallback) + ` written file$`),
				"the implementer's file alone":      regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(fallback) + ` written file$`),
			} {
				if got := len(run.FindAllString(string(raw), -1)); got != 1 {
					t.Errorf("Oh My Pi ran %d times on %s, want once: %q", got, what, raw)
				}
			}
		})
	}

	t.Setenv("PI_CONFIG_FILES", operator)
	for _, tc := range []struct {
		name, file, why string
		env             string
	}{
		{name: "a file the probe cannot read", file: missing, why: missing + " cannot be read: stat " + missing + ": no such file or directory"},
		{name: "a directory", file: dir, why: dir + " cannot be read: " + dir + " is not a regular file"},
		{name: "a file Oh My Pi cannot parse", file: malformed,
			why: "Oh My Pi refuses " + malformed + ": error: Failed to parse config overlay " + malformed + ": SyntaxError: YAML Parse error"},
		{name: "Oh My Pi exiting non-zero with no error line", file: fallback, env: "LEGION_TEST_FALLBACK_FAIL",
			why: "Oh My Pi refuses " + fallback + ": exited 1: fake omp: config get retry.modelFallback failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env != "" {
				t.Setenv(tc.env, "1")
			}
			code, stdout, stderr := probeImage(img.flags("--pod-safety", "--role-config-files", "merger="+tc.file)...)
			want := bootprobe.RoleOverlaysRefusedLine("merger", tc.why)
			if code != 1 || strings.Contains(stdout, bootprobe.OKPrefix) || !strings.Contains(stderr, want+"\n") {
				t.Fatalf("probe-image with the merger's %s = %d %q %q, want exit 1, no OK line, and %q", tc.name, code, stdout, stderr, want)
			}
			if role, why, ok := bootprobe.RoleOverlaysRefused(stderr); !ok || role != "merger" || why != tc.why {
				t.Errorf("the daemon reads the refusal as %q %q %v, want the merger and %q", role, why, ok, tc.why)
			}
		})
	}
}

// unreachedProbeBudget is the --probe-budget of a test that cuts a probe: a length no machine's
// load reaches, so the probe's budget context (context.WithTimeout in runProbeImage) ends only when
// its parent does, at the moment probeImageCutOnceLogged passes that parent's deadline.
const unreachedProbeBudget = "1h"

// probeImageCutOnceLogged runs `legion probe-image` with args under a parent context whose deadline
// passes once the file at log holds line, the line a stand-in writes once it has started and waits
// (passedDeadline, passed_deadline_test.go), and answers its exit code, stdout and stderr. Before
// that stand-in runs, the probe starts Oh My Pi and the image's commands several times, each a
// process a loaded machine can start late, so a deadline counted from the probe's start could pass
// before the stand-in began, and cut a step other than the one the test means to cut. Each
// stand-in that waits ends on its own within a minute, so a line that never comes ends the run.
func probeImageCutOnceLogged(log, line string, args ...string) (int, string, string) {
	deadline := newPassedDeadline()
	returned, watched := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watched)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-returned:
				return
			case <-tick.C:
				if raw, _ := os.ReadFile(log); slices.Contains(strings.Split(string(raw), "\n"), line) {
					deadline.pass()
					return
				}
			}
		}
	}()
	var stdout, stderr bytes.Buffer
	code := run(deadline, append([]string{"legion", "probe-image"}, args...), &stdout, &stderr)
	close(returned)
	<-watched
	return code, stdout.String(), stderr.String()
}

// Each step is judged by the probe's deadline as it returns, and what the deadline cut has no
// verdict, which ends nothing, so the later steps still run. A role's overlay read the deadline
// cuts with no answer (an overlay whose path holds `slow`) has no verdict, and so has one that
// answers like a refusal once the deadline's SIGTERM reaches it (`refuses-late`), since that
// refusal may be the deadline's own doing: each exits 75 naming the role's overlays, never exit 1.
// A capability row found missing before the deadline (Oh My Pi's Python unavailable) fails the
// probe, exit 1 with no no-verdict line, beside a later row that the deadline cut (a Chromium that
// never answers its --version, so the browser row is unanswered). In each row the deadline passes
// once the step it cuts has logged that it waits, to $LEGION_TEST_WAITING (probeImageCutOnceLogged).
func TestProbeImageJudgesEachStepByTheDeadlineAsItReturns(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	dir := t.TempDir()
	overlay := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("retry:\n  modelFallback: true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	slow, late := overlay("slow.yml"), overlay("refuses-late.yml")
	for _, tc := range []struct {
		name string
		args []string
		// setup readies the image of the row, and waits is the line the step the deadline cuts
		// writes once it waits.
		setup func(t *testing.T, img image)
		waits string
		code  int
		// noVerdict are what the no-verdict line holds, empty where the line must not be printed,
		// and missing the capability stderr must name missing, empty where none is.
		noVerdict []string
		missing   string
	}{
		{name: "a read the deadline cuts with no answer", args: []string{"--role-config-files", "implementer=" + slow}, waits: "config get " + slow,
			code: bootprobe.NoVerdictExit, noVerdict: []string{"role overlays: implementer: ", "signal: terminated"}},
		{name: "a read that answers like a refusal once the deadline's SIGTERM reaches it", args: []string{"--role-config-files", "implementer=" + late}, waits: "config get " + late,
			code: bootprobe.NoVerdictExit, noVerdict: []string{"role overlays: implementer: Oh My Pi refuses " + late + ": exited 1: malformed overlay"}},
		{name: "a capability row missing before the deadline beside a later row the deadline cut", setup: func(t *testing.T, img image) {
			t.Setenv("LEGION_TEST_NO_PYTHON", "1")
			img.install(t, "chromium", "#!/bin/sh\nprintf 'chromium --version\\n' >>\"$LEGION_TEST_WAITING\"\nexec sleep 30\n")
		}, waits: "chromium --version", code: 1, missing: "eval-python"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			img := inImage(t, thisBinarysContract, imageOmp(t))
			t.Setenv("PI_CONFIG_FILES", "")
			waiting := filepath.Join(t.TempDir(), "waiting")
			t.Setenv("LEGION_TEST_WAITING", waiting)
			if tc.setup != nil {
				tc.setup(t, img)
			}

			code, stdout, stderr := probeImageCutOnceLogged(waiting, tc.waits, img.flags(append(tc.args, "--probe-budget", unreachedProbeBudget)...)...)

			if code != tc.code || strings.Contains(stdout, bootprobe.OKPrefix) {
				t.Fatalf("probe-image = %d, stdout %q, stderr %q; want exit %d and no OK line", code, stdout, stderr, tc.code)
			}
			detail, hasNoVerdict := bootprobe.NoVerdict(stderr)
			if hasNoVerdict != (len(tc.noVerdict) > 0) {
				t.Errorf("stderr %q carries the no-verdict line: %t, want %t", stderr, hasNoVerdict, len(tc.noVerdict) > 0)
			}
			for _, want := range tc.noVerdict {
				if !strings.Contains(detail, want) {
					t.Errorf("the no-verdict line's detail = %q, want it to hold %q", detail, want)
				}
			}
			if role, why, refused := bootprobe.RoleOverlaysRefused(stderr); refused {
				t.Errorf("the daemon reads a refusal of %s's overlays (%q), want none: the deadline cut the read", role, why)
			}
			if tc.missing != "" {
				if !strings.Contains(stderr, "legion probe-image: capability "+tc.missing+" is missing: ") {
					t.Errorf("stderr = %q, want it to name capability %s missing", stderr, tc.missing)
				}
				if row := "probe-image: capability browser: " + capabilities.StatusUnanswered + " ("; !strings.Contains(stdout, row) {
					t.Errorf("stdout = %q, want the row the deadline cut, %q…", stdout, row)
				}
			}
		})
	}
}

// A read of the OK line's omp-version, omp-session-id or omp-resume-in-cwd mark that the probe's
// deadline cuts has no verdict, like every other check: the deadline stops the read's process
// group, so its failure may be the deadline's own doing, and an unread mark would be refused for
// good by a daemon that needs the flag. The probe exits 75 naming the read, prints no OK line, and
// warns of no unread mark. A help read is cut once it waits, and both flag marks are named; a
// version read is cut once it waits, and the help read after it is kept from starting, since ctx
// has ended. In each row the deadline passes once the read it cuts has logged that it waits
// (probeImageCutOnceLogged). A read that fails before the deadline is still unread on the OK line,
// exit 0 (TestProbeImageMarksTheOKLineWithWhetherOhMyPiTakesSessionFlags).
func TestProbeImageJudgesTheOmpMarksReadsByTheDeadline(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	// A read the deadline cuts names the omp as probe-image launches it, one shell word
	// (shellprefix.Word): a path holding a space, a quote or a '?' is quoted there.
	launch := shellprefix.Word(omp)
	for _, tc := range []struct {
		name, env, waits string
		// noVerdict are what the no-verdict line holds.
		noVerdict []string
	}{
		{"a help read the deadline cuts", "LEGION_TEST_HELP_SLOW", "omp --help", []string{"omp-session-id: " + launch + " --help", "omp-resume-in-cwd: " + launch + " --help"}},
		{"a version read the deadline cuts", "LEGION_TEST_VERSION_SLOW", "omp --version", []string{"omp-version: " + launch + " --version", "omp-session-id: ", "omp-resume-in-cwd: "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(tc.env, "1")
			waiting := filepath.Join(t.TempDir(), "waiting")
			t.Setenv("LEGION_TEST_WAITING", waiting)

			code, stdout, stderr := probeImageCutOnceLogged(waiting, tc.waits, img.flags("--probe-budget", unreachedProbeBudget)...)

			if code != bootprobe.NoVerdictExit || strings.Contains(stdout, bootprobe.OKPrefix) {
				t.Fatalf("probe-image = %d, stdout %q, stderr %q; want exit %d and no OK line", code, stdout, stderr, bootprobe.NoVerdictExit)
			}
			detail, hasNoVerdict := bootprobe.NoVerdict(stderr)
			if !hasNoVerdict {
				t.Fatalf("stderr %q carries no no-verdict line", stderr)
			}
			for _, want := range tc.noVerdict {
				if !strings.Contains(detail, want) {
					t.Errorf("the no-verdict line's detail = %q, want it to hold %q", detail, want)
				}
			}
			for _, warning := range []string{
				"legion probe-image: Oh My Pi's version not read;",
				"legion probe-image: whether Oh My Pi takes --session-id not read;",
				"legion probe-image: whether Oh My Pi takes --resume-in-cwd not read;",
			} {
				if strings.Contains(stderr, warning) {
					t.Errorf("stderr = %q, want no warning %q of a mark the deadline cut", stderr, warning)
				}
			}
		})
	}
}

// A --role-config-files value no role could carry is refused as the flags are read, before any
// probe runs: a name outside the role grammar and the controller, a relative file, a value with no
// files.
//
//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
func TestProbeImageRefusesARoleConfigFilesValueNoRoleCarries(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--role-config-files", "Coder=/etc/a.yml"}, `"Coder" is not a role`},
		{[]string{"--role-config-files", "tester=a.yml"}, `tester's overlay "a.yml" is not an absolute path`},
		{[]string{"--role-config-files", "tester"}, `--role-config-files "tester" is not <role>=<file>[:<file>…]`},
	} {
		seen := filepath.Join(t.TempDir(), "seen")
		t.Setenv("LEGION_TEST_SEEN", seen)
		code, stdout, stderr := probeImage(img.flags(tc.args...)...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, tc.want) {
			t.Errorf("probe-image %q = %d %q %q, want exit 2 saying %q", tc.args, code, stdout, stderr, tc.want)
		}
		if _, err := os.Stat(seen); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Oh My Pi ran (%s: %v), want no probe", seen, err)
		}
	}
}

// The probe loads no settings, so its flag takes every role the runtime can name to it: a role of
// the deployment (a name of the role grammar, claim.IsRole) is recorded with its overlays as one of
// Legion's is. Each row reaches the flag as the daemon's boot probe does: the daemon builds a
// role's values with runtime.RoleOverlayValues and writes each as bootprobe.RoleConfigFilesValue
// (internal/runtime/sandbox's probeManifest, which walks every issue role, a role of `roles`
// among them: TestTheRuntimeTakesADeploymentRolesOverlays holds that walk with the same two rows),
// and the probe's flag reads each value (roleConfigFilesFlag.Set). The rows are a role of `roles`
// with its own role_config_files, and an arm with config_files whose experiment names no roles,
// which reaches every issue role, as the `memory` block's arm does.
func TestProbeImageTakesADeploymentRolesOverlays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		own      []string
		variants []runtime.Variant
		want     roleConfigFilesFlag
	}{
		{"a role of roles with its own role_config_files", []string{"/etc/checker.yml"}, nil,
			roleConfigFilesFlag{{role: "checker", files: []string{"/etc/checker.yml"}}}},
		{"an arm with config_files and no roles", nil,
			[]runtime.Variant{{Experiment: "memory", Name: "on", ConfigFiles: []string{"/etc/memory.yml"}, ConfigFilesField: "projects.DEMO.memory.config_files", MemoryBlock: true}},
			roleConfigFilesFlag{{role: "checker", files: []string{"/etc/memory.yml"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var flag roleConfigFilesFlag
			for _, value := range runtime.RoleOverlayValues("checker", tc.own, tc.variants) {
				word := bootprobe.RoleConfigFilesValue("checker", value.Files)
				if err := flag.Set(word); err != nil {
					t.Fatalf("Set(%s) = %v, want nil", word, err)
				}
			}
			if !reflect.DeepEqual(flag, tc.want) {
				t.Errorf("the flag recorded %+v, want %+v", flag, tc.want)
			}
		})
	}
}

// A --role-references value that is not promptrefs.Encode's encoding is refused as the flags are
// read, before any probe runs: resolving the image's own role prompts in its place would pass a
// probe the daemon asked about its own.
func TestProbeImageRefusesRoleReferencesItCannotDecode(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	seen := filepath.Join(t.TempDir(), "seen")
	t.Setenv("LEGION_TEST_SEEN", seen)

	code, stdout, stderr := probeImage(img.flags("--role-references",
		`{"LEGION_PROMPT_AGENTS":{},"LEGION_PROMPT_SKILLS":{},"LEGION_PROMPT_AGENTS":{}}`)...)

	if code != 1 || stdout != "" || !strings.Contains(stderr, "--role-references") || !strings.Contains(stderr, "appears twice") {
		t.Fatalf("probe-image with a repeated kind in --role-references = %d %q %q, want exit 1 naming the flag and the repeated key, and no OK line", code, stdout, stderr)
	}
	if _, err := os.Stat(seen); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Oh My Pi ran (%s: %v), want no probe", seen, err)
	}
}

// Every caller loads the plugins as a pod does, from their roots: the worker image's build and the
// daemon's probe Sandbox. A run without --plugin-root or --envoy-plugin-root is a usage error
// naming the flag, so deleting either from the image's build line fails that build rather than
// probing a lane no pod loads.
func TestProbeImageRefusesWithoutAPluginRoot(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	for _, testCase := range []struct {
		name string
		args []string
		want string
	}{
		{"no roots", nil, "legion probe-image: --plugin-root is required"},
		{"no Envoy plugin root", []string{"--plugin-root", img.legion}, "legion probe-image: --envoy-plugin-root is required"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "seen")
			t.Setenv("LEGION_TEST_SEEN", seen)

			code, stdout, stderr := probeImage(testCase.args...)

			if code != 2 || stdout != "" || !strings.Contains(stderr, testCase.want) {
				t.Fatalf("probe-image %v = %d %q %q, want exit 2 saying %q", testCase.args, code, stdout, stderr, testCase.want)
			}
			if _, err := os.Stat(seen); !os.IsNotExist(err) {
				t.Errorf("Oh My Pi ran before the refusal (%v)", err)
			}
		})
	}
}

func TestProbeImageRefusesWithoutAnOmpOrAContract(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
	img := inImage(t, thisBinarysContract, "")
	code, _, stderr := probeImage(img.flags()...)
	if code != 1 || !strings.Contains(stderr, "set LEGION_OMP_PATH (or pass --omp) to the OMP executable to probe") {
		t.Errorf("probe-image with no OMP = %d %q, want exit 1 naming LEGION_OMP_PATH and --omp", code, stderr)
	}

	t.Setenv("LEGION_OMP_PATH", imageOmp(t))
	for _, value := range []string{"0", "-1", "3x", "", "99999999999999999999"} {
		code, stdout, stderr := probeImage(img.flags("--daemon-api-version", value)...)
		if code != 1 || stdout != "" || !strings.Contains(stderr, `--daemon-api-version must be a positive integer (got "`+value+`")`) {
			t.Errorf("probe-image --daemon-api-version %q = %d %q %q, want exit 1 refusing the value", value, code, stdout, stderr)
		}
	}
}

// The Claude lane runs on every probe, on the claude-envoy root and the Claude Code pin it is given:
// the root's built channel server and each role's generated plugins, its manifest held to the same
// contract the Legion plugin is, and a pin a pod can install and verify. The image carries no
// `claude` — the stubbed bin holds none — and the lane passes without one, the claude-code row
// present and the OK line following.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageRunsTheClaudeLaneOnThePluginAndThePin(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	if _, err := os.Stat(filepath.Join(img.bin, "claude")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the stubbed image carries a claude (%v); the worker image carries none", err)
	}

	code, stdout, stderr := probeImage(img.flags()...)

	okLine := "probe-image: OK (" + omp + ") session-storage=probed extensions=discovered agent-models=resolved" + capabilityMarks + thisBinarysContract + "\n"
	if code != 0 || !strings.HasSuffix(stdout, okLine) {
		t.Fatalf("probe-image = %d %q %q, want exit 0 and the OK line %q", code, stdout, stderr, okLine)
	}
	row := "probe-image: capability claude-code: " + capabilities.StatusPresent + " ("
	if !slices.ContainsFunc(tableLines(stdout), func(line string) bool { return strings.HasPrefix(line, row) }) {
		t.Errorf("table = %q, want a claude-code row starting %q", tableLines(stdout), row)
	}
}

// Every way the image's claude-envoy root or Claude Code pin can be broken is refused before the
// capability table, naming what to rebuild: a root missing either file a worker loads or holding a
// directory in its place, a root whose manifest speaks another daemon API contract or cannot be
// read at all — the same contract probe the Legion plugin's manifest gets — and a pin a pod could
// not install from or could not verify what it installed against: either file absent, a lockfile
// that is not JSON, a range rather than one version, a lockfile out of step with it, one that
// locks no package for this machine (linux-x64 on amd64, linux-arm64 on arm64), locks it at
// another version, or carries no sha512 integrity for it.
//
//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageRefusesABrokenClaudeRootOrPin(t *testing.T) {
	pinned := `"@anthropic-ai/claude-code": "` + capabilitiestest.ClaudeCodeVersion + `"`
	machine := capabilitiestest.ThisMachinesClaudeCodePlatform(t)
	platform := `"node_modules/` + machine.Package + `": {
      "version": "` + capabilitiestest.ClaudeCodeVersion + `"`
	for name, testCase := range map[string]struct {
		breakIt func(t *testing.T, img image)
		want    string
	}{
		"no built channel server": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.claude, "dist", "envoy-channel.js"))
		}, "the claude-envoy root {{root}} holds no dist/envoy-channel.js (stat {{root}}/dist/envoy-channel.js: no such file or directory): a worker on the `claude` backend loads it as Claude Code's plugin directory; build the worker image from this daemon's commit"},
		"no generated Legion plugin for a role": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.claude, "legion", "roles", "tester", "legion", ".claude-plugin", "plugin.json"))
		}, "holds no legion/roles/tester/legion/.claude-plugin/plugin.json"},
		"no generated community plugin for a role": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.claude, "legion", "roles", "implementer", "compound-engineering", ".claude-plugin", "plugin.json"))
		}, "holds no legion/roles/implementer/compound-engineering/.claude-plugin/plugin.json"},
		"a directory for the built channel server": {func(t *testing.T, img image) {
			directoryFor(t, filepath.Join(img.claude, "dist", "envoy-channel.js"))
		}, "holds no dist/envoy-channel.js ({{root}}/dist/envoy-channel.js is not a regular file (mode d"},
		"a directory for a role's generated plugin manifest": {func(t *testing.T, img image) {
			directoryFor(t, filepath.Join(img.claude, "legion", "roles", "merger", "superpowers", ".claude-plugin", "plugin.json"))
		}, "holds no legion/roles/merger/superpowers/.claude-plugin/plugin.json ({{root}}/legion/roles/merger/superpowers/.claude-plugin/plugin.json is not a regular file (mode d"},
		"another daemon API contract": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.claude, "package.json"), `"daemonApiVersion":`+thisBinarysContract, `"daemonApiVersion":2`)
		}, "claude-envoy at {{root}}/package.json (package 1.0.0) speaks daemon API contract 2; this daemon requires " + thisBinarysContract + ". Build the worker image from this daemon's commit."},
		"no manifest at all": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.claude, "package.json"))
		}, "claude-envoy manifest at {{root}}/package.json could not be read"},
		"no pin": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.pin, "package.json"))
		}, "the Claude Code pin cannot be read: open {{pin}}/package.json: no such file or directory: a pod on the `claude` backend installs Claude Code from that pin at launch and verifies what it installed against it, so none could start; build the worker image from this daemon's commit"},
		"no lockfile": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.pin, "package-lock.json"))
		}, "the Claude Code pin cannot be read: open {{pin}}/package-lock.json"},
		"a lockfile that is not JSON": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.pin, "package-lock.json"), `"lockfileVersion": 3,`, `"lockfileVersion": 3,,`)
		}, "the Claude Code pin {{pin}}/package-lock.json is not JSON"},
		"a range for a pin": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.pin, "package.json"), pinned, `"@anthropic-ai/claude-code": "^2.1.0"`)
		}, `the Claude Code pin {{pin}}/package.json pins @anthropic-ai/claude-code at "^2.1.0", not an exact version`},
		"a lockfile out of step with the pin": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.pin, "package.json"), pinned, `"@anthropic-ai/claude-code": "2.1.311"`)
		}, `the Claude Code lockfile {{pin}}/package-lock.json records @anthropic-ai/claude-code at "` + capabilitiestest.ClaudeCodeVersion + `" where {{pin}}/package.json pins 2.1.311`},
		"no package for this machine locked": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.pin, "package-lock.json"), `"node_modules/`+machine.Package+`"`, `"node_modules/`+machine.Package+`-musl"`)
		}, "the Claude Code lockfile {{pin}}/package-lock.json locks no " + machine.Package},
		"this machine's package at another version": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.pin, "package-lock.json"), platform, `"node_modules/`+machine.Package+`": {
      "version": "2.1.309"`)
		}, `locks ` + machine.Package + ` at "2.1.309", not the ` + capabilitiestest.ClaudeCodeVersion + ` {{pin}}/package.json pins`},
		"no integrity for this machine's package": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.pin, "package-lock.json"), `"integrity": "`+machine.Integrity, `"integrity": "sha1-`+strings.TrimPrefix(machine.Integrity, "sha512-"))
		}, "carries no sha512 integrity for " + machine.Package},
	} {
		t.Run(name, func(t *testing.T) {
			img := inImage(t, thisBinarysContract, imageOmp(t))
			testCase.breakIt(t, img)
			want := strings.NewReplacer("{{root}}", img.claude, "{{pin}}", img.pin).Replace(testCase.want)

			code, stdout, stderr := probeImage(img.flags()...)

			if code != 1 || stdout != "" || !strings.Contains(stderr, want) {
				t.Fatalf("probe-image over %s = %d %q %q, want exit 1 saying %q and no table", name, code, stdout, stderr, want)
			}
		})
	}
}

// With neither Claude flag, as the daemon's probe Sandbox runs it, the lane checks the paths the
// worker image carries the claude-envoy root and the Claude Code pin at; an empty flag names no
// directory, and is a usage error naming both flags before any probe runs.
//
//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
func TestProbeImageChecksTheImagesClaudePathsUnlessToldOthers(t *testing.T) {
	img := inImage(t, thisBinarysContract, imageOmp(t))

	code, stdout, stderr := probeImage("--plugin-root", img.legion, "--envoy-plugin-root", img.envoy)

	// The machine running the test may itself be a worker image, which carries the root and passes;
	// either way the run names the image's root, in the row or in the refusal.
	if !strings.Contains(stdout+stderr, "/opt/legion/claude-envoy") {
		t.Errorf("probe-image with no Claude flag = %d %q %q, want it to have checked /opt/legion/claude-envoy", code, stdout, stderr)
	}
	for _, flag := range []string{"--claude-root", "--claude-code-pin"} {
		seen := filepath.Join(t.TempDir(), "seen")
		t.Setenv("LEGION_TEST_SEEN", seen)
		code, stdout, stderr := probeImage(img.flags(flag, "")...)
		if want := "legion probe-image: --claude-root and --claude-code-pin each name a directory"; code != 2 || stdout != "" || !strings.Contains(stderr, want) {
			t.Errorf("probe-image %s '' = %d %q %q, want exit 2 saying %q", flag, code, stdout, stderr, want)
		}
		if _, err := os.Stat(seen); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Oh My Pi ran before the refusal of %s '' (%v)", flag, err)
		}
	}
}

// directoryFor replaces the file at path with an empty directory of the same name.
func directoryFor(t *testing.T, path string) {
	t.Helper()
	remove(t, path)
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

// agentsProbeCall and sessionStorageProbeCall are the lines imageOmp appends to $LEGION_TEST_CALLS
// for a run of the pi.agents probe, which names its probe extension in a temporary directory of
// its own (internal/daemon's writeProbe), and for a run of the session storage probe.
var (
	agentsProbeCall         = regexp.MustCompile(`(?m)^models --no-extensions --extension .*/legion-omp-probe-[^/]+/probe\.mjs --json$`)
	sessionStorageProbeCall = regexp.MustCompile(`(?m)^--mode rpc --no-session --no-extensions --no-skills --no-rules --no-lsp --no-tools$`)
)

// The daemon's boot run (LEGION_IMAGE_PROBE_RUN=boot, which its probe Sandbox sets) makes every
// check runProbeImage makes but the three launch probes whose verdict the image alone decides:
// pi.agents, the session storage probe and the Claude lane. Each row breaks one check, in the
// order runProbeImage makes them, and runs the command twice: with the variable unset, as the
// image build runs it, and with boot. A check the boot run still makes ends both runs alike, and
// then their stdouts differ in the session-storage mark alone; an image that fails one of the
// three fails the run with the variable unset and passes the boot run, whose OK line says
// session-storage=skipped. The table is the list of the boot run's checks: a check added to
// runProbeImage later gets a row here. Its last row runs once, with the variable unset, and holds
// that the command reads the variable from its own process env, not from the env that
// --provider-env-dir gives the probes.
func TestProbeImageMakesEveryCheckButTheThreeLaunchProbesInTheBootRun(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (fixtureenv.Unset, t.Setenv, inImage); it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	seed, public := testnkeys.User(t)
	account := testnkeys.Account(t)
	malformed := filepath.Join(t.TempDir(), "malformed.yml")
	if err := os.WriteFile(malformed, []byte("retry:\n  modelFallback: true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// probed and skipped begin the OK line in each session-storage state, after the line before it.
	probed, skipped := "\nprobe-image: OK ("+omp+") session-storage=probed ", "\nprobe-image: OK ("+omp+") session-storage=skipped "
	// outcome is what one run of a row answers: its exit code, and texts its stdout or stderr
	// holds; where after is set, stdout is the whole capability table, then after, and nothing else.
	type outcome struct {
		code  int
		holds []string
		after string
	}
	// exits is the outcome of a run that exits code, its stdout or stderr holding each of holds.
	exits := func(code int, holds ...string) outcome { return outcome{code: code, holds: holds} }
	// withoutState takes the session-storage mark out of a run's stdout.
	withoutState := strings.NewReplacer(" session-storage=probed", "", " session-storage=skipped", "")
	for _, tc := range []struct {
		name string
		// setup breaks the row's one check over img and answers the command's arguments.
		setup func(t *testing.T, img image) []string
		// cut, where set, is the line the stand-in writes once the step the probe's deadline cuts
		// waits, and each run's deadline passes then (probeImageCutOnceLogged).
		cut string
		// unset and boot are what the run with the variable unset and the run with boot answer.
		unset, boot outcome
		// same: the boot run answers as the unset run, and the row sets no boot.
		same bool
		// once marks the row that runs once, with the variable unset, and holds that its run made
		// the pi.agents and the session storage probes (its LEGION_TEST_CALLS file).
		once bool
	}{
		{name: "an argument", setup: func(t *testing.T, img image) []string { return img.flags("extra") },
			unset: exits(2, "unexpected argument"), same: true},
		{name: "no --plugin-root", setup: func(t *testing.T, img image) []string {
			return []string{"--envoy-plugin-root", img.envoy, "--claude-root", img.claude, "--claude-code-pin", img.pin}
		}, unset: exits(2, "--plugin-root is required"), same: true},
		{name: "no --envoy-plugin-root", setup: func(t *testing.T, img image) []string {
			return []string{"--plugin-root", img.legion, "--claude-root", img.claude, "--claude-code-pin", img.pin}
		}, unset: exits(2, "--envoy-plugin-root is required"), same: true},
		{name: "an empty --claude-root", setup: func(t *testing.T, img image) []string { return img.flags("--claude-root", "") },
			unset: exits(2, "each name a directory"), same: true},
		{name: "a negative --probe-budget", setup: func(t *testing.T, img image) []string { return img.flags("--probe-budget", "-1s") },
			unset: exits(1, "--probe-budget must not be negative"), same: true},
		{name: "the role namespaces", setup: func(t *testing.T, img image) []string {
			// The layout cannot be made where a file stands (TestProbeImageRefusesWhenTheRoleNamespaceCheckFails).
			file := filepath.Join(t.TempDir(), "not-a-directory")
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return img.flags("--role-namespaces", file)
		}, unset: exits(1, "role namespaces"), same: true},
		{name: "the pod's own test database", setup: func(t *testing.T, img image) []string {
			// The image's PATH, its stubbed bin alone, holds no legion-testpg.
			return img.flags("--test-postgres", t.TempDir())
		}, unset: exits(1, "the pod's own test database"), same: true},
		{name: "--role-references it cannot decode", setup: func(t *testing.T, img image) []string {
			return img.flags("--role-references", `{"LEGION_PROMPT_AGENTS":{},"LEGION_PROMPT_SKILLS":{},"LEGION_PROMPT_AGENTS":{}}`)
		}, unset: exits(1, "--role-references"), same: true},
		{name: "no Oh My Pi", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_OMP_PATH", "")
			return img.flags()
		}, unset: exits(1, "set LEGION_OMP_PATH"), same: true},
		{name: "a --daemon-api-version that is no number", setup: func(t *testing.T, img image) []string { return img.flags("--daemon-api-version", "x") },
			unset: exits(1, "must be a positive integer"), same: true},
		{name: "a NATS seed that is not a user's", setup: func(t *testing.T, img image) []string {
			t.Setenv("NATS_NKEY_SEED_FILE", testnkeys.SeedFile(t, account))
			return img.flags()
		}, unset: exits(1, "holds an nkey seed that is not a user's"), same: true},
		{name: "the NATS user line", setup: func(t *testing.T, img image) []string {
			t.Setenv("NATS_NKEY_SEED_FILE", testnkeys.SeedFile(t, seed+"\n"))
			return img.flags()
		}, unset: outcome{code: 0, after: "probe-image: nats-nkey-user=" + public + "\n" + okLineOf(omp, "probed")},
			boot: outcome{code: 0, after: "probe-image: nats-nkey-user=" + public + "\n" + okLineOf(omp, "skipped")}},
		{name: "a provider key the environment already sets", setup: func(t *testing.T, img image) []string {
			providers := t.TempDir()
			if err := os.WriteFile(filepath.Join(providers, "TEST_PROVIDER_KEY"), []byte("from-the-secret"), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_PROVIDER_KEY", "already-set")
			return img.flags("--provider-env-dir", providers)
		}, unset: exits(1, "TEST_PROVIDER_KEY"), same: true},
		{name: "the pi.agents probe", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_AGENTS_MISSING", "1")
			return img.flags()
		}, unset: exits(1, "does not expose pi.agents"), boot: exits(0, skipped)},
		{name: "the contract probe", setup: func(t *testing.T, img image) []string {
			rewrite(t, filepath.Join(img.legion, "package.json"), `"daemonApiVersion":`+thisBinarysContract, `"daemonApiVersion":2`)
			return img.flags("--daemon-api-version", "4")
		}, unset: exits(1, "speaks daemon API contract 2; this daemon requires 4"), same: true},
		{name: "the load probe", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_LOAD_NO", "1")
			return img.flags()
		}, unset: exits(1, "did not load with"), same: true},
		{name: "the session storage probe", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_SESSION_ACCEPTS", "1")
			return img.flags()
		}, unset: exits(1, "predates the session.storage setting"), boot: exits(0, skipped)},
		{name: "the Claude lane", setup: func(t *testing.T, img image) []string {
			rewrite(t, filepath.Join(img.claude, "package.json"), `"daemonApiVersion":`+thisBinarysContract, `"daemonApiVersion":2`)
			return img.flags()
		}, unset: exits(1, "speaks daemon API contract 2"),
			boot: exits(0, skipped, "probe-image: capability claude-code: "+capabilities.StatusPresent+" (")},
		{name: "a capability row", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_NO_PYTHON", "1")
			return img.flags()
		}, unset: exits(1, "capability eval-python is missing: "), same: true},
		{name: "the model-fallback read", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_FALLBACK_FAIL", "1")
			return img.flags()
		}, unset: exits(0, "model-fallback=unread"), same: true},
		{name: "the version read", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_VERSION_FAIL", "1")
			return img.flags()
		}, unset: exits(0, "omp-version=unread"), same: true},
		{name: "the help read", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_HELP_FAIL", "1")
			return img.flags()
		}, unset: exits(0, "omp-session-id=unread", "omp-resume-in-cwd=unread"), same: true},
		{name: "a role's overlays", setup: func(t *testing.T, img image) []string {
			// No PI_CONFIG_FILES of the caller's ahead of the merger's own file.
			t.Setenv("PI_CONFIG_FILES", "")
			return img.flags("--role-config-files", "merger="+malformed)
		}, unset: exits(1, bootprobe.RoleOverlaysRefusedLine("merger", "Oh My Pi refuses "+malformed+": error: Failed to parse config overlay "+malformed+": SyntaxError: YAML Parse error")+"\n"), same: true},
		{name: "a check the deadline cuts", setup: func(t *testing.T, img image) []string {
			t.Setenv("LEGION_TEST_VERSION_SLOW", "1")
			return img.flags("--probe-budget", unreachedProbeBudget)
		}, cut: "omp --version", unset: exits(bootprobe.NoVerdictExit, bootprobe.NoVerdictPrefix, "omp-version: "), same: true},
		{name: "nothing broken", setup: func(t *testing.T, img image) []string { return img.flags() },
			unset: outcome{code: 0, after: okLineOf(omp, "probed")}, boot: outcome{code: 0, after: okLineOf(omp, "skipped")}},
		{name: "nothing broken, with --pod-safety", setup: func(t *testing.T, img image) []string { return img.flags("--pod-safety") },
			unset: exits(0, probed), boot: exits(0, skipped)},
		{name: "the variable as a provider file", setup: func(t *testing.T, img image) []string {
			providers := t.TempDir()
			if err := os.WriteFile(filepath.Join(providers, bootprobe.ImageProbeRunVariable), []byte(bootprobe.ImageProbeRunBoot), 0o600); err != nil {
				t.Fatal(err)
			}
			return img.flags("--provider-env-dir", providers)
		}, unset: exits(0, probed), once: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: it sets environment variables of the whole process (fixtureenv.Unset, t.Setenv, inImage); it changes the whole process's working directory (inImage).
			img := inImage(t, thisBinarysContract, omp)
			args := tc.setup(t, img)
			boot := tc.boot
			if tc.same {
				boot = tc.unset
			}
			values := []struct {
				run, value string
				want       outcome
			}{{"unset", "", tc.unset}, {"boot", bootprobe.ImageProbeRunBoot, boot}}
			if tc.once {
				values = values[:1]
			}
			stdouts := map[string]string{}
			for _, v := range values {
				// Files of this run's own, so no line of the first run stands in the second's.
				calls, waiting := filepath.Join(t.TempDir(), "calls"), filepath.Join(t.TempDir(), "waiting")
				t.Setenv("LEGION_TEST_CALLS", calls)
				t.Setenv("LEGION_TEST_WAITING", waiting)
				t.Setenv("LEGION_TEST_SEEN", filepath.Join(t.TempDir(), "seen"))
				if v.value == "" {
					fixtureenv.Unset(t, bootprobe.ImageProbeRunVariable)
				} else {
					t.Setenv(bootprobe.ImageProbeRunVariable, v.value)
				}

				var code int
				var stdout, stderr string
				if tc.cut == "" {
					code, stdout, stderr = probeImage(args...)
				} else {
					code, stdout, stderr = probeImageCutOnceLogged(waiting, tc.cut, args...)
				}

				stdouts[v.run] = stdout
				if code != v.want.code {
					t.Errorf("the %s run = %d, stdout %q, stderr %q; want exit %d", v.run, code, stdout, stderr, v.want.code)
				}
				for _, text := range v.want.holds {
					if !strings.Contains(stdout, text) && !strings.Contains(stderr, text) {
						t.Errorf("the %s run's stdout %q and stderr %q; want one of them to hold %q", v.run, stdout, stderr, text)
					}
				}
				if v.want.after != "" {
					if table := tableLines(stdout); len(table) != len(capabilities.Table) || stdout != strings.Join(table, "\n")+"\n"+v.want.after {
						t.Errorf("the %s run's stdout = %q; want the whole capability table (%d lines), then %q, and nothing else", v.run, stdout, len(capabilities.Table), v.want.after)
					}
				}
				if tc.once {
					raw, err := os.ReadFile(calls)
					if err != nil {
						t.Fatalf("read the %s run's Oh My Pi calls: %v", v.run, err)
					}
					for probe, call := range map[string]*regexp.Regexp{"pi.agents": agentsProbeCall, "session storage": sessionStorageProbeCall} {
						if !call.Match(raw) {
							t.Errorf("the %s run's Oh My Pi calls %q hold no run of the %s probe; want one: the command took the variable from the env --provider-env-dir gives the probes", v.run, raw, probe)
						}
					}
				}
			}
			if !tc.once && tc.unset.code == boot.code {
				if unset, boot := withoutState.Replace(stdouts["unset"]), withoutState.Replace(stdouts["boot"]); unset != boot {
					t.Errorf("the two runs' stdouts differ with the session-storage mark taken out:\nunset %q\nboot  %q", unset, boot)
				}
			}
		})
	}
}

// A LEGION_IMAGE_PROBE_RUN value other than boot comes from a daemon or a test this command does
// not know, so the command refuses it as it refuses a bad flag, exit 2, naming the variable, the
// value and the one value it takes, before any check runs: the role namespaces check that comes
// after it prints nothing, and no Oh My Pi runs. The value is compared exactly, so another case,
// or a space before or after boot, is another value.
func TestProbeImageRefusesABootRunValueItDoesNotKnow(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv, inImage); it changes the whole process's working directory (inImage).
	img := inImage(t, thisBinarysContract, imageOmp(t))
	// A file, where the role namespaces check must make its layout, so that check refuses naming
	// itself (TestProbeImageRefusesWhenTheRoleNamespaceCheckFails) if it runs.
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"Boot", "build", " boot", "boot ", "true", "1"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			// Not parallel: it sets environment variables of the whole process (t.Setenv).
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("LEGION_TEST_CALLS", calls)
			t.Setenv(bootprobe.ImageProbeRunVariable, value)

			code, stdout, stderr := probeImage(img.flags("--role-namespaces", file)...)

			// The value as %q writes it.
			want := "legion probe-image: LEGION_IMAGE_PROBE_RUN is " + strconv.Quote(value) + ": it takes only boot, which the daemon's probe Sandbox sets, or no value\n"
			if code != 2 || stdout != "" || !strings.Contains(stderr, want) || strings.Contains(stderr, "role namespaces") {
				t.Errorf("probe-image under LEGION_IMAGE_PROBE_RUN=%q = %d, stdout %q, stderr %q; want exit 2 and %q, and no role namespaces check", value, code, stdout, stderr, want)
			}
			if _, err := os.Stat(calls); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Oh My Pi ran (%s: %v), want no probe", calls, err)
			}
		})
	}
}

// With no LEGION_IMAGE_PROBE_RUN value, unset or empty, as the image build and every daemon built
// before the variable start the command, it makes the launch probes it made before the variable:
// its Oh My Pi answers the pi.agents probe and the session storage probe once each, beside the
// pod's load probe, and the OK line says session-storage=probed. With boot, as the daemon's probe
// Sandbox sets it, the pod's load probe is the one of them Oh My Pi answers, and the OK line says
// session-storage=skipped. Each run's Oh My Pi calls are a LEGION_TEST_CALLS file of its own, read
// by each call's argv shape, since each probe extension a call names is in a temporary directory
// of its own.
func TestProbeImageWithNoBootRunValueMakesTheThreeLaunchProbes(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (fixtureenv.Unset, t.Setenv, inImage); it changes the whole process's working directory (inImage).
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	// The pod's load probe names the Envoy root, the Legion root, then its own probe extension.
	podLoadCall := regexp.MustCompile(`(?m)^models --extension ` + regexp.QuoteMeta(img.envoy) + ` --extension ` + regexp.QuoteMeta(img.legion) + ` --extension .*/legion-plugin-probe-[^/]+/probe\.mjs --json$`)
	for _, tc := range []struct {
		name string
		// unset runs the command with the variable not set at all, and value is the variable's
		// value otherwise.
		unset bool
		value string
		// agents, sessions and loads are how many runs of the pi.agents probe, the session storage
		// probe and the pod's load probe Oh My Pi answers, and state is the OK line's
		// session-storage mark.
		agents, sessions, loads int
		state                   string
	}{
		{name: "unset", unset: true, agents: 1, sessions: 1, loads: 1, state: "probed"},
		{name: "empty", value: "", agents: 1, sessions: 1, loads: 1, state: "probed"},
		{name: "boot", value: bootprobe.ImageProbeRunBoot, agents: 0, sessions: 0, loads: 1, state: "skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Not parallel: it sets environment variables of the whole process (fixtureenv.Unset, t.Setenv).
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("LEGION_TEST_CALLS", calls)
			if tc.unset {
				fixtureenv.Unset(t, bootprobe.ImageProbeRunVariable)
			} else {
				t.Setenv(bootprobe.ImageProbeRunVariable, tc.value)
			}

			code, stdout, stderr := probeImage(img.flags()...)

			if want := "\n" + okLineOf(omp, tc.state); code != 0 || !strings.HasSuffix(stdout, want) {
				t.Errorf("probe-image = %d, stdout %q, stderr %q; want exit 0 and the OK line %q", code, stdout, stderr, want)
			}
			raw, err := os.ReadFile(calls)
			if err != nil {
				t.Fatalf("read the run's Oh My Pi calls: %v", err)
			}
			for _, probe := range []struct {
				name  string
				call  *regexp.Regexp
				times int
			}{{"pi.agents", agentsProbeCall, tc.agents}, {"session storage", sessionStorageProbeCall, tc.sessions}, {"pod's load", podLoadCall, tc.loads}} {
				if got := len(probe.call.FindAll(raw, -1)); got != probe.times {
					t.Errorf("Oh My Pi answered the %s probe %d times, want %d: its calls %q", probe.name, got, probe.times, raw)
				}
			}
		})
	}
}
