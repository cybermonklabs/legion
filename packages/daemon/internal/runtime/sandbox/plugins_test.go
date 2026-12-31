package sandbox

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const wantStartName = "legion-start"

func testPlugins() *runtime.PluginInstall {
	return &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
}

func TestAnInstallingLaunchWrapsTheAgentArgvInTheInstallScript(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	spec.Plugins = testPlugins()
	l, err := r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	start := launcherCommand(l, r)
	i := slices.Index(start.Argv, "--")
	if i < 0 {
		t.Fatalf("argv %q carries no -- separator", start.Argv)
	}
	agent := start.Argv[i+1:]
	if len(agent) < 5 || agent[0] != "/bin/sh" || agent[1] != "-c" || agent[3] != wantStartName || agent[4] != "0" {
		t.Fatalf("an installing launch's agent command is %q, want /bin/sh -c <script> %s 0 ...", agent, wantStartName)
	}
	script := agent[2]
	stateHome := rolestart.StateHome(claim.Agent(claim.RoleTester))
	genDir := rolestart.PluginGenDir(stateHome, spec.Generation)
	for _, want := range []string{
		spec.Plugins.PiLegion, spec.Plugins.PiEnvoy, genDir, "/g*",
		"--backend=copyfile", "exec \"$@\"", ") 1>&2", "set -eu",
		"cache=\"$BUN_INSTALL_CACHE_DIR\"", "mkdir -p -- \"$cache\"",
		fmt.Sprintf("/usr/bin/flock -w %d -- \"$cache\" /usr/local/bin/bun add", rolestart.InstallLockWait(opts.BootTimeout, opts.RegistrationIntervals)),
		"legion_install || legion_install",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("install script does not name %q:\n%s", want, script)
		}
	}
	rest := agent[5:]
	plain := l.agentArgv(r.agent)
	envoy, legion := pluginRoots(genDir)
	if !slices.Contains(rest, envoy) || !slices.Contains(rest, legion) {
		t.Fatalf("the wrapped agent argv %q names no installed root (%s, %s)", rest, envoy, legion)
	}
	if slices.Contains(rest, envoyPlugin) || slices.Contains(rest, legionPlugin) {
		t.Fatalf("the wrapped agent argv %q still names an image root", rest)
	}
	if !slices.Equal(rest, plain) {
		t.Fatalf("the wrapped agent argv %q, want the plain launch's own %q with the installed roots", rest, plain)
	}
	if !strings.Contains(script, "\"$@\"") {
		t.Fatal("the script never execs its positional parameters")
	}
}

func TestAPlainLaunchCarriesNoInstallWrapperAndTheImagesRoots(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	l, err := r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	start := launcherCommand(l, r)
	i := slices.Index(start.Argv, "--")
	agent := start.Argv[i+1:]
	if agent[0] == "/bin/sh" {
		t.Fatalf("a plain launch's argv %q carries an install wrapper", agent)
	}
	if !slices.Contains(agent, envoyPlugin) || !slices.Contains(agent, legionPlugin) {
		t.Fatalf("a plain launch's argv %q names no image root", agent)
	}
}

func TestAClaudeLaunchsStartScriptMakesItsConfigurationDirectory(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := claudeWorkerSpec(t)
	l := launchOf(t, r, spec)
	start := launcherCommand(l, r)
	agent := start.Argv[slices.Index(start.Argv, "--")+1:]
	if len(agent) < 5 || agent[0] != "/bin/sh" || agent[1] != "-c" || agent[3] != wantStartName || agent[4] != "0" {
		t.Fatalf("the agent command is %q, want /bin/sh -c <script> %s 0 <agent argv…>", agent, wantStartName)
	}
	if got, want := agent[5:], l.agentArgv(r.agent); !slices.Equal(got, want) {
		t.Errorf("the wrapped agent argv is %q, want the Claude command %q", got, want)
	}
	slot, _ := spec.Claim.Slot()
	if binary := rolestart.ClaudeCodeBinary(rolestart.StateHome(slot), spec.Generation); !slices.Contains(agent[5:], binary) {
		t.Errorf("the wrapped agent argv %q does not name the generation's Claude Code %s", agent[5:], binary)
	}
	script := agent[2]
	for _, want := range []string{
		"mkdir -p -- " + shellprefix.Literal(rolestart.ClaudeConfigDir(slot)),
		fmt.Sprintf(`/usr/bin/flock -w %d -- "$cache" /usr/local/bin/npm ci`, rolestart.InstallLockWait(opts.BootTimeout, opts.RegistrationIntervals)),
	} {
		if !strings.Contains(script, want) {
			t.Errorf("the Claude launch's start script does not carry %q:\n%s", want, script)
		}
	}
	omp := launcherCommand(launchOf(t, r, workerSpec(t)), r)
	if wrapped := omp.Argv[slices.Index(omp.Argv, "--")+1:]; wrapped[0] == "/bin/sh" {
		t.Errorf("an Oh My Pi launch of the same deployment is wrapped: %q", wrapped)
	}
}

func TestAnOhMyPiLaunchRendersNoClaudeCodeInstall(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Setup = testSetup
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := workerSpec(t)
	spec.Plugins = testPlugins()
	start := launcherCommand(launchOf(t, r, spec), r)
	agent := start.Argv[slices.Index(start.Argv, "--")+1:]
	if agent[0] != "/bin/sh" {
		t.Fatalf("the installing Oh My Pi launch is not wrapped: %q", agent)
	}
	nevers := []string{"legion-claude-code", "npm", "@anthropic-ai/claude-code-", "uname"}
	for _, source := range claudeCodePinSources(t) {
		nevers = append(nevers, filepath.Dir(source))
	}
	for _, never := range nevers {
		if strings.Contains(agent[2], never) {
			t.Errorf("an Oh My Pi launch's start script names %q:\n%s", never, agent[2])
		}
	}
}

func claudeCodePinSources(t *testing.T) []string {
	t.Helper()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	start := launcherCommand(launchOf(t, r, claudeWorkerSpec(t)), r)
	agent := start.Argv[slices.Index(start.Argv, "--")+1:]
	if len(agent) < 3 || agent[0] != "/bin/sh" || agent[1] != "-c" {
		t.Fatalf("a Claude launch's agent command is %q, want /bin/sh -c <script> ...", agent)
	}
	copied := regexp.MustCompile(`\{ cp -- ((?:'[^']*' )+)\. `).FindStringSubmatch(agent[2])
	if copied == nil {
		t.Fatalf("a Claude launch's start script copies no Claude Code pin into its install directory:\n%s", agent[2])
	}
	var sources []string
	for _, word := range regexp.MustCompile(`'([^']*)'`).FindAllStringSubmatch(copied[1], -1) {
		sources = append(sources, word[1])
	}
	return sources
}

type capturedStream struct {
	name string
	file *os.File
}

func newCapturedStream(t *testing.T, dir, name string) *capturedStream {
	t.Helper()
	file, err := os.CreateTemp(dir, name+"-*")
	if err != nil {
		t.Fatalf("create %s capture file: %v", name, err)
	}
	s := &capturedStream{name: name, file: file}
	t.Cleanup(func() {
		if s.file != nil {
			_ = s.file.Close()
		}
	})
	return s
}

func (s *capturedStream) closeAndRead(t *testing.T) string {
	t.Helper()
	path := s.file.Name()
	if err := s.file.Close(); err != nil {
		t.Fatalf("close %s capture file: %v", s.name, err)
	}
	s.file = nil
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s capture file: %v", s.name, err)
	}
	return string(body)
}

func runCapturedStreams(t *testing.T, cmd *exec.Cmd) (stdout, stderr string, err error) {
	t.Helper()
	dir := t.TempDir()
	outFile := newCapturedStream(t, dir, "stdout")
	errFile := newCapturedStream(t, dir, "stderr")
	cmd.Stdout, cmd.Stderr = outFile.file, errFile.file
	err = cmd.Run()
	return outFile.closeAndRead(t), errFile.closeAndRead(t), err
}

func TestCapturedStreamsDoNotDependOnAPipeCopyThatWaitDelayCanCut(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no /bin/sh in this environment")
	}
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("no cat in this environment")
	}
	holdRead, holdWrite, err := os.Pipe()
	if err != nil {
		t.Fatalf("create grandchild hold pipe: %v", err)
	}
	doneRead, doneWrite, err := os.Pipe()
	if err != nil {
		_ = holdRead.Close()
		_ = holdWrite.Close()
		t.Fatalf("create grandchild exit pipe: %v", err)
	}
	var cmd *exec.Cmd
	t.Cleanup(func() {
		_ = doneWrite.Close()
		_ = holdWrite.Close()
		awaitExit := func() error {
			ctx, cancel := testwait.TeardownContext(t)
			defer cancel()
			deadline, _ := ctx.Deadline()
			if err := doneRead.SetReadDeadline(deadline); err != nil {
				return err
			}
			_, err := io.Copy(io.Discard, doneRead)
			return err
		}
		if err := awaitExit(); err != nil {
			t.Errorf("wait for the grandchild to exit once its hold pipe closed: %v", err)
			if cmd.Process != nil {
				if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
					t.Errorf("kill the grandchild's process group: %v", err)
				}
				if err := awaitExit(); err != nil {
					t.Errorf("wait for the grandchild to exit once killed: %v", err)
				}
			}
		}
		_ = doneRead.Close()
		_ = holdRead.Close()
	})
	cmd = exec.CommandContext(testwait.Context(t), "/bin/sh", "-c",
		"cat <&3 &\necho 'captured stdout'\necho 'captured stderr' >&2\n")
	cmd.ExtraFiles = []*os.File{holdRead, doneWrite}
	cmd.WaitDelay = 50 * time.Millisecond
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, stderr, err := runCapturedStreams(t, cmd)
	if err != nil {
		t.Fatalf("runCapturedStreams returned %v, want nil (WaitDelay must not cut output capture)", err)
	}
	if stdout != "captured stdout\n" {
		t.Errorf("stdout is %q, want %q", stdout, "captured stdout\n")
	}
	if stderr != "captured stderr\n" {
		t.Errorf("stderr is %q, want %q", stderr, "captured stderr\n")
	}
}

var testSetup = []string{"/bin/sh", "-c", "omp plugin marketplace add acme/agent-skills"}

func TestASetupCommandWrapsEveryStartOfEveryRole(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	opts.Setup = testSetup
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	resume := workerSpec(t)
	resume.Generation, resume.BootToken, resume.ResumeSessionFile = 2, "boot-g2", resumeSession
	for name, spec := range map[string]runtime.SpawnSpec{"a fresh role": workerSpec(t), "a resumed role": resume, "the controller": controllerSpec(t)} {
		t.Run(name, func(t *testing.T) {
			l, err := r.prepare(spec)
			if err != nil {
				t.Fatal(err)
			}
			start := launcherCommand(l, r)
			agent := start.Argv[slices.Index(start.Argv, "--")+1:]
			if len(agent) < 5 || agent[0] != "/bin/sh" || agent[1] != "-c" || agent[3] != wantStartName || agent[4] != "3" {
				t.Fatalf("the agent command is %q, want /bin/sh -c <script> %s 3 <setup…> <agent…>", agent, wantStartName)
			}
			if got := agent[5:8]; !slices.Equal(got, testSetup) {
				t.Errorf("the setup words are %q, want %q", got, testSetup)
			}
			if got, want := agent[8:], l.agentArgv(r.agent); !slices.Equal(got, want) {
				t.Errorf("the wrapped agent argv is %q, want the plain launch's %q", got, want)
			}
			if script := agent[2]; strings.Contains(script, "acme/agent-skills") || strings.Contains(script, "bun add") {
				t.Errorf("the script quotes the setup command or installs plugins it was not asked to:\n%s", script)
			}
		})
	}
}

type startRun struct {
	exit           int
	stdout, stderr string
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'" }
