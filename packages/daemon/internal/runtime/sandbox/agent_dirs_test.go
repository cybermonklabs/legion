package sandbox

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/rolestart"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
)

func reroledSpec(t *testing.T) runtime.SpawnSpec {
	return testSpec(t, implementerToken, claim.RoleTester, testTree)
}

func TestAClaudeAgentOnItsSecondRoleResumesItsTranscript(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	spec := reroledSpec(t)
	spec.Backend = runtime.BackendClaude
	transcript := claudeTranscript(claim.RoleImplementer)
	spec.Generation, spec.BootToken, spec.ResumeSessionID = 2, "boot-implementer-g2", claudeTranscriptID
	// The file is named for another conversation: the recorded session alone says which one goes on.
	spec.ResumeSessionFile = filepath.Join(filepath.Dir(transcript), "0b1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f.jsonl")
	l, err := r.prepare(spec)
	if err != nil {
		t.Fatalf("prepare the tester generation of %s resuming %s: %v", implementerToken, spec.ResumeSessionFile, err)
	}
	argv := l.agentArgv(r.agent)
	if want := []string{"--resume", claudeTranscriptID, "--append-system-prompt-file", systemPromptPath(spec.Generation)}; !slices.Equal(argv[max(len(argv)-4, 0):], want) {
		t.Errorf("the agent command ends %q, want %q", argv[max(len(argv)-4, 0):], want)
	}
	home := scratchRoot + "/state/implementer"
	if claude := rolestart.ClaudeCodeBinary(home, spec.Generation); !slices.Contains(argv, claude) {
		t.Errorf("the agent command %q does not run the Claude Code installed under its agent's state home, %s", argv, claude)
	}
	start := launcherCommand(l, r)
	if start.ResumeFile != transcript {
		t.Errorf("the start frame resumes %q, want %s", start.ResumeFile, transcript)
	}
	env := startEnv(start)
	for name, want := range map[string]string{"CLAUDE_CONFIG_DIR": home + "/claude", "XDG_STATE_HOME": home} {
		if env[name] != want {
			t.Errorf("the tester generation of %s is told %s=%q, want %q", implementerToken, name, env[name], want)
		}
	}
}

func TestTwoClaimsOfOneRoleKeepTwoStateHomes(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	plugins := testPlugins()
	for _, tc := range []struct {
		spec runtime.SpawnSpec
		home string
	}{
		{reroledSpec(t), scratchRoot + "/state/implementer"},
		{workerSpec(t), scratchRoot + "/state/tester"},
	} {
		tc.spec.Plugins = plugins
		l := launchOf(t, r, tc.spec)
		start := launcherCommand(l, r)
		if got := startEnv(start)["XDG_STATE_HOME"]; got != tc.home {
			t.Errorf("%s on the role %s is told XDG_STATE_HOME=%q, want %q", tc.spec.Claim, tc.spec.Role, got, tc.home)
		}
		genDir := rolestart.PluginGenDir(tc.home, tc.spec.Generation)
		if !slices.ContainsFunc(start.Argv, func(arg string) bool {
			return strings.Contains(arg, "mkdir -p -- "+shellprefix.Literal(genDir))
		}) {
			t.Errorf("%s's start wrapper does not install plugins at %s", tc.spec.Claim, genDir)
		}
		argv := l.agentArgv(r.agent)
		at := slices.Index(argv, "--extension")
		if at < 0 || at+1 == len(argv) {
			t.Fatalf("%s's agent command %q names no extension", tc.spec.Claim, argv)
		}
		if extension := argv[at+1]; !strings.HasPrefix(extension, tc.home+"/") {
			t.Errorf("%s's extension %s is not under its state home %s", tc.spec.Claim, extension, tc.home)
		}
	}
}

func TestAMovedAddressIsObservedOnAReroledClaimsGeneration(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester := workerSpec(t)
	tester.Generation, tester.BootToken = 2, "boot-tester-g2"
	g.spawn(tester)
	reroled := reroledSpec(t)
	reroled.Generation, reroled.BootToken = 4, "boot-implementer-g4"
	loc := g.spawn(reroled)

	s := g.sandbox(SandboxName(implementerToken))
	if s == nil {
		t.Fatalf("no Sandbox %s", SandboxName(implementerToken))
	}
	generationOf := func(slot claim.Role) uint64 {
		t.Helper()
		raw, ok := s.Annotations[addressesAnnotation(slot)]
		if !ok {
			t.Fatalf("the slot %s holds no address record", slot)
		}
		var record addressRecord
		if err := json.Unmarshal([]byte(raw), &record); err != nil {
			t.Fatalf("read the slot %s's address record %q: %v", slot, raw, err)
		}
		return record.Generation
	}
	if got := generationOf(claim.RoleImplementer); got != 4 {
		t.Errorf("the slot implementer records generation %d, want the re-roled claim's generation 4", got)
	}
	if got := generationOf(claim.RoleTester); got != 2 {
		t.Errorf("the slot tester records generation %d, want its own claim's generation 2", got)
	}

	restarted := secondRuntime(t, g, func(o *Options) { o.DaemonURL = movedDaemonURL })
	r2 := restarted()
	g.connectRunning(implementerToken, loc.Sandbox.Generation)
	g.eventually("the re-roled claim's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(implementerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	obs := readopt(t, g.ctx, r2, loc)[0]
	if obs.Kind != runtime.StaleAddress {
		t.Fatalf("%s, want StaleAddress: %s", obs.Kind, obs.Detail)
	}
	if want := (movedAddress{"LEGION_DAEMON_URL", testOptions().DaemonURL, movedDaemonURL}).String(); !strings.Contains(obs.Detail, want) {
		t.Errorf("detail %q lacks %q", obs.Detail, want)
	}
}

// TestAClaudeRoleGetsItsOwnRuntimeDirectoryOffTheIssueVolume holds where a Claude Code role's mod
// socket goes. Claude Code 2.1.339 and later refuse a mod socket whose link count is not 1, and
// gVisor's 9p, the file system of the issue volume, reports two links for every socket: a role
// whose socket goes there loses its live view and btw (packages/claude-envoy/ARCHITECTURE.md).
func TestAClaudeRoleGetsItsOwnRuntimeDirectoryOffTheIssueVolume(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	const want = "/var/run/legion/state/claude-run"
	start := launcherCommand(launchOf(t, r, claudeWorkerSpec(t)), r)
	if got := startEnv(start)["XDG_RUNTIME_DIR"]; got != want {
		t.Errorf("a Claude role is told XDG_RUNTIME_DIR=%q, want %q", got, want)
	}
	if want == TreeRoot || strings.HasPrefix(want, TreeRoot+"/") {
		t.Errorf("XDG_RUNTIME_DIR %s is on the issue volume %s, whose 9p gives every socket two links", want, TreeRoot)
	}
	if socket := want + "/claude-envoy/ce-0123456789abcdef.sock"; len(socket) > 100 {
		t.Errorf("the mod socket %s is %d bytes, over the plugin's bound of 100", socket, len(socket))
	}
	const ran = "exec \"$@\""
	made := "mkdir -p -m 700 -- " + shellprefix.Literal(want)
	at := slices.IndexFunc(start.Argv, func(arg string) bool { return strings.Contains(arg, ran) })
	if at < 0 {
		t.Fatalf("the Claude role's start command %q runs no start wrapper", start.Argv)
	}
	script := start.Argv[at]
	if from, until := strings.Index(script, made), strings.Index(script, ran); from < 0 || from > until {
		t.Errorf("the Claude role's start wrapper does not make %s with mode 0700 before it starts the agent:\n%s", want, script)
	}
	if chmod := "chmod 00700 -- " + shellprefix.Literal(want); !strings.Contains(script, chmod) {
		t.Errorf("the Claude role's start wrapper does not set the mode of %s in five digits, so a set-group-id bit from the volume would stay:\n%s", want, script)
	}
	omp := launcherCommand(launchOf(t, r, workerSpec(t)), r)
	if got := startEnv(omp)["XDG_RUNTIME_DIR"]; got != "" {
		t.Errorf("an Oh My Pi role is told XDG_RUNTIME_DIR=%q, want nothing: the directory is the Claude Code role's own", got)
	}
	if slices.ContainsFunc(omp.Argv, func(arg string) bool { return strings.Contains(arg, want) }) {
		t.Errorf("an Oh My Pi role's start command %q names the Claude role's runtime directory %s", omp.Argv, want)
	}
}
