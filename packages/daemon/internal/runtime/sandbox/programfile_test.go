package sandbox

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func helperSpec(t *testing.T, role claim.Role) runtime.SpawnSpec {
	t.Helper()
	spec := codexAgentSpec(t, role)
	spec.Backend, spec.AgentProgram, spec.Model = "helper", shimwire.AgentProgramFromFile, "large"
	spec.ProgramFile = &runtime.ProgramFile{
		Command: []string{"/usr/local/bin/helper", "acp"},
		Launch:  shimwire.LauncherProgramFile{Environment: map[string]string{"HELPER_ROOT": "$XDG_STATE_HOME/helper"}, RoleText: "HELPER_ROLE", Skills: "$HELPER_ROOT/skills"},
	}
	return spec
}

func TestEachRoleRunsTheProgramOfAFileInAPod(t *testing.T) {
	t.Parallel()
	opts := goldenOptions()
	codexByLauncher(&opts)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range claim.RolesByCommand {
		spec := helperSpec(t, role)
		spec.ResumeSession = "20270102_7"
		if err := runtime.ValidateSpawnSpec(spec, runtimeOwned); err != nil {
			t.Fatalf("the spec of the %s: %v", role, err)
		}
		l := launchOf(t, r, spec)
		l.envoyProgram = true
		start := launcherCommand(l, r)
		if err := start.Validate(); err != nil {
			t.Fatalf("the order of the %s: %v", role, err)
		}
		order := start.Agent
		if order.Program != shimwire.AgentProgramFromFile || order.Role != string(role) || order.Model != "large" ||
			order.RoleTextFile != systemPromptPath(spec.Generation) || order.Conversation != "20270102_7" || order.Executable != "" || len(order.PluginDirs) != 0 {
			t.Errorf("the order of the %s is %+v", role, order)
		}
		if order.File == nil || order.File.RoleText != "HELPER_ROLE" || order.File.Skills != "$HELPER_ROOT/skills" || order.File.Environment["HELPER_ROOT"] != "$XDG_STATE_HOME/helper" {
			t.Errorf("the order of the %s says %+v of the file of its program", role, order.File)
		}
		if got := start.Argv[len(start.Argv)-2:]; !slices.Equal(got, spec.ProgramFile.Command) {
			t.Errorf("the %s runs %q, want the command of the file at its end", role, start.Argv)
		}
		if len(order.Beside) != 1 || order.Beside[0][0] != launcher.EnvoyProgram {
			t.Errorf("beside the %s run %q, want Envoy's program: nothing else brings it its messages", role, order.Beside)
		}
		if env := startEnv(start); env[runtime.ClaudeModelKeyCommandFileVariable] == "" || start.Files[runtime.ClaudeModelKeyCommandSecret] == "" {
			t.Errorf("the %s does not learn how to get the key of its model", role)
		}
	}
}

func TestAProgramOfAFileStartsOnlyWhereEnvoysProgramBringsItsMessages(t *testing.T) {
	t.Parallel()
	for name, able := range map[string]bool{"a launcher that runs Envoy's program": true, "a launcher that does not": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, func(g *rig, opts *Options) {
				g.agentPrograms, g.envoyProgram = []string{shimwire.AgentProgramFromFile}, able
				codexByLauncher(opts)
			})
			g.r.launchers.AgentRuns = orderedTaskAgentRuns{}
			spec := helperSpec(t, claim.RolePlanner)
			g.launcher(spec.Claim)
			_, err := g.r.Spawn(g.ctx, spec)
			if able {
				if starts := startsSent(g, spec.Claim, 0); err != nil || len(starts) != 1 || starts[0].Agent == nil {
					t.Fatalf("the spawn sent %#v and ended with %v, want one order of the program", starts, err)
				}
				return
			}
			if !errors.Is(err, errNoEnvoyProgram) || !strings.Contains(err.Error(), "helper") {
				t.Fatalf("the spawn = %v, want %v with the name of the program", err, errNoEnvoyProgram)
			}
			if commands := commandsOf(g.sent(spec.Claim)); commands != "" {
				t.Errorf("a refused start sent commands %q", commands)
			}
		})
	}
}
