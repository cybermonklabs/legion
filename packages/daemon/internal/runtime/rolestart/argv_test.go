package rolestart

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testcapture"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func testPlugins() *runtime.PluginInstall {
	return &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
}

const bunInstallFixture = `mkdir -p node_modules/@sjawhar/pi-envoy/dist node_modules/@sjawhar/pi-envoy/bin
: >node_modules/@sjawhar/pi-envoy/dist/dispatch.js
printf '#!/bin/sh\nexit 0\n' >node_modules/@sjawhar/pi-envoy/bin/dispatch
chmod +x node_modules/@sjawhar/pi-envoy/bin/dispatch
`

func TestInstallScriptQuotesShellUnsafeSources(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	plugins := &runtime.PluginInstall{PiLegion: "/tmp/odd dir/pi-legion's.tgz", PiEnvoy: "/tmp/another 'one'.tgz", Contract: 24}
	script := startScript("/home/legion/.local/state/tester", 3, plugins, "", InstallLockWait(2*time.Second, 3))
	if !strings.Contains(script, "pi-legion") || !strings.Contains(script, "another") {
		t.Fatalf("script does not carry the sources it quotes:\n%s", script)
	}
	cmd := exec.Command("sh", "-n", "-c", script, startName)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sh -n the rendered script: %v\n%s\nscript:\n%s", err, out, script)
	}
}

func requireFlock(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/usr/bin/flock"); err != nil {
		t.Skipf("the install script locks with /usr/bin/flock, which this environment lacks: %v", err)
	}
}

func bunInstallArgs(t *testing.T, plugins *runtime.PluginInstall) []string {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	requireFlock(t)
	dir := t.TempDir()
	recorded := filepath.Join(dir, "bun-args")
	stub := filepath.Join(dir, "bun")
	if err := execfile.Write(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > "+shellQuote(recorded)+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	script := startScript(filepath.Join(dir, "state"), 3, plugins, "", InstallLockWait(2*time.Second, 3))
	if !strings.Contains(script, "/usr/local/bin/bun") {
		t.Fatalf("the install script does not call bun by the image path:\n%s", script)
	}
	script = strings.Replace(script, "/usr/local/bin/bun", shellQuote(stub), 1)
	cmd := exec.CommandContext(testwait.Context(t), "sh", "-c", script, startName, "0", "true")
	cmd.WaitDelay = time.Second
	cmd.Env = append(os.Environ(), "BUN_INSTALL_CACHE_DIR="+filepath.Join(dir, "cache"))
	stdout, stderr, err := testcapture.Run(t, cmd)
	if err == nil {
		t.Fatalf("the script ran on past a failed install:\n%s%s", stdout, stderr)
	}
	args, err := os.ReadFile(recorded)
	if err != nil {
		t.Fatalf("the script never ran bun (%v):\n%s%s", err, stdout, stderr)
	}
	return strings.Split(strings.TrimRight(string(args), "\n"), "\n")
}

func TestAVersionSourceIsInstalledAsThePackageAtThatVersion(t *testing.T) {
	t.Parallel()
	args := bunInstallArgs(t, &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24})
	if !slices.Contains(args, "@sjawhar/pi-legion@9.7.0") || !slices.Contains(args, "@sjawhar/pi-envoy@9.6.1") {
		t.Fatalf("bun add was asked for %q, want @sjawhar/pi-legion@9.7.0 and @sjawhar/pi-envoy@9.6.1", args)
	}
	if slices.Contains(args, "9.7.0") || slices.Contains(args, "9.6.1") {
		t.Fatalf("bun add was asked for a bare version in %q, which it reads as a package name", args)
	}
}

func TestATarballOrURLSourceReachesBunVerbatim(t *testing.T) {
	t.Parallel()
	legion, envoy := "/tmp/plugins/sjawhar-pi-legion-9.7.0.tgz", "https://registry.example/pi-envoy-9.6.1.tgz"
	args := bunInstallArgs(t, &runtime.PluginInstall{PiLegion: legion, PiEnvoy: envoy, Contract: 24})
	if !slices.Contains(args, legion) || !slices.Contains(args, envoy) {
		t.Fatalf("bun add was asked for %q, want %q and %q verbatim", args, legion, envoy)
	}
}

func TestAnUppercaseSchemeReachesBunVerbatim(t *testing.T) {
	t.Parallel()
	legion := "HTTPS://cache/x.tgz"
	args := bunInstallArgs(t, &runtime.PluginInstall{PiLegion: legion, PiEnvoy: "9.6.1", Contract: 24})
	if !slices.Contains(args, legion) {
		t.Fatalf("bun add was asked for %q, want %q verbatim", args, legion)
	}
}

func TestADispatchVersionSourceIsInstalledAsThePackageAtThatVersion(t *testing.T) {
	t.Parallel()
	args := bunInstallArgs(t, &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", PiDispatch: "9.5.0", Contract: 24})
	if !slices.Contains(args, "@sjawhar/pi-dispatch@9.5.0") {
		t.Fatalf("bun add was asked for %q, want @sjawhar/pi-dispatch@9.5.0", args)
	}
	if !slices.Contains(args, "@sjawhar/pi-legion@9.7.0") || !slices.Contains(args, "@sjawhar/pi-envoy@9.6.1") {
		t.Fatalf("bun add was asked for %q, want the pair too", args)
	}
}

func TestStartArgvIsAgentUnchangedWithoutPluginsOrSetup(t *testing.T) {
	t.Parallel()
	agent := []string{"/opt/omp/bin/omp", "--mode", "rpc"}
	for name, setup := range map[string][]string{"nil": nil, "empty": {}} {
		got := StartArgv("/home/legion/.local/state/tester", 1, nil, "", setup, agent, InstallLockWait(2*time.Second, 3))
		if !slices.Equal(got, agent) {
			t.Fatalf("StartArgv(nil plugins, %s setup) = %q, want %q unchanged", name, got, agent)
		}
	}
}

type claudeCodeRun struct {
	startRun
	agentRan                 bool
	npmArgs, flockArgs       []string
	npmDir                   string
	stateHome, cache, genDir string
	configDir, pin           string
}

func runClaudeStart(t *testing.T, machine, npmBody string, seedCache ...func(t *testing.T, cache string)) claudeCodeRun {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node in this environment: the install's version check runs on it")
	}
	requireFlock(t)
	dir := t.TempDir()
	pin := filepath.Join(dir, "pin")
	if err := os.Mkdir(pin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"package.json", "package-lock.json"} {
		body, err := os.ReadFile(filepath.Join("..", "..", "..", "docker", "claude-code", file))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pin, file), body, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run := claudeCodeRun{stateHome: filepath.Join(dir, "state", "tester"), cache: filepath.Join(dir, "cache", "legion-claude-code"), pin: pin}
	run.genDir = claudeCodeGenDir(run.stateHome, 3)
	run.configDir = filepath.Join(run.stateHome, "claude")
	earlier := claudeCodeGenDir(run.stateHome, 2)
	if err := os.MkdirAll(earlier, 0o700); err != nil {
		t.Fatal(err)
	}
	npmLog, agentLog := filepath.Join(dir, "npm.log"), filepath.Join(dir, "agent.log")
	npm := filepath.Join(dir, "npm")
	stub := "#!/bin/sh\n{ pwd; printf '%s\\n' \"$@\"; } >" + shellQuote(npmLog) + "\n" + npmBody
	if err := execfile.Write(npm, []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	flockLog, flock := filepath.Join(dir, "flock.log"), filepath.Join(dir, "flock")
	if err := execfile.Write(flock, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >"+shellQuote(flockLog)+"\nexec /usr/bin/flock \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	uname := "#!/bin/sh\n[ \"$*\" = -m ] || { echo \"stand-in uname: asked $*, answers only -m\" >&2; exit 2; }\nprintf '%s\\n' " + shellQuote(machine) + "\n"
	if err := execfile.Write(filepath.Join(bin, "uname"), []byte(uname), 0o700); err != nil {
		t.Fatal(err)
	}
	script := startScript(run.stateHome, 3, nil, run.configDir, InstallLockWait(2*time.Second, 3))
	if !strings.Contains(script, "/usr/local/bin/npm ") || !strings.Contains(script, claudeCodePin+"/") {
		t.Fatalf("the start script does not call npm by the image path or install from the image's pin:\n%s", script)
	}
	script = strings.Replace(script, "/usr/local/bin/npm ", shellQuote(npm)+" ", 1)
	script = strings.ReplaceAll(script, claudeCodePin+"/", strings.ReplaceAll(pin, "'", `'\''`)+"/")
	script = strings.ReplaceAll(script, runtimeDirLines(ClaudeRuntimeDir), runtimeDirLines(filepath.Join(dir, "runtime")))
	script = strings.ReplaceAll(script, "/usr/bin/flock ", shellQuote(flock)+" ")
	if strings.Contains(script, ClaudeRuntimeDir) {
		t.Fatalf("the start script still names %s, which this run would make on the machine that runs the test:\n%s", ClaudeRuntimeDir, script)
	}
	for _, seed := range seedCache {
		seed(t, run.cache)
	}
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", script, startName, "0", "/bin/sh", "-c", `echo ran >"$0"`, agentLog)
	cmd.WaitDelay = time.Second
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "XDG_CACHE_HOME="+filepath.Join(dir, "cache"), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	stdout, stderr, err := testcapture.Run(t, cmd)
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		run.exit = exit.ExitCode()
	default:
		t.Fatalf("run the start wrapper: %v", err)
	}
	run.stdout, run.stderr = stdout, stderr
	_, err = os.Stat(agentLog)
	run.agentRan = err == nil
	if body, err := os.ReadFile(npmLog); err == nil {
		lines := strings.Split(strings.TrimRight(string(body), "\n"), "\n")
		run.npmDir, run.npmArgs = lines[0], lines[1:]
	}
	if body, err := os.ReadFile(flockLog); err == nil {
		run.flockArgs = strings.Split(strings.TrimRight(string(body), "\n"), "\n")
	}
	if _, err := os.Stat(earlier); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("generation 2's install is still under the role's root (%v): an old copy accumulates on the issue's volume", err)
	}
	return run
}

func claudeCodeStub(platform, version string) string {
	dir := "node_modules/@anthropic-ai/claude-code-" + platform
	return "mkdir -p " + dir + "\n" +
		"printf '#!/bin/sh\\necho \"%s (Claude Code)\"\\n' " + shellQuote(version) + " >" + dir + "/claude\n" +
		"chmod +x " + dir + "/claude\n"
}

func claudeCodePlatformBinary(genDir, platform string) string {
	return genDir + "/node_modules/@anthropic-ai/claude-code-" + platform + "/claude"
}

func pinnedClaudeCode(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "docker", "claude-code", "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pin struct {
		Dependencies map[string]string `json:"dependencies"`
	}
	if err := json.Unmarshal(body, &pin); err != nil {
		t.Fatal(err)
	}
	version := pin.Dependencies["@anthropic-ai/claude-code"]
	if version == "" {
		t.Fatal("packages/daemon/docker/claude-code/package.json pins no @anthropic-ai/claude-code")
	}
	return version
}

func TestAClaudeLaunchInstallsThePinnedClaudeCode(t *testing.T) {
	t.Parallel()
	pinned := pinnedClaudeCode(t)
	for name, tc := range map[string]struct {
		machine, npm string
		platform     string
		noBuild      bool
		stderr       func(run claudeCodeRun) []string
	}{
		"an install of the pinned version on x86_64":  {machine: "x86_64", npm: claudeCodeStub("linux-x64", pinned) + "exit 0\n", platform: "linux-x64"},
		"an install of the pinned version on aarch64": {machine: "aarch64", npm: claudeCodeStub("linux-arm64", pinned) + "exit 0\n", platform: "linux-arm64"},
		"an install that fails": {machine: "x86_64", npm: "echo 'npm error code EINTEGRITY' >&2\nexit 1\n",
			stderr: func(run claudeCodeRun) []string {
				return []string{"npm error code EINTEGRITY",
					"legion claude-code: installing the Claude Code " + run.pin + "/package-lock.json pins into " + run.genDir + " failed"}
			},
		},
		"an install of another version": {machine: "x86_64", npm: claudeCodeStub("linux-x64", "0.0.1") + "exit 0\n",
			stderr: func(run claudeCodeRun) []string {
				return []string{"legion claude-code: " + claudeCodePlatformBinary(run.genDir, "linux-x64") + ` --version printed "0.0.1 (Claude Code)"; ` +
					run.pin + "/package.json pins " + pinned}
			},
		},
		"an install of another version on aarch64": {machine: "aarch64", npm: claudeCodeStub("linux-arm64", "0.0.1") + "exit 0\n",
			stderr: func(run claudeCodeRun) []string {
				return []string{"legion claude-code: " + claudeCodePlatformBinary(run.genDir, "linux-arm64") + ` --version printed "0.0.1 (Claude Code)"; ` +
					run.pin + "/package.json pins " + pinned}
			},
		},
		"an install that leaves no binary": {machine: "x86_64", npm: "exit 0\n",
			stderr: func(run claudeCodeRun) []string {
				return []string{"legion claude-code: running " + claudeCodePlatformBinary(run.genDir, "linux-x64") + " --version: "}
			},
		},
		"an aarch64 install that leaves only the x86_64 binary": {machine: "aarch64", npm: claudeCodeStub("linux-x64", pinned) + "exit 0\n",
			stderr: func(run claudeCodeRun) []string {
				return []string{"legion claude-code: running " + claudeCodePlatformBinary(run.genDir, "linux-arm64") + " --version: "}
			},
		},
		"a machine with no Claude Code build": {machine: "riscv64", npm: claudeCodeStub("linux-x64", pinned) + "exit 0\n", noBuild: true,
			stderr: func(claudeCodeRun) []string {
				return []string{"legion claude-code: uname -m answered riscv64, and Claude Code is installed only on x86_64 and aarch64"}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := runClaudeStart(t, tc.machine, tc.npm)
			if tc.noBuild {
				if run.npmArgs != nil {
					t.Errorf("npm ran with %q on a machine with no Claude Code build", run.npmArgs)
				}
			} else {
				if run.npmDir != run.genDir {
					t.Errorf("npm ran in %q, want the generation's directory %s", run.npmDir, run.genDir)
				}
				if want := []string{"ci", "--ignore-scripts", "--omit=dev", "--no-audit", "--no-fund", "--cache", run.cache}; !slices.Equal(run.npmArgs, want) {
					t.Errorf("npm was run with %q, want %q", run.npmArgs, want)
				}
				for _, file := range []string{"package.json", "package-lock.json"} {
					if _, err := os.Stat(filepath.Join(run.genDir, file)); err != nil {
						t.Errorf("the generation's directory holds no copy of the pin's %s: %v", file, err)
					}
				}
			}
			if info, err := os.Stat(run.configDir); err != nil || !info.IsDir() {
				t.Errorf("the start script left %s as %v (%v), want the directory made", run.configDir, info, err)
			}
			if run.stdout != "" {
				t.Errorf("the wrapper wrote %q to stdout, the shim's frame stream", run.stdout)
			}
			if tc.platform != "" {
				if run.exit != 0 || !run.agentRan {
					t.Fatalf("the wrapper exited %d and the agent ran: %v, want the agent started:\n%s", run.exit, run.agentRan, run.stderr)
				}
				named := ClaudeCodeBinary(run.stateHome, 3)
				reached, err := filepath.EvalSymlinks(named)
				if err != nil {
					t.Fatalf("the generation's Claude Code is not where its agent command names it: %v", err)
				}
				if want, err := filepath.EvalSymlinks(claudeCodePlatformBinary(run.genDir, tc.platform)); err != nil || reached != want {
					t.Errorf("the agent command's %s reaches %s, want the %s package's binary %s (%v)", named, reached, tc.platform, want, err)
				}
				if out, err := exec.Command(named, "--version").Output(); err != nil || strings.TrimSpace(string(out)) != pinned+" (Claude Code)" {
					t.Errorf("%s --version = %q (%v), want the pinned %s", named, out, err, pinned)
				}
				return
			}
			if run.exit != 1 || run.agentRan {
				t.Errorf("the wrapper exited %d and the agent ran: %v, want exit 1 with the agent never started", run.exit, run.agentRan)
			}
			for _, want := range tc.stderr(run) {
				if !strings.Contains(run.stderr, want) {
					t.Errorf("stderr is %q, want the failure named by %q", run.stderr, want)
				}
			}
		})
	}
}

func TestAClaudeLaunchMakesItsSharedNpmCacheWhateverItFinds(t *testing.T) {
	t.Parallel()
	pinned := pinnedClaudeCode(t)
	for name, seed := range map[string]func(t *testing.T, cache string){
		"a directory another role made first": func(t *testing.T, cache string) {
			t.Helper()
			if err := os.MkdirAll(cache, 0o700); err != nil {
				t.Fatal(err)
			}
		},
		"the regular file an interrupted flock left": func(t *testing.T, cache string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Dir(cache), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cache, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := runClaudeStart(t, "x86_64", claudeCodeStub("linux-x64", pinned)+"exit 0\n", seed)
			if run.exit != 0 || !run.agentRan {
				t.Fatalf("the wrapper exited %d and the agent ran: %v, want the agent started:\n%s",
					run.exit, run.agentRan, run.stderr)
			}
			if info, err := os.Stat(run.cache); err != nil || !info.IsDir() {
				t.Errorf("the shared npm cache is %v (%v), want the directory npm was pointed at", info, err)
			}
		})
	}
}

func TestAClaudeLaunchInstallsUnderTheSharedNpmCacheLockForAtMostTheInstallLockWait(t *testing.T) {
	t.Parallel()
	pinned := pinnedClaudeCode(t)
	t.Run("npm runs under flock with the wait while the start script holds the lock", func(t *testing.T) {
		t.Parallel()
		probe := "if /usr/bin/flock -n \"$7\" true; then echo 'npm ran while the shared cache was unlocked' >&2; exit 9; fi\n"
		run := runClaudeStart(t, "x86_64", probe+claudeCodeStub("linux-x64", pinned)+"exit 0\n")
		if run.exit != 0 || !run.agentRan {
			t.Errorf("the wrapper exited %d and the agent ran: %v, want npm to find the cache locked and the agent started:\n%s",
				run.exit, run.agentRan, run.stderr)
		}
		want := []string{"-w", fmt.Sprint(InstallLockWait(2*time.Second, 3)), "--", run.cache}
		if len(run.flockArgs) <= len(want) || !slices.Equal(run.flockArgs[:len(want)], want) || !slices.Equal(run.flockArgs[len(want)+1:], run.npmArgs) {
			t.Errorf("the start script ran flock with %q, want %q, then npm and its arguments %q", run.flockArgs, want, run.npmArgs)
		}
	})
	t.Run("a lock another install holds past the wait fails the launch", func(t *testing.T) {
		t.Parallel()
		run := runClaudeStart(t, "x86_64", claudeCodeStub("linux-x64", pinned)+"exit 0\n", func(t *testing.T, cache string) {
			t.Helper()
			if err := os.MkdirAll(cache, 0o700); err != nil {
				t.Fatal(err)
			}
			holder, err := os.Open(cache)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Close() })
			if err := syscall.Flock(int(holder.Fd()), syscall.LOCK_EX); err != nil {
				t.Fatal(err)
			}
		})
		if run.exit != 1 || run.agentRan || run.npmArgs != nil {
			t.Errorf("the wrapper exited %d, the agent ran: %v and npm ran with %q, want exit 1 with neither run:\n%s",
				run.exit, run.agentRan, run.npmArgs, run.stderr)
		}
		if want := "legion claude-code: installing the Claude Code " + run.pin + "/package-lock.json pins into " + run.genDir + " failed"; !strings.Contains(run.stderr, want) {
			t.Errorf("stderr is %q, want the failure named by %q", run.stderr, want)
		}
	})
}

func installLockProbe(t *testing.T, unlock bool) []string {
	t.Helper()
	dir := t.TempDir()
	logPath, cache, stub := filepath.Join(dir, "log"), filepath.Join(dir, "cache"), filepath.Join(dir, "bun")
	body := "#!/bin/sh\n" +
		"printf 'start %s\\n' \"$LEGION_TEST_ID\" >> \"$LEGION_TEST_LOG\"\n" +
		"sleep 0.3\n" +
		"printf 'end %s\\n' \"$LEGION_TEST_ID\" >> \"$LEGION_TEST_LOG\"\n" +
		bunInstallFixture +
		"exit 0\n"
	if err := execfile.Write(stub, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		script := startScript(filepath.Join(dir, "state-"+id), 3, testPlugins(), "", InstallLockWait(2*time.Second, 3))
		script = strings.Replace(script, "/usr/local/bin/bun", shellQuote(stub), 1)
		if unlock {
			start := strings.Index(script, "/usr/bin/flock ")
			end := strings.Index(script, "-- \"$cache\" ")
			if start < 0 || end < start {
				t.Fatalf("the rendered script does not take /usr/bin/flock on the cache, so the control cannot strip it:\n%s", script)
			}
			script = script[:start] + script[end+len("-- \"$cache\" "):]
		}
		cmd := exec.Command("sh", "-c", script, startName, "0", "true")
		cmd.Env = append(os.Environ(),
			"BUN_INSTALL_CACHE_DIR="+cache,
			"LEGION_TEST_LOG="+logPath,
			"LEGION_TEST_ID="+id,
		)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = cmd.Wait()
		}()
	}
	testwait.Returns(t, "the two start scripts to exit", wg.Wait)
	recorded, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("neither script ran the stand-in bun: %v", err)
	}
	return strings.Split(strings.TrimRight(string(recorded), "\n"), "\n")
}

func overlapped(lines []string) (overlap bool, err error) {
	running := map[string]bool{}
	done := map[string]bool{}
	for _, line := range lines {
		event, id, ok := strings.Cut(line, " ")
		if !ok {
			return false, fmt.Errorf("unreadable log line %q", line)
		}
		switch event {
		case "start":
			if running[id] || done[id] {
				return false, fmt.Errorf("%q started twice", id)
			}
			if len(running) > 0 {
				overlap = true
			}
			running[id] = true
		case "end":
			if !running[id] {
				return false, fmt.Errorf("%q ended without starting", id)
			}
			delete(running, id)
			done[id] = true
		default:
			return false, fmt.Errorf("unreadable log line %q", line)
		}
	}
	if len(running) > 0 || len(done) != 2 {
		return false, fmt.Errorf("the log is not two completed installs: %q", lines)
	}
	return overlap, nil
}

//nolint:paralleltest // its unlocked control needs two shells' 300 ms stand-in installs to overlap, which other tests' load could keep apart.
func TestTwoRenderedInstallsSerialiseOnTheSharedBunCache(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	requireFlock(t)

	locked := installLockProbe(t, false)
	overlap, err := overlapped(locked)
	if err != nil {
		t.Fatalf("the locked run's log: %v", err)
	}
	if overlap {
		t.Fatalf("two locked installs overlapped, so the lock serialises nothing: %q", locked)
	}

	const controlAttempts = 5
	for attempt := 1; attempt <= controlAttempts; attempt++ {
		unlocked := installLockProbe(t, true)
		overlap, err := overlapped(unlocked)
		if err != nil {
			t.Fatalf("the control run's log: %v", err)
		}
		if overlap {
			return
		}
		t.Logf("control attempt %d did not interleave: %q", attempt, unlocked)
	}
	t.Fatalf("the lockless control never interleaved in %d attempts: the harness proves nothing, so the locked run above passed vacuously", controlAttempts)
}

const (
	queuedInstalls = 5
	installBudget  = time.Second
)

func TestTheInstallLockWaitIsABoundInProportionToTheRegistrationDeadline(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	body := "project: DEMO\nstate_dir: /var/lib/legion\npostgres_dsn: postgres://legion@127.0.0.1:5432/legion\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("LoadForValidation: %v", err)
	}
	for _, tc := range []struct {
		name      string
		boot      time.Duration
		intervals int
		want      int
	}{
		{"the daemon's defaults", cfg.WorkerBootTimeout, cfg.WorkerBootRegistrationDeadlineIntervals, 120},
		{"a halved boot timeout", cfg.WorkerBootTimeout / 2, cfg.WorkerBootRegistrationDeadlineIntervals, 60},
		{"fewer intervals", cfg.WorkerBootTimeout, 2, 80},
		{"a deadline small enough that the floor bites", 800 * time.Millisecond, 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deadline := runtime.RegistrationDeadline(tc.boot, tc.intervals, 0)
			wait := InstallLockWait(tc.boot, tc.intervals)
			if wait != tc.want {
				t.Errorf("the wait at boot %s x %d intervals is %ds, want %ds: the %s deadline's third, floored at a second",
					tc.boot, tc.intervals, wait, tc.want, deadline)
			}
			if wait <= 0 {
				t.Fatalf("the wait at boot %s x %d intervals is %ds, want a positive bound: a non-positive wait renders -w 0, which is -n, and restores the cold-entry race", tc.boot, tc.intervals, wait)
			}
			if wait > 1 && time.Duration(wait)*time.Second*3 > deadline {
				t.Errorf("the wait at boot %s x %d intervals is %ds, more than its third of the %s deadline", tc.boot, tc.intervals, wait, deadline)
			}
			if deadline < 3*time.Second {
				return
			}
			if spent := time.Duration(2*wait)*time.Second + installBudget; spent > deadline {
				t.Errorf("two waits of %ds and a second of install take %s, past the %s registration deadline, so a stalled lock is retired by the deadline rather than failing the launch by its own branch", wait, spent, deadline)
			}
			if queue := queuedInstalls * installBudget; deadline >= 3*queue && time.Duration(wait)*time.Second < queue {
				t.Errorf("the wait at boot %s x %d intervals is %ds, less than the %s the queue this lock creates needs: the last of Legion's six roles of a pod waits for the %d installs before it, so a wait this short fails the launch the lock was added to save",
					tc.boot, tc.intervals, wait, queue, queuedInstalls)
			}
		})
	}
}

type startRun struct {
	exit           int
	stdout, stderr string
}

func runStart(t *testing.T, start, bin, bun, cache string, plugins *runtime.PluginInstall, setup, agent []string) startRun {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	if plugins != nil {
		requireFlock(t)
	}
	dir := t.TempDir()
	if cache == "" {
		cache = filepath.Join(dir, "cache")
	}
	argv := StartArgv(filepath.Join(dir, "state"), 3, plugins, "", setup, agent, InstallLockWait(2*time.Second, 3))
	if bun != "" {
		argv[2] = strings.Replace(argv[2], "/usr/local/bin/bun", shellQuote(bun), 1)
	}
	cmd := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	cmd.WaitDelay = time.Second
	cmd.Dir = start
	cmd.Stdin = strings.NewReader("frame\n")
	cmd.Env = append(os.Environ(),
		"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"BUN_INSTALL_CACHE_DIR="+cache,
	)
	stdout, stderr, err := testcapture.Run(t, cmd)
	var exit *exec.ExitError
	switch {
	case err == nil:
		return startRun{0, stdout, stderr}
	case errors.As(err, &exit):
		return startRun{exit.ExitCode(), stdout, stderr}
	}
	t.Fatalf("run the start wrapper: %v", err)
	return startRun{}
}

func recorder(log, out string, args ...string) []string {
	script := `log=$1; out=$2; shift 2; { pwd; printf 'arg %s\n' "$@"; printf 'stdin %s\n' "$(cat)"; } >>"$log"; echo "$out"`
	return append([]string{"/bin/sh", "-c", script, "recorder", log, out}, args...)
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return strings.Split(strings.TrimRight(string(body), "\n"), "\n")
}

func TestASucceedingSetupCommandRunsBeforeTheAgentInTheStartDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := filepath.Join(dir, "workspace")
	if err := os.Mkdir(start, 0o700); err != nil {
		t.Fatal(err)
	}
	setupLog, agentLog := filepath.Join(dir, "setup.log"), filepath.Join(dir, "agent.log")
	words := []string{"a b", "it's", "$HOME", "*", "--"}
	got := runStart(t, start, dir, "", "", nil,
		recorder(setupLog, "setup-stdout", words...),
		recorder(agentLog, "agent-stdout", "--mode", "rpc", "$PATH"))
	if got.exit != 0 {
		t.Fatalf("the wrapper exited %d:\n%s", got.exit, got.stderr)
	}
	want := append([]string{start}, "arg a b", "arg it's", "arg $HOME", "arg *", "arg --", "stdin ")
	if lines := readLines(t, setupLog); !slices.Equal(lines, want) {
		t.Errorf("the setup command recorded %q, want %q", lines, want)
	}
	if lines, want := readLines(t, agentLog), []string{start, "arg --mode", "arg rpc", "arg $PATH", "stdin frame"}; !slices.Equal(lines, want) {
		t.Errorf("the agent recorded %q, want %q", lines, want)
	}
	if got.stdout != "agent-stdout\n" {
		t.Errorf("the wrapper's stdout is %q, want the agent's alone", got.stdout)
	}
	if !strings.Contains(got.stderr, "setup-stdout") {
		t.Errorf("the setup command's stdout is not on stderr: %q", got.stderr)
	}
}

func TestAFailingSetupCommandNeverStartsTheAgent(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup  []string
		exit   int
		output string
	}{
		"a non-zero exit": {[]string{"/bin/sh", "-c", "echo boom >&2; exit 7"}, 7, "boom"},
		"no such command": {[]string{"/nonexistent/legion-setup"}, 127, "/nonexistent/legion-setup"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			agentLog := filepath.Join(dir, "agent.log")
			got := runStart(t, dir, dir, "", "", nil, tc.setup, recorder(agentLog, "agent-stdout"))
			if got.exit != tc.exit {
				t.Errorf("the wrapper exited %d, want %d:\n%s", got.exit, tc.exit, got.stderr)
			}
			if _, err := os.Stat(agentLog); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the agent ran (%v)", err)
			}
			if got.stdout != "" {
				t.Errorf("the wrapper wrote %q to stdout, the shim's frame stream", got.stdout)
			}
			line := fmt.Sprintf("legion setup: runtime.kubernetes.setup exited %d; not starting Oh My Pi", tc.exit)
			if !strings.Contains(got.stderr, tc.output) || !strings.Contains(got.stderr, line) {
				t.Errorf("stderr is %q, want the command's %q and %q", got.stderr, tc.output, line)
			}
		})
	}
}

func TestAnInstallRunsBeforeTheSetupCommandAndLeavesTheStartDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := filepath.Join(dir, "workspace")
	if err := os.Mkdir(start, 0o700); err != nil {
		t.Fatal(err)
	}
	order := filepath.Join(dir, "order")
	logLine := "echo \"$(basename \"$0\") $(pwd)\" >>" + shellQuote(order) + "\n"
	bunStub := "#!/bin/sh\n" + logLine + bunInstallFixture
	nodeStub := "#!/bin/sh\n" + logLine
	for name, body := range map[string]string{"bun": bunStub, "node": nodeStub} {
		if err := execfile.Write(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	record := func(what string) []string {
		return []string{"/bin/sh", "-c", `echo "$1 $(pwd)" >>"$0"`, order, what}
	}
	got := runStart(t, start, dir, filepath.Join(dir, "bun"), "", testPlugins(), record("setup"), record("agent"))
	if got.exit != 0 {
		t.Fatalf("the wrapper exited %d:\n%s", got.exit, got.stderr)
	}
	lines := readLines(t, order)
	if len(lines) != 4 {
		t.Fatalf("the run recorded %q, want bun, node, setup, agent", lines)
	}
	for i, want := range []string{"bun ", "node ", "setup " + start, "agent " + start} {
		if !strings.HasPrefix(lines[i], want) {
			t.Errorf("step %d is %q, want %q", i, lines[i], want)
		}
	}
	if strings.HasSuffix(lines[0], " "+start) || !strings.Contains(lines[0], "/legion-plugins/g3") {
		t.Errorf("bun ran in %q, want the generation directory", lines[0])
	}
}

func TestAFailingInstallNeverRunsTheSetupCommandOrTheAgent(t *testing.T) {
	t.Parallel()
	plugins := testPlugins()
	const failMsg = "legion plugins: installing @sjawhar/pi-legion and @sjawhar/pi-envoy failed"
	for name, tc := range map[string]struct {
		bun  string
		exit int
		ran  bool
	}{
		"an install that fails":    {"#!/bin/sh\necho 'bun: boom' >&2\nexit 1\n", 1, false},
		"an install that succeeds": {"#!/bin/sh\n" + bunInstallFixture + "exit 0\n", 0, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, body := range map[string]string{"bun": tc.bun, "node": "#!/bin/sh\nexit 0\n"} {
				if err := execfile.Write(filepath.Join(dir, file), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			setupLog, agentLog := filepath.Join(dir, "setup.log"), filepath.Join(dir, "agent.log")
			got := runStart(t, dir, dir, filepath.Join(dir, "bun"), "", plugins,
				recorder(setupLog, "setup-stdout"), recorder(agentLog, "agent-stdout"))
			if got.exit != tc.exit {
				t.Errorf("the wrapper exited %d, want %d:\n%s", got.exit, tc.exit, got.stderr)
			}
			for what, log := range map[string]string{"setup command": setupLog, "agent": agentLog} {
				_, err := os.Stat(log)
				switch {
				case tc.ran && err != nil:
					t.Errorf("the %s did not run (%v), so the absence the failing case asserts would prove nothing", what, err)
				case !tc.ran && !errors.Is(err, os.ErrNotExist):
					t.Errorf("the %s ran after a failed install (%v): the install's subshell exit did not end the wrapper", what, err)
				}
			}
			switch {
			case tc.ran:
				return
			case !strings.Contains(got.stderr, failMsg):
				t.Errorf("stderr is %q, want the install's own failure %q", got.stderr, failMsg)
			case got.stdout != "":
				t.Errorf("the wrapper wrote %q to stdout, the shim's frame stream", got.stdout)
			}
		})
	}
}

func TestAnInstallRemakesAPoisonedCacheAndSparesARealOne(t *testing.T) {
	t.Parallel()
	cached := map[string]string{"entry.txt": "cached bytes", "nested.json": "{\"v\":1}"}
	fill := func(t *testing.T, dir string) string {
		t.Helper()
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for name, body := range cached {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	for name, tc := range map[string]struct {
		prepare func(t *testing.T, cache string) string
		symlink bool
	}{
		"a regular file an interrupted flock left behind": {prepare: func(t *testing.T, cache string) string {
			if err := os.WriteFile(cache, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		}},
		"a cache already filled": {prepare: func(t *testing.T, cache string) string {
			return fill(t, cache)
		}},
		"a symlink to a filled cache": {prepare: func(t *testing.T, cache string) string {
			target := fill(t, cache+"-target")
			if err := os.Symlink(target, cache); err != nil {
				t.Fatal(err)
			}
			return target
		}, symlink: true},
		"no cache at all": {prepare: func(t *testing.T, cache string) string { return "" }},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for _, file := range []string{"bun", "node"} {
				body := "#!/bin/sh\n"
				if file == "bun" {
					body += bunInstallFixture
				}
				body += "exit 0\n"
				if err := execfile.Write(filepath.Join(dir, file), []byte(body), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			cache := filepath.Join(dir, "cache")
			kept := tc.prepare(t, cache)
			agentLog := filepath.Join(dir, "agent.log")
			got := runStart(t, dir, dir, filepath.Join(dir, "bun"), cache, testPlugins(),
				nil, recorder(agentLog, "agent-stdout"))
			if got.exit != 0 {
				t.Fatalf("the wrapper exited %d with %s at the cache path, so every installing launch of this issue stays dead until a person clears it:\n%s", got.exit, name, got.stderr)
			}
			if _, err := os.Stat(agentLog); err != nil {
				t.Errorf("Oh My Pi never started (%v), so this case says nothing about the install", err)
			}
			info, err := os.Lstat(cache)
			if err != nil {
				t.Fatalf("the cache path is gone after the install: %v", err)
			}
			switch {
			case tc.symlink && info.Mode()&os.ModeSymlink == 0:
				t.Errorf("the cache path is %s, want the symlink it was: the guard reaches past a cache it should leave alone", info.Mode().Type())
			case !tc.symlink && !info.IsDir():
				t.Errorf("the cache path is %s, want a directory: flock's lock inode is not a cache, and the next install dies on it", info.Mode().Type())
			}
			if kept == "" {
				return
			}
			for file, want := range cached {
				body, err := os.ReadFile(filepath.Join(kept, file))
				if err != nil {
					t.Errorf("the install took %s out of the cache (%v): every role of the pod pays a cold install for that", file, err)
					continue
				}
				if string(body) != want {
					t.Errorf("cached %s is %q, want the %q it held", file, body, want)
				}
			}
		})
	}
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }

func TestTheClaudeRuntimeDirectoryIsMadeExactlyPrivate(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700|os.ModeSetgid); err != nil {
		t.Fatalf("set the set-group-id bit that a Kubernetes volume with an fsGroup carries: %v", err)
	}
	if info, err := os.Stat(parent); err != nil {
		t.Fatal(err)
	} else if info.Mode()&os.ModeSetgid == 0 {
		t.Skipf("this filesystem drops the set-group-id bit on %s, so the test cannot pose the question", parent)
	}
	dir := filepath.Join(parent, "claude-run")
	for _, round := range []string{"made by these lines", "already there, group-readable"} {
		cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-c", "set -eu\n"+runtimeDirLines(dir))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: run the lines that make the mod socket's base: %v\n%s", round, err, out)
		}
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("%s: %v", round, err)
		}
		if mode := info.Mode(); mode.Perm() != 0o700 || mode&os.ModeSetgid != 0 {
			t.Errorf("%s: the mod socket's base %s is mode %v, want exactly 0700: the plugin refuses a base that is anyone else's or open to anyone else", round, dir, mode)
		}
		if err := os.Chmod(dir, 0o750|os.ModeSetgid); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTheKeptPodPluginCheckRefusesAManifestOfAnotherContract(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node in this environment: the install's contract check runs on it")
	}
	plugins := testPlugins()
	for name, tc := range map[string]struct {
		declared int
		refused  bool
	}{
		"the daemon's own contract":       {declared: plugins.Contract},
		"the contract below the daemon's": {declared: plugins.Contract - 1, refused: true},
		"the contract above the daemon's": {declared: plugins.Contract + 1, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			manifest := fmt.Sprintf(`{"name":"@sjawhar/pi-legion","version":%q,"legion":{"daemonApiVersion":%d}}`, plugins.PiLegion, tc.declared)
			bun := "#!/bin/sh\nmkdir -p node_modules/@sjawhar/pi-legion\nprintf '%s\\n' " + shellQuote(manifest) + " >node_modules/@sjawhar/pi-legion/package.json\n" + bunInstallFixture
			if err := execfile.Write(filepath.Join(dir, "bun"), []byte(bun), 0o700); err != nil {
				t.Fatal(err)
			}
			agentLog := filepath.Join(dir, "agent.log")

			got := runStart(t, dir, dir, filepath.Join(dir, "bun"), "", plugins, nil, recorder(agentLog, "agent-stdout"))

			_, err := os.Stat(agentLog)
			agentRan := err == nil
			if !tc.refused {
				if got.exit != 0 || !agentRan {
					t.Fatalf("over a manifest of the daemon's own contract %d the wrapper exited %d and the agent ran: %v, want 0 and the agent started:\n%s",
						tc.declared, got.exit, agentRan, got.stderr)
				}
				return
			}
			if got.exit != 1 {
				t.Errorf("over a manifest of contract %d the wrapper exited %d, want 1, the check's own exit:\n%s", tc.declared, got.exit, got.stderr)
			}
			if agentRan {
				t.Errorf("the agent started on a pi-legion of contract %d, where this daemon requires %d", tc.declared, plugins.Contract)
			}
			refusal := fmt.Sprintf("legion plugins: @sjawhar/pi-legion@%s declares daemon API contract %d; this daemon requires %d", plugins.PiLegion, tc.declared, plugins.Contract)
			if !strings.Contains(got.stderr, refusal) {
				t.Errorf("stderr is %q, want the check's refusal %q", got.stderr, refusal)
			}
			if got.stdout != "" {
				t.Errorf("the wrapper wrote %q to stdout, the shim's frame stream", got.stdout)
			}
		})
	}
}

func TestTheDispatchGuardRefusesANonExecutableForwarderOrAMissingBundle(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node in this environment: the install's contract check runs on it")
	}
	plugins := testPlugins()
	plugins.PiDispatch = "9.5.0"
	manifest := fmt.Sprintf(`{"name":"@sjawhar/pi-legion","version":%q,"legion":{"daemonApiVersion":%d}}`, plugins.PiLegion, plugins.Contract)
	const command = "mkdir -p node_modules/@sjawhar/pi-envoy node_modules/@sjawhar/pi-dispatch/bin node_modules/@sjawhar/pi-dispatch/dist\nprintf '#!/bin/sh\\n' >node_modules/@sjawhar/pi-dispatch/bin/dispatch\nchmod +x node_modules/@sjawhar/pi-dispatch/bin/dispatch\nprintf 'module.exports={}\\n' >node_modules/@sjawhar/pi-dispatch/dist/dispatch.js\n"
	const extensionManifest = `printf '%s\n' '{"name":"@sjawhar/pi-dispatch"}' >node_modules/@sjawhar/pi-dispatch/package.json
`
	for name, tc := range map[string]struct {
		extra   string
		refused bool
	}{
		"historical pair with pi-envoy/dist/dispatch.js": {
			extra:   bunInstallFixture,
			refused: true,
		},
		"valid trio with executable forwarder and its bundle": {
			extra: command + extensionManifest,
		},
		"command and bundle without an extension manifest": {
			extra:   command,
			refused: true,
		},
		"non-executable forwarder without pi-envoy bundle": {
			extra:   "mkdir -p node_modules/@sjawhar/pi-envoy node_modules/@sjawhar/pi-dispatch/bin node_modules/@sjawhar/pi-dispatch/dist\nprintf '#!/bin/sh\\n' >node_modules/@sjawhar/pi-dispatch/bin/dispatch\nprintf 'module.exports={}\\n' >node_modules/@sjawhar/pi-dispatch/dist/dispatch.js\n" + extensionManifest,
			refused: true,
		},
		"executable forwarder without its bundle": {
			extra:   "mkdir -p node_modules/@sjawhar/pi-envoy node_modules/@sjawhar/pi-dispatch/bin\nprintf '#!/bin/sh\\n' >node_modules/@sjawhar/pi-dispatch/bin/dispatch\nchmod +x node_modules/@sjawhar/pi-dispatch/bin/dispatch\n" + extensionManifest,
			refused: true,
		},
		"directory at bin/dispatch instead of a file": {
			extra:   "mkdir -p node_modules/@sjawhar/pi-envoy node_modules/@sjawhar/pi-dispatch/bin/dispatch node_modules/@sjawhar/pi-dispatch/dist\nprintf 'module.exports={}\\n' >node_modules/@sjawhar/pi-dispatch/dist/dispatch.js\n" + extensionManifest,
			refused: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			bun := "#!/bin/sh\nmkdir -p node_modules/@sjawhar/pi-legion\nprintf '%s\\n' " + shellQuote(manifest) + " >node_modules/@sjawhar/pi-legion/package.json\n" + tc.extra
			if err := execfile.Write(filepath.Join(dir, "bun"), []byte(bun), 0o700); err != nil {
				t.Fatal(err)
			}
			agentLog := filepath.Join(dir, "agent.log")
			got := runStart(t, dir, dir, filepath.Join(dir, "bun"), "", plugins, nil, recorder(agentLog, "agent-stdout"))
			_, err := os.Stat(agentLog)
			agentRan := err == nil
			if !tc.refused {
				if got.exit != 0 || !agentRan {
					t.Fatalf("over a valid dispatch layout the wrapper exited %d and the agent ran: %v, want 0 and the agent started:\n%s",
						got.exit, agentRan, got.stderr)
				}
				return
			}
			if got.exit != 78 || agentRan {
				t.Fatalf("invalid Dispatch layout (exit %d, agent ran %v), want exit 78 before the agent starts:\n%s",
					got.exit, agentRan, got.stderr)
			}
		})
	}
}

func TestTheUnconfiguredGuardAcceptsTheOldDispatchBundle(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("no node in this environment: the install's contract check runs on it")
	}
	plugins := testPlugins()
	manifest := fmt.Sprintf(`{"name":"@sjawhar/pi-legion","version":%q,"legion":{"daemonApiVersion":%d}}`, plugins.PiLegion, plugins.Contract)
	dir := t.TempDir()
	bun := "#!/bin/sh\nmkdir -p node_modules/@sjawhar/pi-legion\nprintf '%s\\n' " + shellQuote(manifest) + " >node_modules/@sjawhar/pi-legion/package.json\n" + bunInstallFixture
	if err := execfile.Write(filepath.Join(dir, "bun"), []byte(bun), 0o700); err != nil {
		t.Fatal(err)
	}
	agentLog := filepath.Join(dir, "agent.log")
	got := runStart(t, dir, dir, filepath.Join(dir, "bun"), "", plugins, nil, recorder(agentLog, "agent-stdout"))
	if _, err := os.Stat(agentLog); got.exit != 0 || err != nil {
		t.Fatalf("over an unconfigured pair with the old pi-envoy/dist/dispatch.js the wrapper exited %d (agent ran %v), want 0 and the agent started:\n%s",
			got.exit, err == nil, got.stderr)
	}
}

// The standard output of a run of the new way is the connection the launcher speaks ACP on, so
// nothing of the start script may write a byte there. This test runs the setup block and the exec
// with a stub program; TestEachInstallOfTheStartScriptWritesItsOutputToTheErrorOutput runs the
// install blocks.
func TestTheStartScriptLeavesStandardOutputToTheProgram(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	argv := StartArgv(home, 7, nil, "", []string{"/bin/sh", "-c", "echo the setup speaks; echo its error 1>&2"},
		[]string{"/bin/echo", "the program speaks"}, 1)
	if argv[0] != "/bin/sh" {
		t.Fatalf("the start argv is %q, want the start script", argv)
	}
	command := exec.Command(argv[0], argv[1:]...)
	var out, errOut bytes.Buffer
	command.Stdout, command.Stderr = &out, &errOut
	if err := command.Run(); err != nil {
		t.Fatalf("the start script: %v\nstandard error:\n%s", err, errOut.String())
	}
	if out.String() != "the program speaks\n" {
		t.Errorf("the standard output of the start script is %q, want the program's line alone", out.String())
	}
	if !strings.Contains(errOut.String(), "the setup speaks") || !strings.Contains(errOut.String(), "its error") {
		t.Errorf("the error output of the start script is %q, want both lines of the setup", errOut.String())
	}
}

func TestEachInstallOfTheStartScriptWritesItsOutputToTheErrorOutput(t *testing.T) {
	t.Parallel()
	t.Run("the plugins", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		for name, body := range map[string]string{
			"bun":  "#!/bin/sh\necho bun speaks\n" + bunInstallFixture,
			"node": "#!/bin/sh\necho node speaks\n",
		} {
			if err := execfile.Write(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		got := runStart(t, dir, dir, filepath.Join(dir, "bun"), "", testPlugins(), nil,
			recorder(filepath.Join(dir, "agent.log"), "agent-stdout"))
		if got.exit != 0 {
			t.Fatalf("the wrapper exited %d:\n%s", got.exit, got.stderr)
		}
		if got.stdout != "agent-stdout\n" {
			t.Errorf("the wrapper's stdout is %q, want the agent's alone", got.stdout)
		}
		for _, line := range []string{"bun speaks", "node speaks"} {
			if !strings.Contains(got.stderr, line) {
				t.Errorf("the install's %q is not on stderr: %q", line, got.stderr)
			}
		}
	})
	t.Run("Claude Code", func(t *testing.T) {
		t.Parallel()
		run := runClaudeStart(t, "x86_64", "echo npm speaks\n"+claudeCodeStub("linux-x64", pinnedClaudeCode(t))+"exit 0\n")
		if run.exit != 0 || !run.agentRan {
			t.Fatalf("the wrapper exited %d and the agent ran: %v, want the agent started:\n%s", run.exit, run.agentRan, run.stderr)
		}
		if run.stdout != "" {
			t.Errorf("the wrapper wrote %q to stdout, the shim's frame stream", run.stdout)
		}
		if !strings.Contains(run.stderr, "npm speaks") {
			t.Errorf("the install's %q is not on stderr: %q", "npm speaks", run.stderr)
		}
	})
}

func TestAnUnconfiguredInstallRequiresAnExecutableDispatch(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("the manifest check runs on node")
	}
	plugins := testPlugins()
	manifest := fmt.Sprintf(`{"name":"@sjawhar/pi-legion","version":%q,"legion":{"daemonApiVersion":%d}}`, plugins.PiLegion, plugins.Contract)
	for _, tc := range []struct{ name, files string }{
		{"forwarder without its sibling", ""},
		{"old bundle without a command", "mkdir -p node_modules/@sjawhar/pi-envoy/dist\n: >node_modules/@sjawhar/pi-envoy/dist/dispatch.js\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			bun := "#!/bin/sh\nmkdir -p node_modules/@sjawhar/pi-legion\nprintf '%s\\n' " + shellQuote(manifest) + " >node_modules/@sjawhar/pi-legion/package.json\n" + tc.files
			if err := execfile.Write(filepath.Join(dir, "bun"), []byte(bun), 0o700); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(dir, "agent.log")
			got := runStart(t, dir, dir, filepath.Join(dir, "bun"), "", plugins, nil, recorder(log, "agent-stdout"))
			if _, err := os.Stat(log); got.exit != 78 || !os.IsNotExist(err) || !strings.Contains(got.stderr, "dispatch") {
				t.Fatalf("unusable Dispatch installation: exit %d, agent log error %v, want exit 78 before launch", got.exit, err)
			}
		})
	}
}

func TestAFailedPluginInstallOmitsSourceAddresses(t *testing.T) {
	t.Parallel()
	for _, split := range []bool{false, true} {
		dir := t.TempDir()
		plugins := testPlugins()
		if split {
			plugins.PiDispatch = "https://packages.example.test/private-source/pi-dispatch.tgz"
		} else {
			plugins.PiEnvoy = "https://packages.example.test/private-source/pi-envoy.tgz"
		}
		bun := filepath.Join(dir, "bun")
		if err := execfile.Write(bun, []byte("#!/bin/sh\necho \"$@\" >&2\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		got := runStart(t, dir, dir, bun, "", plugins, nil, []string{"true"})
		if got.exit != 1 || !strings.Contains(got.stderr, "@sjawhar/pi-envoy") || strings.Contains(got.stderr, "@sjawhar/pi-dispatch") != split {
			t.Errorf("failed installation did not name the packages (split %t)", split)
		}
		if strings.Contains(got.stderr+got.stdout, "private-source") {
			t.Errorf("a failed installation printed a package source (split %t)", split)
		}
	}
}
