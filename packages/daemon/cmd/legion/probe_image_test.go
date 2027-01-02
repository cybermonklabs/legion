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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/fixtureenv"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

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
"models --extension "*" --json") printf 'LEGION_PLUGIN_LOADED=no\nLEGION_PROMPT_AGENTS=resolved\nLEGION_AGENT_MODELS=resolved\nLEGION_PROMPT_SKILLS=resolved\n' >&2 ;;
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
    *refuses-late*) trap 'echo "malformed overlay" >&2; kill -KILL "$!" 2>/dev/null; exit 1' TERM; waiting "config get $overlay"; sleep 30 & wait ;;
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

var thisBinarysContract = strconv.Itoa(api.DaemonAPIVersion())

type image struct{ legion, envoy, claude, pin, bin, lock string }

func (i image) flags(extra ...string) []string {
	return append([]string{"--plugin-root", i.legion, "--envoy-plugin-root", i.envoy, "--claude-root", i.claude, "--claude-code-pin", i.pin}, extra...)
}

func (i image) without(t *testing.T, name string) {
	t.Helper()
	if err := os.Remove(filepath.Join(i.bin, name)); err != nil {
		t.Fatal(err)
	}
}

func (i image) install(t *testing.T, name, script string) {
	t.Helper()
	if err := execfile.Write(filepath.Join(i.bin, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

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

const ompMarks = " omp-version=omp/18.18.6 omp-session-id=taken omp-resume-in-cwd=taken"

const capabilityMarks = " capabilities=checked model-fallback=off" + ompMarks + " daemon-api-version="

func okLineOf(omp, state string) string {
	return "probe-image: OK (" + omp + ") session-storage=" + state + " extensions=discovered agent-models=resolved" + capabilityMarks + thisBinarysContract + "\n"
}

func probeImage(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"legion", "probe-image"}, args...), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestProbeImageEscapesTheExecutablePathInItsResult(t *testing.T) {
	dir := t.TempDir()
	omp := filepath.Join(dir, "omp (wrapper)\r\nmore")
	if err := os.Rename(imageOmp(t), omp); err != nil {
		t.Fatal(err)
	}
	img := inImage(t, thisBinarysContract, omp)
	code, stdout, stderr := probeImage(img.flags()...)
	want := "\nprobe-image: OK (\"" + dir + `/omp (wrapper)\r\nmore") session-storage=probed extensions=discovered agent-models=resolved` + capabilityMarks + thisBinarysContract + "\n"
	if code != 0 || !strings.HasSuffix(stdout, want) {
		t.Fatalf("probe-image exit %d, stdout %q, stderr %q, want one record ending in %q", code, stdout, stderr, want)
	}
}

func TestProbeImageRefusesWhenTheRoleNamespaceCheckFails(t *testing.T) {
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

func TestProbeImageRefusesAnImageWithoutTheModuleItsAgentsPreload(t *testing.T) {
	dir := t.TempDir()
	held, notADirectory := filepath.Join(dir, "held.ts"), filepath.Join(dir, "not-a-directory")
	for _, file := range []string{held, notADirectory} {
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, module := range []string{held, filepath.Join(dir, "missing.ts")} {
		var stdout, stderr bytes.Buffer
		cmd := newProbeImageCommand(&stdout, &stderr, imageFiles{agentPreload: module})
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		code := clicmd.Execute(t.Context(), cmd, []string{"--plugin-root", dir, "--envoy-plugin-root", dir, "--role-namespaces", notADirectory})
		if named := strings.Contains(stderr.String(), module); code != 1 || named == (module == held) {
			t.Errorf("probe-image with the preload module at %s = %d, stderr %q; want exit 1, and the module named only when it is missing", module, code, stderr.String())
		}
	}
}

func TestProbeImageRefusesANegativeProbeBudget(t *testing.T) {
	t.Parallel()
	code, stdout, stderr := probeImage("--plugin-root", t.TempDir(), "--envoy-plugin-root", t.TempDir(), "--probe-budget", "-1s")
	if code != 1 || stdout != "" || !strings.Contains(stderr, "--probe-budget must not be negative") {
		t.Fatalf("probe-image with a negative budget = %d, stdout %q, stderr %q; want exit 1 naming --probe-budget", code, stdout, stderr)
	}
}

func tableLines(stdout string) []string {
	var lines []string
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, "probe-image: capability ") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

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

func TestProbeImageProbesAnOmpWhosePathHoldsAShellCharacter(t *testing.T) {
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
		t.Setenv("PI_CONFIG_FILES", "")

		code, stdout, stderr := probeImage(inImage(t, thisBinarysContract, "/nonexistent/omp").flags("--omp", omp, "--pod-safety", "--role-config-files", "implementer="+overlay)...)

		if code != 0 || !strings.Contains(stdout, "\nprobe-image: OK ("+omp+") ") {
			t.Fatalf("probe-image with the omp at %s and its overlay = %d %q %q, want the OK line naming it", omp, code, stdout, stderr)
		}
		raw, err := os.ReadFile(seen)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(regexp.MustCompile(`(?m)^`+regexp.QuoteMeta(overlay)+` written file$`).FindAllString(string(raw), -1)); got != 2 {
			t.Errorf("Oh My Pi ran %d times on the implementer's overlay %s, want twice (alone and as the whole list): %q", got, overlay, raw)
		}
	})
}

//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageWithSkipAgentModelsSaysSoOnTheOKLine(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)

	code, stdout, stderr := probeImage(img.flags("--skip-agent-models")...)

	if want := "\nprobe-image: OK (" + omp + ") session-storage=probed extensions=discovered agent-models=skipped" + capabilityMarks + thisBinarysContract + "\n"; code != 0 || !strings.HasSuffix(stdout, want) {
		t.Fatalf("probe-image --skip-agent-models = %d %q %q, want the OK line %q", code, stdout, stderr, want)
	}
}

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
	result, err := bootprobe.ParseResult(stdout)
	if err != nil || result.Capabilities != bootprobe.CapabilitiesBrowserSkipped {
		t.Errorf("ParseResult(%q) = %+v, %v, want capabilities %q, which the daemon's probe refuses", stdout, result, err, bootprobe.CapabilitiesBrowserSkipped)
	}
}

func TestProbeImageMarksTheOKLineWithTheModelFallbackItRead(t *testing.T) {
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

func TestProbeImageMarksTheOKLineWithWhetherOhMyPiTakesSessionFlags(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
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

//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
func TestProbeImageRefusesAnImageMissingACapability(t *testing.T) {
	const missing = "lsp"
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	img.without(t, "gopls")

	code, stdout, stderr := probeImage(img.flags()...)

	if code != 1 || strings.Contains(stdout, "probe-image: OK") {
		t.Fatalf("probe-image = %d %q %q, want exit 1 and no OK line", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "capability "+missing+" is missing: ") {
		t.Errorf("stderr = %q, want it to name capability %s missing", stderr, missing)
	}
	if !strings.Contains(stdout, "probe-image: capability "+missing+": missing (") {
		t.Errorf("stdout = %q, want the %s row saying missing", stdout, missing)
	}
	if len(tableLines(stdout)) != len(capabilities.Table) {
		t.Errorf("stdout carries %d capability lines, want the whole table (%d) however many rows are missing", len(tableLines(stdout)), len(capabilities.Table))
	}
	for _, row := range capabilities.Table {
		if row.Site == capabilities.SiteImage && string(row.Name) != missing && !strings.Contains(stdout, "probe-image: capability "+string(row.Name)+": "+capabilities.StatusPresent+" (") {
			t.Errorf("stdout = %q, want the %s row still %s", stdout, row.Name, capabilities.StatusPresent)
		}
	}
}

func TestProbeImageNamesTheUserOfTheSeedItsPointerNames(t *testing.T) {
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

func TestProbeImageWithAProviderEnvDirExportsTheKeysAsTheShimDoes(t *testing.T) {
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

func TestProbeImageWithPodSafetyProbesOnThePodsBaseline(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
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

func TestProbeImageReadsEachRolesOwnOverlaysAsTheRoleStarts(t *testing.T) {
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

const unreachedProbeBudget = "1h"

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

func TestProbeImageJudgesEachStepByTheDeadlineAsItReturns(t *testing.T) {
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
		name      string
		args      []string
		setup     func(t *testing.T, img image)
		waits     string
		code      int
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

func TestProbeImageJudgesTheOmpMarksReadsByTheDeadline(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	launch := shellprefix.Word(omp)
	for _, tc := range []struct {
		name, env, waits string
		noVerdict        []string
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

func TestProbeImageRefusesRoleReferencesItCannotDecode(t *testing.T) {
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

//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
func TestProbeImageWithNoPluginRootChecksWhatTheImageHolds(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	gone := filepath.Join(t.TempDir(), "gone")
	staged := t.TempDir()
	for _, role := range []string{"architect", "planner", "implementer", "tester", "reviewer", "merger", "controller"} {
		if err := os.MkdirAll(filepath.Join(staged, role, "omp", "skills"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	both, neither := imageFiles{legion: img.legion, envoy: img.envoy}, imageFiles{legion: gone, envoy: gone}
	for _, testCase := range []struct {
		name   string
		files  imageFiles
		claude string
		args   []string
		launch string
		want   string
	}{
		{"no plugins", neither, gone, nil, "models", ""},
		{"no plugins, and the daemon asks for them", neither, gone, []string{"--plugin-root", gone, "--envoy-plugin-root", gone}, "", "pi-legion manifest at " + gone + "/package.json could not be read"},
		{"no plugins, and a daemon of another contract", neither, gone, []string{"--daemon-api-version", "1"}, "", "its legion speaks daemon API contract " + thisBinarysContract + "; this daemon requires 1"},
		{"no plugins and no role files", neither, gone, []string{"--role-files", gone}, "", "the worker image holds no plugin, and " + gone + " holds no <role>/omp"},
		{"both plugins", both, img.claude, nil, "models --extension " + img.envoy + " --extension " + img.legion, ""},
		{"both plugins, and a daemon of another contract", both, img.claude, []string{"--daemon-api-version", "1"}, "", "speaks daemon API contract " + thisBinarysContract + "; this daemon requires 1"},
		{"the Envoy plugin alone", imageFiles{legion: gone, envoy: img.envoy}, gone, nil, "", "pi-legion manifest at " + gone + "/package.json could not be read"},
		{"the claude-envoy plugin alone", neither, img.claude, nil, "", "pi-legion manifest at " + gone + "/package.json could not be read"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("LEGION_TEST_CALLS", calls)
			var stdout, stderr bytes.Buffer
			cmd := newProbeImageCommand(&stdout, &stderr, testCase.files)
			cmd.SilenceErrors, cmd.SilenceUsage = true, true

			code := clicmd.Execute(t.Context(), cmd, append([]string{"--claude-root", testCase.claude, "--claude-code-pin", img.pin, "--role-files", staged}, testCase.args...))

			if testCase.want != "" {
				if code != 1 || strings.Contains(stdout.String(), bootprobe.OKPrefix) || !strings.Contains(stderr.String(), testCase.want) {
					t.Fatalf("probe-image = %d, stdout %q, stderr %q; want exit 1 saying %q", code, stdout.String(), stderr.String(), testCase.want)
				}
				return
			}
			if code != 0 || !strings.HasSuffix(stdout.String(), okLineOf(omp, "probed")) {
				t.Fatalf("probe-image = %d, stdout %q, stderr %q; want exit 0 and the OK line", code, stdout.String(), stderr.String())
			}
			ran, err := os.ReadFile(calls)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.ContainsFunc(strings.Split(string(ran), "\n"), func(call string) bool {
				probe, ok := strings.CutPrefix(call, testCase.launch+" --extension ")
				return ok && !strings.Contains(probe, " --extension ")
			}) {
				t.Errorf("Oh My Pi ran\n%s\nwant %q with the probe as its last extension", ran, testCase.launch)
			}
		})
	}
}

func TestProbeImageChecksThePluginsWhenTheImageHoldsAnyOfThem(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	held, gone, file := filepath.Join(dir, "held"), filepath.Join(dir, "gone"), filepath.Join(dir, "file")
	if err := os.Mkdir(held, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name  string
		flags probeImageFlags
		want  probeRoots
		err   string
	}{
		{"the Legion plugin alone", probeImageFlags{image: imageFiles{legion: held, envoy: gone}, claudeRoot: gone, roleFiles: dir}, probeRoots{legion: held, envoy: gone, claude: gone}, ""},
		{"the Envoy plugin alone", probeImageFlags{image: imageFiles{legion: gone, envoy: held}, claudeRoot: gone, roleFiles: dir}, probeRoots{legion: gone, envoy: held, claude: gone}, ""},
		{"the claude-envoy plugin alone", probeImageFlags{image: imageFiles{legion: gone, envoy: gone}, claudeRoot: held, roleFiles: dir}, probeRoots{legion: gone, envoy: gone, claude: held}, ""},
		{"no plugin", probeImageFlags{image: imageFiles{legion: gone, envoy: gone}, claudeRoot: gone, roleFiles: dir}, probeRoots{roleFiles: dir}, ""},
		{"a plugin path that cannot be read", probeImageFlags{image: imageFiles{legion: filepath.Join(file, "pi-legion"), envoy: gone}, claudeRoot: gone, roleFiles: dir}, probeRoots{},
			"look for the plugins of the worker image: stat " + filepath.Join(file, "pi-legion")},
	} {
		got, err := testCase.flags.roots(api.DaemonAPIVersion())
		switch {
		case testCase.err != "" && (err == nil || !strings.Contains(err.Error(), testCase.err)):
			t.Errorf("roots with %s = %+v, %v; want it refused saying %q", testCase.name, got, err, testCase.err)
		case testCase.err == "" && (err != nil || got != testCase.want):
			t.Errorf("roots with %s = %+v, %v; want %+v", testCase.name, got, err, testCase.want)
		}
	}
}

func TestProbeImageRefusesOnePluginRootAlone(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	const want = "legion probe-image: --plugin-root and --envoy-plugin-root go together"
	for _, testCase := range []struct {
		name string
		args []string
	}{
		{"no Envoy plugin root", []string{"--plugin-root", img.legion}},
		{"no Legion plugin root", []string{"--envoy-plugin-root", img.envoy}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			seen := filepath.Join(t.TempDir(), "seen")
			t.Setenv("LEGION_TEST_SEEN", seen)

			code, stdout, stderr := probeImage(testCase.args...)

			if code != 2 || stdout != "" || !strings.Contains(stderr, want) {
				t.Fatalf("probe-image %v = %d %q %q, want exit 2 saying %q", testCase.args, code, stdout, stderr, want)
			}
			if _, err := os.Stat(seen); !os.IsNotExist(err) {
				t.Errorf("Oh My Pi ran before the refusal (%v)", err)
			}
		})
	}
}

func TestProbeImageRefusesWithoutAnOmpOrAContract(t *testing.T) {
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

//nolint:paralleltest // it sets environment variables of the whole process (inImage); it changes the whole process's working directory (inImage).
func TestProbeImageRefusesABrokenClaudeRootOrPin(t *testing.T) {
	for name, testCase := range map[string]struct {
		breakIt func(t *testing.T, img image)
		want    string
	}{
		"another daemon API contract": {func(t *testing.T, img image) {
			rewrite(t, filepath.Join(img.claude, "package.json"), `"daemonApiVersion":`+thisBinarysContract, `"daemonApiVersion":2`)
		}, "claude-envoy at {{root}}/package.json (package 1.0.0) speaks daemon API contract 2; this daemon requires " + thisBinarysContract + ". Build the worker image from this daemon's commit."},
		"no manifest at all": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.claude, "package.json"))
		}, "claude-envoy manifest at {{root}}/package.json could not be read"},
		"no pin": {func(t *testing.T, img image) {
			remove(t, filepath.Join(img.pin, "package.json"))
		}, "the Claude Code pin cannot be read: open {{pin}}/package.json: no such file or directory: a pod on the `claude` backend installs Claude Code from that pin at launch and verifies what it installed against it, so none could start; build the worker image from this daemon's commit"},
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

//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory (inImage).
func TestProbeImageRefusesAnEmptyClaudeRootOrPin(t *testing.T) {
	img := inImage(t, thisBinarysContract, imageOmp(t))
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

var (
	agentsProbeCall         = regexp.MustCompile(`(?m)^models --no-extensions --extension .*/legion-omp-probe-[^/]+/probe\.mjs --json$`)
	sessionStorageProbeCall = regexp.MustCompile(`(?m)^--mode rpc --no-session --no-extensions --no-skills --no-rules --no-lsp --no-tools$`)
)

func TestProbeImageRefusesABootRunValueItDoesNotKnow(t *testing.T) {
	img := inImage(t, thisBinarysContract, imageOmp(t))
	file := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"Boot", "build", " boot", "boot ", "true", "1"} {
		t.Run(strconv.Quote(value), func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("LEGION_TEST_CALLS", calls)
			t.Setenv(bootprobe.ImageProbeRunVariable, value)

			code, stdout, stderr := probeImage(img.flags("--role-namespaces", file)...)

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

func TestProbeImageWithNoBootRunValueMakesTheThreeLaunchProbes(t *testing.T) {
	omp := imageOmp(t)
	img := inImage(t, thisBinarysContract, omp)
	podLoadCall := regexp.MustCompile(`(?m)^models --extension ` + regexp.QuoteMeta(img.envoy) + ` --extension ` + regexp.QuoteMeta(img.legion) + ` --extension .*/legion-plugin-probe-[^/]+/probe\.mjs --json$`)
	for _, tc := range []struct {
		name                    string
		unset                   bool
		value                   string
		providerFile            bool
		agents, sessions, loads int
		state                   string
	}{
		{name: "unset", unset: true, agents: 1, sessions: 1, loads: 1, state: "probed"},
		{name: "unset, with boot in a provider file", unset: true, providerFile: true, agents: 1, sessions: 1, loads: 1, state: "probed"},
		{name: "empty", value: "", agents: 1, sessions: 1, loads: 1, state: "probed"},
		{name: "boot", value: bootprobe.ImageProbeRunBoot, agents: 0, sessions: 0, loads: 1, state: "skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := filepath.Join(t.TempDir(), "calls")
			t.Setenv("LEGION_TEST_CALLS", calls)
			if tc.unset {
				fixtureenv.Unset(t, bootprobe.ImageProbeRunVariable)
			} else {
				t.Setenv(bootprobe.ImageProbeRunVariable, tc.value)
			}

			args := img.flags()
			if tc.providerFile {
				providers := t.TempDir()
				if err := os.WriteFile(filepath.Join(providers, bootprobe.ImageProbeRunVariable), []byte(bootprobe.ImageProbeRunBoot), 0o600); err != nil {
					t.Fatal(err)
				}
				args = img.flags("--provider-env-dir", providers)
			}
			code, stdout, stderr := probeImage(args...)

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

func TestProbeImageRefusesThePodsOwnTestDatabaseItCannotStartInTheBootRun(t *testing.T) {
	img := inImage(t, thisBinarysContract, imageOmp(t))
	t.Setenv(bootprobe.ImageProbeRunVariable, bootprobe.ImageProbeRunBoot)

	code, stdout, stderr := probeImage(img.flags("--test-postgres", t.TempDir())...)

	if code != 1 || strings.Contains(stdout, bootprobe.OKPrefix) || !strings.Contains(stdout+stderr, "the pod's own test database") {
		t.Errorf("probe-image --test-postgres in the boot run over an image whose PATH holds no legion-testpg = %d, stdout %q, stderr %q; want exit 1 naming the pod's own test database and no OK line", code, stdout, stderr)
	}
}
