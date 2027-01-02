package sandbox

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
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
	stateHome := launcher.RoleStateHome(string(claim.RoleTester))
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
	if binary := rolestart.ClaudeCodeBinary(launcher.RoleStateHome(string(slot)), spec.Generation); !slices.Contains(agent[5:], binary) {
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

func TestOhMyPiOverACPStartsWithTheDispatchPluginFromTheImage(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	l := launchOf(t, r, ohMyPiAgentSpec(t))
	l.piDispatch = true
	start := launcherCommand(l, r)
	if err := start.Validate(); err != nil {
		t.Fatal(err)
	}
	want := append(slices.Clone(r.agent), "acp", "--extension", envoyPlugin, "--extension", legionPlugin,
		"--extension", "/opt/legion/pi-dispatch")
	if len(start.Argv) < len(want) || !slices.Equal(start.Argv[len(start.Argv)-len(want):], want) {
		t.Fatalf("want Oh My Pi over ACP with Dispatch last, got %q", start.Argv)
	}
}

func TestAPodLoadsPiDispatchOnlyWhereItsLaunchCarriesOne(t *testing.T) {
	t.Parallel()
	withDispatch := testPlugins()
	withDispatch.PiDispatch = "9.5.0"
	for _, tc := range []struct {
		name         string
		plugins      *runtime.PluginInstall
		imageCarries bool
		installed    bool
	}{
		{name: "a launcher that reports no pi-dispatch"},
		{name: "a launcher that reports pi-dispatch", imageCarries: true},
		{name: "an installed pair that names no pi-dispatch", plugins: testPlugins(), imageCarries: true},
		{name: "an install that names pi-dispatch", plugins: withDispatch, installed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := configure(goldenOptions())
			if err != nil {
				t.Fatal(err)
			}
			spec := workerSpec(t)
			spec.Plugins = tc.plugins
			l, err := r.prepare(spec)
			if err != nil {
				t.Fatal(err)
			}
			l.piDispatch = tc.imageCarries
			argv := launcherCommand(l, r).Argv
			var extensions, dispatch []string
			for i := 0; i+1 < len(argv); i++ {
				if argv[i] == "--extension" {
					extensions = append(extensions, argv[i+1])
					if strings.HasSuffix(argv[i+1], "/pi-dispatch") {
						dispatch = append(dispatch, argv[i+1])
					}
				}
			}
			want := []string(nil)
			switch {
			case tc.installed:
				want = []string{"/legion/scratch/state/tester/legion-plugins/g1/node_modules/@sjawhar/pi-dispatch"}
			case tc.plugins == nil && tc.imageCarries:
				want = []string{"/opt/legion/pi-dispatch"}
			}
			if !slices.Equal(dispatch, want) {
				t.Fatalf("pi-dispatch extensions %q, want %q (every extension: %q)", dispatch, want, extensions)
			}
			if want != nil && extensions[len(extensions)-1] != want[0] {
				t.Fatalf("extensions %q, want pi-dispatch after pi-envoy and pi-legion", extensions)
			}
			dispatchSpec := "@sjawhar/pi-dispatch@9.5.0"
			if got := strings.Contains(strings.Join(argv, " "), dispatchSpec); got != tc.installed {
				t.Fatalf("the start names %s: %v, want %v", dispatchSpec, got, tc.installed)
			}
		})
	}
}

func TestARetainedPodUsesTheDispatchPluginItsLauncherAdvertises(t *testing.T) {
	t.Parallel()
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprintf("installed-%t", installed), func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			g.piDispatch = installed
			loc := g.spawn(workerSpec(t))
			r := restartedOver(t, g, loc, func(*Options) {})
			kept := resumeTester(t, g, r, loc)
			if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatal("the restart replaced the original pod")
			}
			start := startSent(t, g, 2)
			if got := slices.Contains(start.Argv, "/opt/legion/pi-dispatch"); got != installed {
				t.Fatalf("the retained pod's second start included Dispatch = %t, want %t", got, installed)
			}
		})
	}
}
