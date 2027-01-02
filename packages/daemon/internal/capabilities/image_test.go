package capabilities

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities/capabilitiestest"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const fakeOmp = `#!/bin/sh
case "$*" in
"setup python --check --json")
  if [ -n "${LEGION_TEST_NO_PYTHON:-}" ]; then echo '{"available": false, "usingManagedEnv": false, "managedEnvPath": ""}'; exit 1; fi
  echo '{"available": true}' ;;
"config get retry.modelFallback --json")
  if [ -n "${LEGION_TEST_FALLBACK_ON:-}" ]; then v=true; else v=false; fi
  printf '{"key":"retry.modelFallback","value":%s,"type":"boolean"}\n' "$v" ;;
*) echo "fake omp: unexpected argv: $*" >&2; exit 64 ;;
esac
`

type stubs struct {
	t                           *testing.T
	bin, home, omp, claude, pin string
}

func newStubs(t *testing.T) stubs {
	t.Helper()
	s := stubs{t: t, bin: t.TempDir(), home: t.TempDir(), claude: capabilitiestest.ClaudeRoot(t, "1"), pin: capabilitiestest.ClaudeCodePin(t)}
	capabilitiestest.InstallBinaries(t, s.bin)
	s.omp = filepath.Join(t.TempDir(), "omp")
	if err := os.WriteFile(s.omp, []byte(fakeOmp), 0o755); err != nil {
		t.Fatal(err)
	}
	s.writeLock(capabilitiestest.CodeGraphLock)
	return s
}

func (s stubs) install(name, script string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.bin, name), []byte(script), 0o755); err != nil {
		s.t.Fatal(err)
	}
}

func (s stubs) remove(name string) {
	s.t.Helper()
	if err := os.Remove(filepath.Join(s.bin, name)); err != nil {
		s.t.Fatal(err)
	}
}

func (s stubs) lock() string {
	return capabilitiestest.LockPath(s.home)
}

func (s stubs) onPATH(names ...string) string {
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = filepath.Join(s.bin, name)
	}
	return "on PATH: " + strings.Join(paths, ", ")
}

func (s stubs) writeLock(content string) {
	capabilitiestest.WriteLock(s.t, s.home, content)
}

func (s stubs) image(extra ...string) Image {
	return Image{
		Launch:        shellprefix.Literal(s.omp),
		Env:           append([]string{"PATH=" + s.bin, "HOME=" + s.home, "OMP_PROFILE=legion"}, extra...),
		WorkDir:       s.t.TempDir(),
		ClaudeRoot:    s.claude,
		ClaudeCodePin: s.pin,
	}
}

func byName(states []State) map[Name]State {
	m := map[Name]State{}
	for _, state := range states {
		m[state.Name] = state
	}
	return m
}

func TestCheckImageRendersEveryRowWhenEveryImageRowIsPresent(t *testing.T) {
	s := newStubs(t)

	states, err := CheckImage(context.Background(), s.image())

	if err != nil {
		t.Fatalf("CheckImage = %v, want every image row present", err)
	}
	if len(states) != len(Table) {
		t.Fatalf("CheckImage rendered %d states, want one per row (%d)", len(states), len(Table))
	}
	for i, row := range Table {
		state := states[i]
		if state.Name != row.Name {
			t.Errorf("state %d is %s, want %s: the table's order", i, state.Name, row.Name)
		}
		want := map[Site]string{SiteImage: StatusPresent, SiteLive: StatusReported, SiteDeployment: StatusReported, SiteWithheld: StatusWithheld}[row.Site]
		if state.Status != want {
			t.Errorf("%s: status %q, want %q", state.Name, state.Status, want)
		}
		if row.Site == SiteWithheld && !strings.HasPrefix(state.Detail, row.Citation+": ") {
			t.Errorf("%s: detail %q, want the citation %s first", state.Name, state.Detail, row.Citation)
		}
		if row.Site == SiteLive && state.Detail != "a claimed session reports it while it runs, so the probe cannot check it; `legion state` renders it: "+row.Summary {
			t.Errorf("%s: detail %q, want it to say a claimed session reports the row while it runs, then the summary", state.Name, state.Detail)
		}
		if row.Site == SiteDeployment && state.Detail != "the daemon reports it from "+row.MeasuredFrom+": "+row.Summary {
			t.Errorf("%s: detail %q, want it to say what the daemon measures the row from, then the summary", state.Name, state.Detail)
		}
	}
	got := byName(states)
	for name, want := range map[Name]string{
		EvalPython: "omp setup python --check reports available=true",
		Browser:    filepath.Join(s.bin, "chromium") + " (chromium on PATH) --version: Chromium 141.0.0.0",
		LSP:        s.onPATH("gopls", "typescript-language-server", "pyright-langserver"),
		CodeGraph:  filepath.Join(s.bin, "codegraph") + " on PATH; @bopstack/pi-codegraph enabled in " + s.lock(),
		Toolchain:  s.onPATH("go", "gcc", "curl", "wget", "python3", "node", "bun", "uv", "kubectl", "jq", "ssh-keygen", "flock", "psql", "redis-cli", "sqlite3", "nc", "dig") + "; go version go1.27.5 linux/amd64",
		ClaudeCode: s.claude + " holds dist/envoy-channel.js and legion/roles/<role>/<plugin>/.claude-plugin/plugin.json for every rebuilt role plugin; " +
			s.pin + " pins @anthropic-ai/claude-code " + capabilitiestest.ClaudeCodeVersion + " with the sha512 integrity of " + capabilitiestest.ThisMachinesClaudeCodePlatform(t).Package + "; " +
			s.onPATH("npm", "node"),
		RepositoryExtensions: "a claimed session reports it while it runs, so the probe cannot check it; `legion state` renders it: loads the Oh My Pi extensions the repository it works carries",
		ResourceLimits:       "the daemon reports it from the deployment's configuration: runs within the CPU and memory the deployment's pod resources give it",
		RepositoryCacheRoom:  "the daemon reports it from each repository cache's last health read: fills its workspace from a repository cache with room on its volume to fetch and repack the clone",
	} {
		if got[name].Detail != want {
			t.Errorf("%s: detail %q, want %q", name, got[name].Detail, want)
		}
	}
	if want := "probe-image: capability eval-python: present (omp setup python --check reports available=true)"; got[EvalPython].String() != want {
		t.Errorf("State.String() = %q, want %q", got[EvalPython].String(), want)
	}
	if want := "probe-image: capability codegraph: present (" + got[CodeGraph].Detail + ")"; got[CodeGraph].Status != StatusPresent || got[CodeGraph].String() != want {
		t.Errorf("codegraph state = %q, want %q: present, with no sentence about a pod's launch", got[CodeGraph].String(), want)
	}
}

func TestCheckImageNamesEveryMissingRow(t *testing.T) {
	s := newStubs(t)
	s.remove("gopls")
	s.remove("pyright-langserver")

	states, err := CheckImage(context.Background(), s.image("LEGION_TEST_NO_PYTHON=1"))

	want := "capability eval-python is missing: omp setup python --check reports available=false; " +
		"capability lsp is missing: gopls, pyright-langserver are not on PATH"
	if err == nil || err.Error() != want {
		t.Fatalf("CheckImage = %v, want %q", err, want)
	}
	got := byName(states)
	if got[EvalPython].Status != StatusMissing || got[EvalPython].Detail != "omp setup python --check reports available=false" {
		t.Errorf("eval-python state = %+v, want missing with omp's answer", got[EvalPython])
	}
	if got[LSP].Status != StatusMissing || got[LSP].Detail != "gopls, pyright-langserver are not on PATH" {
		t.Errorf("lsp state = %+v, want missing naming both servers", got[LSP])
	}
	if got[Browser].Status != StatusPresent || got[Toolchain].Status != StatusPresent {
		t.Errorf("browser and toolchain = %+v, %+v, want both present still", got[Browser], got[Toolchain])
	}
	if len(states) != len(Table) {
		t.Errorf("rendered %d states, want the whole table (%d) however many rows are missing", len(states), len(Table))
	}
}

func TestCheckImageNamesTheOneBinaryOffPATH(t *testing.T) {
	s := newStubs(t)
	s.remove("python3")

	states, err := CheckImage(context.Background(), s.image())

	want := "capability toolchain is missing: python3 is not on PATH"
	if err == nil || err.Error() != want {
		t.Fatalf("CheckImage = %v, want %q", err, want)
	}
	if got := byName(states)[Toolchain]; got.Status != StatusMissing || got.Detail != "python3 is not on PATH" {
		t.Errorf("toolchain state = %+v, want missing naming python3", got)
	}
}

func TestCheckImageResolvesTheBrowserAsOhMyPiDoes(t *testing.T) {
	s := newStubs(t)
	s.install("my-chrome", capabilitiestest.BinaryScript)
	for name, testCase := range map[string]struct {
		env    []string
		status string
		detail string
	}{
		"PUPPETEER_EXECUTABLE_PATH naming nothing": {
			[]string{"PUPPETEER_EXECUTABLE_PATH=/nonexistent/chromium"}, StatusMissing,
			"/nonexistent/chromium (PUPPETEER_EXECUTABLE_PATH) --version: fork/exec /nonexistent/chromium: no such file or directory",
		},
		"PUPPETEER_EXECUTABLE_PATH naming a browser": {
			[]string{"PUPPETEER_EXECUTABLE_PATH=" + filepath.Join(s.bin, "my-chrome")}, StatusPresent,
			filepath.Join(s.bin, "my-chrome") + " (PUPPETEER_EXECUTABLE_PATH) --version: Chromium 141.0.0.0",
		},
		"a bare name, looked up on PATH as a spawn does": {
			[]string{"PUPPETEER_EXECUTABLE_PATH=my-chrome"}, StatusPresent,
			filepath.Join(s.bin, "my-chrome") + " (PUPPETEER_EXECUTABLE_PATH) --version: Chromium 141.0.0.0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			states, err := CheckImage(context.Background(), s.image(testCase.env...))
			got := byName(states)[Browser]
			if got.Status != testCase.status || got.Detail != testCase.detail {
				t.Errorf("browser state = %+v, want %s (%s)", got, testCase.status, testCase.detail)
			}
			if (err != nil) != (testCase.status == StatusMissing) {
				t.Errorf("CheckImage = %v, want an error exactly when the browser is missing", err)
			}
			if err != nil && !strings.Contains(err.Error(), "capability browser is missing") {
				t.Errorf("CheckImage = %v, want it to name the browser", err)
			}
		})
	}
	t.Run("no chromium anywhere", func(t *testing.T) {
		s := newStubs(t)
		s.remove("chromium")
		states, _ := CheckImage(context.Background(), s.image())
		if got := byName(states)[Browser]; got.Status != StatusMissing || got.Detail != "chromium is not on PATH, and PUPPETEER_EXECUTABLE_PATH names no executable" {
			t.Errorf("browser state = %+v, want missing naming both resolutions", got)
		}
	})
}

func TestCheckImageSkipBrowserLeavesTheBrowserRowUnchecked(t *testing.T) {
	const detail = "not checked (--skip-browser): the image is for a deployment that turns Oh My Pi's browser off"
	t.Run("no chromium anywhere", func(t *testing.T) {
		s := newStubs(t)
		s.remove("chromium")
		img := s.image()
		img.SkipBrowser = true

		states, err := CheckImage(context.Background(), img)

		if err != nil {
			t.Fatalf("CheckImage = %v, want no error: the browser row is the only one the image lacks", err)
		}
		got := byName(states)
		if got[Browser].Status != StatusUnchecked || got[Browser].Detail != detail {
			t.Errorf("browser state = %+v, want %s (%s)", got[Browser], StatusUnchecked, detail)
		}
		for _, row := range Table {
			if row.Site == SiteImage && row.Name != Browser && got[row.Name].Status != StatusPresent {
				t.Errorf("%s state = %+v, want %s: SkipBrowser leaves only the browser row unchecked", row.Name, got[row.Name], StatusPresent)
			}
		}
	})
	t.Run("a chromium on PATH is not run", func(t *testing.T) {
		s := newStubs(t)
		ran := filepath.Join(t.TempDir(), "ran")
		s.install("chromium", "#!/bin/sh\ntouch "+shellprefix.Literal(ran)+"\nexit 1\n")
		img := s.image()
		img.SkipBrowser = true

		states, err := CheckImage(context.Background(), img)

		if err != nil || byName(states)[Browser].Status != StatusUnchecked {
			t.Errorf("CheckImage = %v, browser state %+v, want no error and the row unchecked", err, byName(states)[Browser])
		}
		if _, statErr := os.Stat(ran); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("the chromium on PATH ran (stat %s: %v), want no browser run under SkipBrowser", ran, statErr)
		}
	})
	t.Run("another capability missing", func(t *testing.T) {
		s := newStubs(t)
		s.remove("chromium")
		s.remove("gopls")
		img := s.image()
		img.SkipBrowser = true

		_, err := CheckImage(context.Background(), img)

		if err == nil || !strings.Contains(err.Error(), "capability lsp is missing") || strings.Contains(err.Error(), "capability browser") {
			t.Errorf("CheckImage = %v, want an error naming lsp and not the browser", err)
		}
	})
}

func TestCheckImageNeedsTheCodeGraphCLIAndItsPluginEnabled(t *testing.T) {
	for name, testCase := range map[string]struct {
		setup func(stubs)
		want  string
	}{
		"the plugin disabled": {func(s stubs) {
			s.writeLock(`{"plugins":{"@bopstack/pi-codegraph":{"version":"0.1.1","enabled":false}}}`)
		}, "@bopstack/pi-codegraph is disabled in the plugin lock "},
		"the plugin not installed":  {func(s stubs) { s.writeLock(`{"plugins":{"@sjawhar/pi-legion":{"enabled":true}}}`) }, "@bopstack/pi-codegraph is not in the plugin lock "},
		"no lock":                   {func(s stubs) { os.Remove(s.lock()) }, "cannot read the plugin lock "},
		"a lock that is not JSON":   {func(s stubs) { s.writeLock("not json") }, "is not the lock's JSON"},
		"the CLI off PATH":          {func(s stubs) { s.remove("codegraph") }, "codegraph is not on PATH"},
		"both the CLI and the lock": {func(s stubs) { s.remove("codegraph"); os.Remove(s.lock()) }, "codegraph is not on PATH; cannot read the plugin lock "},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStubs(t)
			testCase.setup(s)

			states, err := CheckImage(context.Background(), s.image())

			got := byName(states)[CodeGraph]
			if got.Status != StatusMissing || !strings.Contains(got.Detail, testCase.want) {
				t.Errorf("codegraph state = %+v, want missing saying %q", got, testCase.want)
			}
			if err == nil || !strings.HasPrefix(err.Error(), "capability codegraph is missing: ") {
				t.Errorf("CheckImage = %v, want it to name codegraph", err)
			}
		})
	}
}

func TestCheckImageNeedsTheClaudePluginThePinAndWhatInstallsFromIt(t *testing.T) {
	t.Run("selected Claude needs its sealed file", func(t *testing.T) {
		t.Parallel()
		s := newStubs(t)
		img := s.image("LEGION_HARNESS_CLAUDE_VERSION=2.1.311", "LEGION_HARNESS_CLAUDE_SHA256="+strings.Repeat("a", 64), "LEGION_HARNESS_PREPARED_FD=3")
		states, err := CheckImage(t.Context(), img)
		got := byName(states)[ClaudeCode]
		if err == nil || got.Status != StatusMissing || !strings.Contains(got.Detail, "requires the verified Claude Code executable") {
			t.Fatalf("selected client with only an inherited descriptor marker: %+v, %v", got, err)
		}
	})
	for name, testCase := range map[string]struct {
		setup func(s *stubs)
		want  string
	}{
		"no root given": {func(s *stubs) { s.claude = "" }, "no claude-envoy root was given to check"},
		"no pin given":  {func(s *stubs) { s.pin = "" }, "no Claude Code pin was given to check"},
		"npm off PATH":  {func(s *stubs) { s.remove("npm") }, "npm is not on PATH"},
		"no channel server": {func(s *stubs) {
			os.Remove(filepath.Join(s.claude, "dist", "envoy-channel.js"))
		}, "holds no dist/envoy-channel.js"},
		"no lockfile": {func(s *stubs) {
			os.Remove(filepath.Join(s.pin, "package-lock.json"))
		}, "the Claude Code pin cannot be read: open "},
		"all three at once": {func(s *stubs) {
			os.Remove(filepath.Join(s.claude, "legion", "roles", "architect", "superpowers", ".claude-plugin", "plugin.json"))
			os.Remove(filepath.Join(s.pin, "package.json"))
			s.remove("node")
		}, "holds no legion/roles/architect/superpowers/.claude-plugin/plugin.json"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStubs(t)
			testCase.setup(&s)

			states, err := CheckImage(context.Background(), s.image())

			got := byName(states)[ClaudeCode]
			if got.Status != StatusMissing || !strings.Contains(got.Detail, testCase.want) {
				t.Errorf("claude-code state = %+v, want missing saying %q", got, testCase.want)
			}
			if name == "all three at once" && strings.Count(got.Detail, "; ") != 2 {
				t.Errorf("claude-code detail %q, want the plugin, the pin and node named at once", got.Detail)
			}
			if err == nil || !strings.Contains(err.Error(), "capability claude-code is missing: ") {
				t.Errorf("CheckImage = %v, want it to name claude-code", err)
			}
		})
	}
}

func claudeCodePinWith(t *testing.T, change func(packages map[string]map[string]any)) string {
	t.Helper()
	var lock map[string]any
	if err := json.Unmarshal([]byte(capabilitiestest.ClaudeCodeLock), &lock); err != nil {
		t.Fatal(err)
	}
	packages := map[string]map[string]any{}
	for name, entry := range lock["packages"].(map[string]any) {
		packages[name] = entry.(map[string]any)
	}
	change(packages)
	lock["packages"] = packages
	body, err := json.Marshal(lock)
	if err != nil {
		t.Fatal(err)
	}
	dir := capabilitiestest.ClaudeCodePin(t)
	if err := os.WriteFile(filepath.Join(dir, "package-lock.json"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTheClaudeCodePinLocksThePackageOfTheProbesMachine(t *testing.T) {
	for _, goarch := range []string{"amd64", "arm64"} {
		own := capabilitiestest.ClaudeCodePlatforms[goarch].Package
		other := capabilitiestest.ClaudeCodePlatforms["arm64"].Package
		if goarch == "arm64" {
			other = capabilitiestest.ClaudeCodePlatforms["amd64"].Package
		}
		for name, testCase := range map[string]struct {
			change func(packages map[string]map[string]any)
			want   string
		}{
			"without the other machine's package": {func(packages map[string]map[string]any) { delete(packages, "node_modules/"+other) }, ""},
			"without its own package": {func(packages map[string]map[string]any) { delete(packages, "node_modules/"+own) },
				"locks no " + own},
			"with its own package at another version": {func(packages map[string]map[string]any) { packages["node_modules/"+own]["version"] = "2.1.309" },
				"locks " + own + ` at "2.1.309", not the ` + capabilitiestest.ClaudeCodeVersion},
			"with no sha512 integrity for its own package": {func(packages map[string]map[string]any) {
				packages["node_modules/"+own]["integrity"] = "sha1-" + strings.TrimPrefix(packages["node_modules/"+own]["integrity"].(string), "sha512-")
			}, "carries no sha512 integrity for " + own},
		} {
			t.Run(goarch+"/"+name, func(t *testing.T) {
				version, err := readClaudeCodePin(claudeCodePinWith(t, testCase.change), goarch)
				if testCase.want == "" {
					if err != nil || version != capabilitiestest.ClaudeCodeVersion {
						t.Errorf("readClaudeCodePin on %s = %q, %v, want %s", goarch, version, err, capabilitiestest.ClaudeCodeVersion)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), testCase.want) {
					t.Errorf("readClaudeCodePin on %s = %q, %v, want a refusal saying %q", goarch, version, err, testCase.want)
				}
			})
		}
	}
	t.Run("riscv64", func(t *testing.T) {
		pin := capabilitiestest.ClaudeCodePin(t)
		if version, err := readClaudeCodePin(pin, "riscv64"); err == nil || !strings.Contains(err.Error(), "GOARCH riscv64") {
			t.Errorf("readClaudeCodePin on riscv64 = %q, %v, want a refusal naming GOARCH riscv64", version, err)
		}
	})
}

func TestPluginLockFollowsTheProfile(t *testing.T) {
	if got, err := pluginLock([]string{"HOME=/home/legion", "OMP_PROFILE=legion"}, "/work"); err != nil || got != "/home/legion/.omp/profiles/legion/plugins/omp-plugins.lock.json" {
		t.Errorf("pluginLock(legion) = %q, %v, want the legion profile's lock", got, err)
	}
	if got, err := pluginLock([]string{"HOME=/home/legion"}, "/work"); err != nil || got != "/home/legion/.omp/plugins/omp-plugins.lock.json" {
		t.Errorf("pluginLock(default) = %q, %v, want the default profile's lock", got, err)
	}
	if _, err := pluginLock([]string{"HOME=/home/legion", "OMP_PROFILE=Work"}, "/work"); err == nil || !strings.HasPrefix(err.Error(), `Invalid OMP profile "Work"`) {
		t.Errorf("pluginLock(Work) = %v, want Oh My Pi's refusal of the profile", err)
	}
}

func TestCheckImageReportsAProfileOhMyPiRefusesOnTheCodeGraphRow(t *testing.T) {
	s := newStubs(t)

	states, err := CheckImage(context.Background(), s.image("OMP_PROFILE=Work"))

	got := byName(states)[CodeGraph]
	if got.Status != StatusMissing || !strings.HasPrefix(got.Detail, `Invalid OMP profile "Work" in the environment Oh My Pi starts under.`) {
		t.Errorf("codegraph state = %+v, want missing with Oh My Pi's refusal of the profile", got)
	}
	if err == nil || !strings.HasPrefix(err.Error(), `capability codegraph is missing: Invalid OMP profile "Work"`) {
		t.Errorf("CheckImage = %v, want it to name codegraph with the refusal", err)
	}
}

func TestCheckImageJudgesPythonByOhMyPisAnswer(t *testing.T) {
	s := newStubs(t)
	if err := os.WriteFile(s.omp, []byte("#!/bin/sh\necho 'setup: no such command' >&2; exit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	states, err := CheckImage(context.Background(), s.image())

	got := byName(states)[EvalPython]
	want := "omp setup python --check --json exited 2 without a JSON available field: setup: no such command"
	if got.Status != StatusMissing || got.Detail != want {
		t.Errorf("eval-python state = %+v, want missing with %q", got, want)
	}
	if err == nil || !strings.Contains(err.Error(), "capability eval-python is missing") {
		t.Errorf("CheckImage = %v, want it to name eval-python", err)
	}
}

func TestCheckImageMarksEveryImageRowUnansweredUnderAnEndedContext(t *testing.T) {
	s := newStubs(t)
	ran := filepath.Join(t.TempDir(), "ran")
	record := "#!/bin/sh\n: >" + shellprefix.Literal(ran) + "\n"
	for _, name := range []string{"chromium", "go"} {
		s.install(name, record)
	}
	img := s.image()
	img.Launch = "sh -c ': >\"$0\"' " + shellprefix.Literal(ran)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	states, err := CheckImage(ctx, img)

	if err != nil {
		t.Errorf("CheckImage under an ended context = %v, want no error: no row was found missing", err)
	}
	if len(states) != len(Table) {
		t.Fatalf("CheckImage rendered %d rows, want every row of the table (%d)", len(states), len(Table))
	}
	for i, row := range Table {
		want := map[Site]string{SiteImage: StatusUnanswered, SiteLive: StatusReported, SiteDeployment: StatusReported, SiteWithheld: StatusWithheld}[row.Site]
		if states[i].Name != row.Name || states[i].Status != want {
			t.Errorf("row %d = %+v, want %s %s", i, states[i], row.Name, want)
		}
		if row.Site == SiteImage && states[i].Detail != "not checked: context canceled" {
			t.Errorf("%s detail = %q, want %q", row.Name, states[i].Detail, "not checked: context canceled")
		}
	}
	if _, statErr := os.Stat(ran); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("a check ran a command under the ended context (%s: %v)", ran, statErr)
	}
}

func TestCheckImageKeepsARowMissingBeforeTheDeadlineAndMarksTheRestUnanswered(t *testing.T) {
	s := newStubs(t)
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sleep, filepath.Join(s.bin, "sleep")); err != nil {
		t.Fatal(err)
	}
	s.install("chromium", "#!/bin/sh\nexec sleep 30\n")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	states, err := CheckImage(ctx, s.image("LEGION_TEST_NO_PYTHON=1"))

	if want := "capability eval-python is missing: omp setup python --check reports available=false"; err == nil || err.Error() != want {
		t.Errorf("CheckImage = %v, want the error %q alone", err, want)
	}
	got := byName(states)
	if got[EvalJS].Status != StatusPresent || got[EvalPython].Status != StatusMissing {
		t.Errorf("eval-js = %+v, eval-python = %+v; want present and missing, each checked before the deadline", got[EvalJS], got[EvalPython])
	}
	for _, name := range []Name{Browser, LSP, CodeGraph, Skills, Toolchain, ClaudeCode} {
		if got[name].Status != StatusUnanswered || got[name].Detail != "not checked: context deadline exceeded" {
			t.Errorf("%s = %+v, want unanswered (not checked: context deadline exceeded)", name, got[name])
		}
	}
}

func TestCheckImageKeepsARowItsOwnTimeoutEndedMissingThoughItsStopOutlastsTheDeadline(t *testing.T) {
	was := commandTimeout
	commandTimeout = time.Second
	t.Cleanup(func() { commandTimeout = was })
	limit := commandTimeout
	s := newStubs(t)
	marker := filepath.Join(t.TempDir(), "started")
	s.install("chromium", "#!/bin/sh\n: >"+shellprefix.Literal(marker)+"\ntrap '/bin/sleep 0.9; exit 1' TERM\n/bin/sleep 30 & wait\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := make(chan bool, 1)
	go func() {
		for bound := time.Now().Add(10 * time.Second); time.Now().Before(bound); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(marker); err == nil {
				time.Sleep(limit + 400*time.Millisecond)
				cancel()
				seen <- true
				return
			}
		}
		t.Error("the browser's Chromium never wrote its marker within 10s")
		seen <- false
	}()

	states, err := CheckImage(ctx, s.image())
	ended := ctx.Err() != nil

	if !<-seen {
		t.Fatal("the browser's Chromium never started, so the row covers no window")
	}
	if !ended {
		t.Fatal("CheckImage returned before the context ended; the row needs the context to end while the timeout's stop is under way")
	}
	got := byName(states)
	if browser := got[Browser]; browser.Status != StatusMissing || !strings.HasSuffix(browser.Detail, " --version: timed out after 1s") {
		t.Fatalf("browser = %+v, want missing, its Chromium timed out after 1s", browser)
	}
	if want := "capability browser is missing: " + got[Browser].Detail; err == nil || err.Error() != want {
		t.Errorf("CheckImage = %v, want the error %q alone", err, want)
	}
	notChecked := "not checked: " + ctx.Err().Error()
	for _, name := range []Name{LSP, CodeGraph, Skills, Toolchain, ClaudeCode} {
		if got[name].Status != StatusUnanswered || got[name].Detail != notChecked {
			t.Errorf("%s = %+v, want unanswered (%s)", name, got[name], notChecked)
		}
	}
}

func TestRunReportsTheCommandsOwnExitWhenAChildHoldsItsOutputPastTheBudget(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "lingering.pid")
	t.Cleanup(func() { killPIDFile(t, pidFile) })
	img := Image{Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: t.TempDir()}
	budget := procgroup.WaitDelay - 100*time.Millisecond

	started := time.Now()
	r := img.runWithin(context.Background(), budget, "sh", "-c", `echo 1.2.3; sleep 30 & echo $! >"$1"; exit 0`, "sh", pidFile)
	elapsed := time.Since(started)

	if elapsed < budget {
		t.Fatalf("the run returned after %s, inside its %s budget: nothing held the pipe past the deadline, so this run proves nothing", elapsed, budget)
	}
	if r.err != nil || r.exit != 0 || strings.TrimSpace(r.stdout) != "1.2.3" {
		t.Errorf("run = exit %d, error %v, stdout %q after %s; want exit 0, no error, and the answer: the command exited on its own inside its %s budget",
			r.exit, r.err, r.stdout, elapsed, budget)
	}
}

func TestRunReportsACommandItsBudgetCutOffAsTimedOut(t *testing.T) {
	img := Image{Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: t.TempDir()}

	r := img.runWithin(context.Background(), time.Second, "sh", "-c", "exec sleep 30")

	if r.err == nil || r.err.Error() != "timed out after 1s" {
		t.Errorf("run = exit %d, error %v; want the error \"timed out after 1s\": the budget cut the command off", r.exit, r.err)
	}
	if r.cut {
		t.Error("run is cut, want a run its own budget ended, which the caller's context did not cut")
	}
}

func TestRunDoesNotReportACommandItsCallerStoppedAsTimedOut(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	img := Image{Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			if _, err := os.Stat(started); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()

	r := img.runWithin(ctx, time.Minute, "sh", "-c", `: >"$1"; exec sleep 30`, "sh", started)

	if r.err == nil || r.err.Error() != "signal: terminated" {
		t.Errorf("run = exit %d, error %v; want the error \"signal: terminated\": the caller's context ended the command inside its minute, which is no timeout and leaves no exit", r.exit, r.err)
	}
	if !r.cut {
		t.Error("run is not cut, want a run the caller's context cut")
	}
}

func TestRunReportsACommandItsCallerKeptFromStartingAsCut(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	img := Image{Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	r := img.runWithin(ctx, time.Minute, "sh", "-c", `: >"$1"`, "sh", ran)

	if !r.cut {
		t.Error("run is not cut, want a run the caller's ended context kept from starting")
	}
	if !errors.Is(r.err, context.Canceled) {
		t.Errorf("run = exit %d, error %v; want the context's own error, context.Canceled, and no timeout", r.exit, r.err)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the command ran under the ended context (%s: %v)", ran, err)
	}
}

func TestRunKeepsWhatACommandASignalEndedPrinted(t *testing.T) {
	img := Image{Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: t.TempDir()}

	r := img.runWithin(context.Background(), time.Minute, "sh", "-c", "echo 'cannot read overlay.yml' >&2; kill -KILL $$")

	if want := "signal: killed\ncannot read overlay.yml"; r.err == nil || r.err.Error() != want || r.failure() != want {
		t.Errorf("run = error %v, failure %q; want %q", r.err, r.failure(), want)
	}
}

func killPIDFile(t *testing.T, pidFile string) {
	t.Helper()
	raw, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}

func TestReadModelFallback(t *testing.T) {
	s := newStubs(t)
	for name, testCase := range map[string]struct {
		img  Image
		want string
	}{
		"off by default":                 {s.image(), bootprobe.ModelFallbackOff},
		"on":                             {s.image("LEGION_TEST_FALLBACK_ON=1"), bootprobe.ModelFallbackOn},
		"the launch is a shell fragment": {Image{Launch: "/usr/bin/env LEGION_TEST_FALLBACK_ON=1 " + shellprefix.Literal(s.omp), Env: s.image().Env, WorkDir: t.TempDir()}, bootprobe.ModelFallbackOn},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ReadModelFallback(context.Background(), testCase.img)
			if err != nil || got != testCase.want {
				t.Errorf("ReadModelFallback = %q, %v, want %q", got, err, testCase.want)
			}
		})
	}
	t.Run("a failing command", func(t *testing.T) {
		img := s.image()
		img.Launch = shellprefix.Literal(s.omp) + " --bogus"
		_, err := ReadModelFallback(context.Background(), img)
		want := shellprefix.Literal(s.omp) + " --bogus config get retry.modelFallback --json exited 64: fake omp: unexpected argv: --bogus config get retry.modelFallback --json"
		if err == nil || err.Error() != want {
			t.Errorf("ReadModelFallback = %v, want %q", err, want)
		}
	})
	t.Run("no boolean value", func(t *testing.T) {
		omp := filepath.Join(t.TempDir(), "omp")
		if err := os.WriteFile(omp, []byte("#!/bin/sh\necho '{\"key\":\"retry.modelFallback\",\"value\":null}'\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		img := s.image()
		img.Launch = shellprefix.Literal(omp)
		_, err := ReadModelFallback(context.Background(), img)
		if err == nil || !strings.Contains(err.Error(), "printed no JSON object with a boolean value: {\"key\":\"retry.modelFallback\",\"value\":null}") {
			t.Errorf("ReadModelFallback = %v, want an error quoting the output", err)
		}
	})
	t.Run("a launch that cannot run", func(t *testing.T) {
		img := s.image()
		img.Launch = "/nonexistent/omp"
		_, err := ReadModelFallback(context.Background(), img)
		if err == nil || !strings.Contains(err.Error(), "/nonexistent/omp config get retry.modelFallback --json exited 127") {
			t.Errorf("ReadModelFallback = %v, want the shell's 127 for a launch it cannot exec", err)
		}
	})
}

func scriptedOmp(t *testing.T, version, help string, code int) string {
	t.Helper()
	omp := filepath.Join(t.TempDir(), "omp")
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"--version) printf '%s\\n' " + shellprefix.Literal(version) + "; exit " + strconv.Itoa(code) + " ;;\n" +
		"--help) printf '%s\\n' " + shellprefix.Literal(help) + "; exit " + strconv.Itoa(code) + " ;;\n" +
		"*) echo \"fake omp: unexpected argv: $*\" >&2; exit 64 ;;\nesac\n"
	if err := os.WriteFile(omp, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return shellprefix.Literal(omp)
}

const withoutSessionID = `omp v18.18.6

FLAGS
  -c, --continue                        Continue previous session
  -r, --resume=<value>                  Resume a session (by ID prefix, path, or picker if omitted)
      --restore=<value>                 Resume a session as --resume does, then go on with what its last process left unfinished
      --session-dir=<value>             Directory for session storage and lookup
      --no-session                      Don't save session (ephemeral)

Plugin Options:
  --plugin-dir <path>        Load plugin from directory (repeatable)`

func TestReadOmpSessionFlagsRecognizesTheDefinedFlags(t *testing.T) {
	s := newStubs(t)
	for name, testCase := range map[string]struct {
		help string
		want OmpSessionFlags
	}{
		"the first release with --session-id": {
			withoutSessionID + "\n      --session-id=<value>              Start a new session under this id (a lowercase UUID); refused when a stored session already holds it",
			OmpSessionFlags{SessionID: bootprobe.OmpFlagTaken, ResumeInCWD: bootprobe.OmpFlagAbsent},
		},
		"both flags": {
			withoutSessionID + "\n      --session-id=<value> Start a session\n      --resume-in-cwd Resume in the current working directory",
			OmpSessionFlags{SessionID: bootprobe.OmpFlagTaken, ResumeInCWD: bootprobe.OmpFlagTaken},
		},
		"both after short flags": {
			withoutSessionID + "\n  -s, --session-id=<value> Start a session\n  -C, --resume-in-cwd Resume in the current working directory",
			OmpSessionFlags{SessionID: bootprobe.OmpFlagTaken, ResumeInCWD: bootprobe.OmpFlagTaken},
		},
		"only --resume-in-cwd, alone at the line's end": {
			"FLAGS\n      --resume-in-cwd",
			OmpSessionFlags{SessionID: bootprobe.OmpFlagAbsent, ResumeInCWD: bootprobe.OmpFlagTaken},
		},
		"neither on a release before both": {
			withoutSessionID,
			OmpSessionFlags{SessionID: bootprobe.OmpFlagAbsent, ResumeInCWD: bootprobe.OmpFlagAbsent},
		},
		"descriptions that mention both": {
			withoutSessionID + "\n      --fork=<value> Start a session as --session-id does\n      --continue Resume as --resume-in-cwd does",
			OmpSessionFlags{SessionID: bootprobe.OmpFlagAbsent, ResumeInCWD: bootprobe.OmpFlagAbsent},
		},
		"longer flags": {
			withoutSessionID + "\n      --session-id-file=<value> Read a session ID\n      --resume-in-cwd-file=<value> Read a launch directory",
			OmpSessionFlags{SessionID: bootprobe.OmpFlagAbsent, ResumeInCWD: bootprobe.OmpFlagAbsent},
		},
	} {
		t.Run(name, func(t *testing.T) {
			img := s.image()
			img.Launch = scriptedOmp(t, "omp/18.18.6", testCase.help, 0)
			if got, err := ReadOmpSessionFlags(context.Background(), img); err != nil || got != testCase.want {
				t.Errorf("ReadOmpSessionFlags = %+v, %v, want %+v", got, err, testCase.want)
			}
		})
	}
}

func TestReadOmpSessionFlagsIsAnErrorWhenTheHelpIsNotRead(t *testing.T) {
	s := newStubs(t)
	for name, testCase := range map[string]struct {
		launch func(t *testing.T) string
		want   func(launch string) string
	}{
		"a failing command": {
			func(t *testing.T) string { return scriptedOmp(t, "omp/18.18.6", "Error: the profile is locked", 1) },
			func(launch string) string { return launch + " --help exited 1: Error: the profile is locked" },
		},
		"no help": {
			func(t *testing.T) string { return scriptedOmp(t, "omp/18.18.6", "", 0) },
			func(launch string) string { return launch + " --help printed no help: " },
		},
		"a launch that cannot run": {
			func(*testing.T) string { return "/nonexistent/omp" },
			func(launch string) string { return launch + " --help exited 127" },
		},
	} {
		t.Run(name, func(t *testing.T) {
			img := s.image()
			img.Launch = testCase.launch(t)
			got, err := ReadOmpSessionFlags(context.Background(), img)
			if want := testCase.want(img.Launch); err == nil || got != (OmpSessionFlags{}) || !strings.HasPrefix(err.Error(), want) {
				t.Errorf("ReadOmpSessionFlags = %+v, %v, want no state and an error beginning %q", got, err, want)
			}
		})
	}
}

func TestReadOmpVersion(t *testing.T) {
	s := newStubs(t)
	t.Run("the first line", func(t *testing.T) {
		img := s.image()
		img.Launch = "/usr/bin/env LEGION_TEST_UNUSED=1 " + scriptedOmp(t, "  omp/18.18.6  \nbuilt from sami.20261117-074351", withoutSessionID, 0)
		if got, err := ReadOmpVersion(context.Background(), img); err != nil || got != "omp/18.18.6" {
			t.Errorf("ReadOmpVersion = %q, %v, want %q", got, err, "omp/18.18.6")
		}
	})
	t.Run("a failing command", func(t *testing.T) {
		img := s.image()
		img.Launch = scriptedOmp(t, "omp: cannot read its install", withoutSessionID, 1)
		_, err := ReadOmpVersion(context.Background(), img)
		if want := img.Launch + " --version exited 1: omp: cannot read its install"; err == nil || err.Error() != want {
			t.Errorf("ReadOmpVersion = %v, want %q", err, want)
		}
	})
	t.Run("no version", func(t *testing.T) {
		img := s.image()
		img.Launch = scriptedOmp(t, " ", withoutSessionID, 0)
		_, err := ReadOmpVersion(context.Background(), img)
		if want := img.Launch + " --version printed no version: "; err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("ReadOmpVersion = %v, want an error beginning %q", err, want)
		}
	})
}

func TestEnvValueTakesTheLastAssignment(t *testing.T) {
	if got := envValue([]string{"PATH=a", "PATH=b"}, "PATH"); got != "b" {
		t.Errorf("envValue = %q, want the last assignment", got)
	}
}

func TestLinesPrintInTableOrder(t *testing.T) {
	s := newStubs(t)
	states, err := CheckImage(context.Background(), s.image())
	if err != nil {
		t.Fatal(err)
	}
	var names []Name
	for _, state := range states {
		names = append(names, state.Name)
		if !strings.HasPrefix(state.String(), "probe-image: capability "+string(state.Name)+": "+state.Status+" (") || !strings.HasSuffix(state.String(), ")") {
			t.Errorf("State.String() = %q, want the probe's row shape", state.String())
		}
	}
	var want []Name
	for _, row := range Table {
		want = append(want, row.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("states name %v, want Table's order %v", names, want)
	}
}

func TestStateStringIsTheProbeLine(t *testing.T) {
	state := State{Name: Browser, Status: StatusPresent, Detail: "x"}
	if want := "probe-image: capability browser: present (x)"; state.String() != want {
		t.Errorf("State.String() = %q, want %q", state.String(), want)
	}
}

func TestACheckQuotesNoWordOfTheLaunchPrefix(t *testing.T) {
	const value = "madeUpPrefixToken0123456789"
	img := Image{Prefix: []string{"env", "OMP_TOKEN=" + value}, Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: t.TempDir()}
	r := img.run(context.Background(), "sh", "-c", `echo "OMP_TOKEN=`+value+` refused: `+value+`" >&2; exit 1`)
	if got := r.failure(); strings.Contains(got, value[:10]) || !strings.Contains(got, "<prefix word 1> refused: <prefix word 1>") {
		t.Fatalf("the check quoted %q, want the prefix's word and value as <prefix word 1>", got)
	}
}

func TestTheLaunchChecksQuoteNoWordOfTheLaunchPrefix(t *testing.T) {
	const token = "madeUpPrefixToken0123456789"
	dir := t.TempDir()
	overlay := filepath.Join(dir, "overlay.yml")
	if err := os.WriteFile(overlay, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, exit := range []int{3, 0} {
		wrapper := filepath.Join(dir, fmt.Sprintf("madeup-wrapper-%d", exit))
		if err := os.WriteFile(wrapper, []byte(fmt.Sprintf("#!/bin/sh\necho \"wrapper: refusing $1\" >&2\nexit %d\n", exit)), 0o755); err != nil {
			t.Fatal(err)
		}
		prefix := []string{wrapper, "--token=" + token}
		img := Image{Launch: omplaunch.WithPrefix(prefix, "omp"), Shown: omplaunch.WithPrefixShown(prefix, "omp"), Prefix: prefix,
			Env: []string{"PATH=" + os.Getenv("PATH")}, WorkDir: dir}
		_, fallbackErr := ReadModelFallback(context.Background(), img)
		_, versionErr := ReadOmpVersion(context.Background(), img)
		_, flagErr := ReadOmpSessionFlags(context.Background(), img)
		printed := map[string]string{"ReadModelFallback": fmt.Sprint(fallbackErr), "ReadOmpVersion": fmt.Sprint(versionErr),
			"ReadOmpSessionFlags": fmt.Sprint(flagErr)}
		if exit != 0 {
			refused, overlaysErr := CheckOverlays(context.Background(), img, []string{overlay}, []string{overlay})
			printed["CheckOverlays"] = refused + fmt.Sprint(overlaysErr)
		}
		for name, got := range printed {
			if strings.Contains(got, token[:10]) || !strings.Contains(got, "wrapper: refusing <prefix word 1>") {
				t.Errorf("a wrapper that exits %d: %s quoted %q, want the prefix's argument as <prefix word 1>", exit, name, got)
			}
		}
	}
}
