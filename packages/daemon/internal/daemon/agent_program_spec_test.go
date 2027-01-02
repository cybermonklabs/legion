package daemon

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheBackendOfARolePutsItsProgramInTheSpecOfItsWorker(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		role    claim.Role
		backend runtime.Backend
		want    string
	}{
		{name: "the implementer", role: claim.RoleImplementer, backend: runtime.BackendClaude,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the planner", role: claim.RolePlanner, backend: runtime.BackendClaude,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the tester", role: claim.RoleTester, backend: runtime.BackendClaude,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the reviewer", role: claim.RoleReviewer, backend: runtime.BackendClaude,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the merger", role: claim.RoleMerger, backend: runtime.BackendClaude,
			want: shimwire.AgentProgramClaudeCode},
		{name: "the implementer, on Oh My Pi", role: claim.RoleImplementer, backend: runtime.BackendOmp,
			want: shimwire.AgentProgramOhMyPi},
		{name: "the implementer, on Codex", role: claim.RoleImplementer, backend: runtime.BackendCodex,
			want: shimwire.AgentProgramCodex},
		{name: "the reviewer, on Codex", role: claim.RoleReviewer, backend: runtime.BackendCodex,
			want: shimwire.AgentProgramCodex},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
				modelKeyCommand: "cat /etc/model-key",
				backendFor:      func(claim.Role) runtime.Backend { return tc.backend }}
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
			takesKey := tc.backend == runtime.BackendClaude || tc.want == shimwire.AgentProgramCodex
			if _, given := spec.Secrets[runtime.ClaudeModelKeyCommandSecret]; given != takesKey {
				t.Errorf("the %s on %s is given the model key command: %t", tc.role, tc.backend, given)
			}
			text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: spec.Prompt.RolePromptPaths})
			if err != nil {
				t.Fatal(err)
			}
			if commanded := strings.Contains(text, "run `dispatch task start` before you act"); !commanded {
				t.Error("the start's role text does not tell it to get its task by command")
			}
			if strings.Contains(text, "`legion` tool") || strings.Contains(text, "mcp__legion__legion") || strings.Contains(text, "call `read_record` before you act") {
				t.Error("the start's role text names a tool that the agent does not have")
			}
		})
	}
}

func TestTheControllerTakesTheProgramOfItsBackend(t *testing.T) {
	t.Parallel()
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		backend runtime.Backend
		want    string
	}{
		{"on Claude Code", runtime.BackendClaude, shimwire.AgentProgramClaudeCode},
		{"on Oh My Pi", runtime.BackendOmp, shimwire.AgentProgramOhMyPi},
	} {
		s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners,
			backendFor: func(claim.Role) runtime.Backend { return tc.backend }}
		spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: claim.ControllerToken("s1"), Role: claim.RoleController})
		if err != nil {
			t.Fatalf("the spawn spec of a controller %s: %v", tc.name, err)
		}
		if spec.AgentProgram != tc.want {
			t.Errorf("the spec of a controller %s names the program %q, want %q", tc.name, spec.AgentProgram, tc.want)
		}
		text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: spec.Prompt.RolePromptPaths})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "`legion controller state`") || strings.Contains(text, "`read_state`") {
			t.Errorf("the text of a controller %s does not name `legion controller state` alone as the way to read the state", tc.name)
		}
	}
}
