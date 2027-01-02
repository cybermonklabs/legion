package sandbox

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const wantStartName = "legion-start"

func TestAPlainLaunchCarriesNoInstallWrapper(t *testing.T) {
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
