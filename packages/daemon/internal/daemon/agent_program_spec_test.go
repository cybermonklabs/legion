package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheSettingPutsTheProgramOfTheNewWayInTheSpecOfAWorkerItNames(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commandComposer, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		role    claim.Role
		backend runtime.Backend
		named   bool
		want    string
	}{
		{name: "the implementer the setting names", role: claim.RoleImplementer, backend: runtime.BackendClaude, named: true,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the planner the setting names", role: claim.RolePlanner, backend: runtime.BackendClaude, named: true,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the tester the setting names", role: claim.RoleTester, backend: runtime.BackendClaude, named: true,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the reviewer the setting names", role: claim.RoleReviewer, backend: runtime.BackendClaude, named: true,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the merger the setting names", role: claim.RoleMerger, backend: runtime.BackendClaude, named: true,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the implementer the setting names, on Oh My Pi", role: claim.RoleImplementer, backend: runtime.BackendOmp, named: true,
			want: shimwire.AgentProgramOhMyPi},
		{name: "control: a role the setting does not name", role: claim.RoleReviewer, backend: runtime.BackendClaude},
		{name: "control: the setting is empty", role: claim.RoleImplementer, backend: runtime.BackendClaude},
		{name: "control: the setting is empty, on Oh My Pi", role: claim.RoleImplementer, backend: runtime.BackendOmp},
		{name: "control: a named role on Codex, which the launcher does not run", role: claim.RoleImplementer, backend: runtime.BackendCodex, named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
				commandPrompts: commandComposer, modelKeyCommand: "cat /etc/model-key",
				backendFor: func(claim.Role) runtime.Backend { return tc.backend }}
			if tc.named {
				s.agentRole = func(role claim.Role) bool { return role == tc.role }
			}
			token, err := claim.NewToken("s1", "S1-2", tc.role)
			if err != nil {
				t.Fatal(err)
			}
			spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: tc.role})
			if err != nil {
				t.Fatalf("the spawn spec of the %s: %v", tc.role, err)
			}
			if spec.AgentProgram != tc.want {
				t.Errorf("the %s's spec names the agent program %q, want %q", tc.role, spec.AgentProgram, tc.want)
			}
			if _, given := spec.Secrets[runtime.ClaudeModelKeyCommandSecret]; given != (tc.backend == runtime.BackendClaude) {
				t.Errorf("the %s on %s is given the model key command: %t", tc.role, tc.backend, given)
			}
			text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: spec.Prompt.RolePromptPaths})
			if err != nil {
				t.Fatal(err)
			}
			if commanded := strings.Contains(text, "run `dispatch task start` before you act"); commanded != (tc.want != "") {
				t.Errorf("the start's role text tells it to get its task by command %t, want %t", commanded, tc.want != "")
			}
			if tc.want != "" && (strings.Contains(text, "mcp__legion__legion") || strings.Contains(text, "call `read_record` before you act")) {
				t.Error("the command agent's start still carries the old task-delivery instructions")
			}
		})
	}
}

// The controller takes no agent program on Claude Code, which does not run it (runtime.Backends), even where the
// setting names every role.
//
// Control (run first): agentPrograms that gives the controller the program of any backend fails the case.
func TestTheControllerTakesNoProgramOnClaudeCode(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
		agentRole:  func(claim.Role) bool { return true },
		backendFor: func(claim.Role) runtime.Backend { return runtime.BackendClaude }}
	spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: claim.ControllerToken("s1"), Role: claim.RoleController})
	if err != nil {
		t.Fatalf("the controller's spawn spec: %v", err)
	}
	if spec.AgentProgram != "" {
		t.Errorf("the controller's spec names the agent program %q, want none: Claude Code does not run it", spec.AgentProgram)
	}
}

// Where acp_roles names the controller, which runs on Oh My Pi, its spec names Oh My Pi's program, and its prompt is
// the controller's own, since its program reads no task: its keeper gives it its start message over Envoy. Where the
// setting does not name it, it keeps its start.
//
// Controls (run first): agentPrograms that gives the controller no program, and a start that takes no way for the
// controller, each fail the case.
func TestTheControllerTakesOhMyPisProgramWhereTheSettingNamesIt(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, named := range []bool{true, false} {
		s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
			agentRole:  func(role claim.Role) bool { return named && role == claim.RoleController },
			backendFor: func(claim.Role) runtime.Backend { return runtime.BackendOmp }}
		spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: claim.ControllerToken("s1"), Role: claim.RoleController})
		if err != nil {
			t.Fatalf("the controller's spawn spec (named %t): %v", named, err)
		}
		want := ""
		if named {
			want = shimwire.AgentProgramOhMyPi
		}
		if spec.AgentProgram != want || runtime.Of(spec.Backend) != runtime.BackendOmp {
			t.Errorf("named %t: the controller's spec names the program %q on %s, want %q on Oh My Pi", named, spec.AgentProgram, spec.Backend, want)
		}
		controllerPaths, err := ControllerPromptPaths(composer, true, prompts.Overlay)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(spec.Prompt.RolePromptPaths, controllerPaths) {
			t.Errorf("named %t: the controller's role prompts are %q, want its own %q", named, spec.Prompt.RolePromptPaths, controllerPaths)
		}
	}
}
