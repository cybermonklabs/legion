package daemon

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
		{name: "the implementer the setting names, on Codex", role: claim.RoleImplementer, backend: runtime.BackendCodex, named: true,
			want: shimwire.AgentProgramCodex},
		{name: "the reviewer the setting names, on Codex", role: claim.RoleReviewer, backend: runtime.BackendCodex, named: true,
			want: shimwire.AgentProgramCodex},
		{name: "control: the setting is empty, on Codex", role: claim.RoleImplementer, backend: runtime.BackendCodex},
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
			takesKey := tc.backend == runtime.BackendClaude || tc.want == shimwire.AgentProgramCodex
			if _, given := spec.Secrets[runtime.ClaudeModelKeyCommandSecret]; given != takesKey {
				t.Errorf("the %s on %s is given the model key command: %t", tc.role, tc.backend, given)
			}
			text, err := runtime.ComposePrompt(runtime.PromptParts{RolePromptPaths: spec.Prompt.RolePromptPaths})
			if err != nil {
				t.Fatal(err)
			}
			if commanded := strings.Contains(text, "run `dispatch task start` before you act"); commanded != (tc.want != "") {
				t.Errorf("the start's role text tells it to get its task by command %t, want %t", commanded, tc.want != "")
			}
			if tc.want != "" && (strings.Contains(text, "`legion` tool") || strings.Contains(text, "mcp__legion__legion") || strings.Contains(text, "call `read_record` before you act")) {
				t.Error("the command agent's start still carries the old task-delivery instructions")
			}
		})
	}
}

func TestTheSpecOfAProgramOfAFileCarriesItsFile(t *testing.T) {
	t.Parallel()
	commanded, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	file := runtime.ProgramFile{Command: []string{"/usr/local/bin/helper", "acp"}, Launch: shimwire.LauncherProgramFile{RoleText: "HELPER_ROLE", Skills: "/skills"}}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
		s := specs{stateDir: t.TempDir(), project: "s1", commandPrompts: commanded, appOwners: noAppOwners, modelKeyCommand: "cat /etc/model-key",
			agentRole:    func(claim.Role) bool { return true },
			backendFor:   func(claim.Role) runtime.Backend { return "helper" },
			programFiles: map[runtime.Backend]config.AgentProgram{"helper": {ProgramFile: file}}}
		token, err := claim.NewToken("s1", "S1-2", role)
		if err != nil {
			t.Fatal(err)
		}
		spec, err := s.SpawnSpec(context.Background(), supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-2", Role: role})
		if err != nil {
			t.Fatalf("the spawn spec of the %s: %v", role, err)
		}
		if spec.AgentProgram != shimwire.AgentProgramFromFile || spec.ProgramFile == nil || !reflect.DeepEqual(*spec.ProgramFile, file) {
			t.Errorf("the spec of the %s names the program %q with the file %+v, want %q with %+v", role, spec.AgentProgram, spec.ProgramFile, shimwire.AgentProgramFromFile, file)
		}
		if spec.Secrets[runtime.ClaudeModelKeyCommandSecret] != "cat /etc/model-key" {
			t.Errorf("the spec of the %s has no command for the key of its model", role)
		}
	}
}

func TestAProgramOfAFileSetsNoVariableOfThePod(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		launch shimwire.LauncherProgramFile
		want   string
	}{
		"in its environment":                        {shimwire.LauncherProgramFile{Environment: map[string]string{"GH_TOKEN": "x"}}, "GH_TOKEN"},
		"for the text of its role":                  {shimwire.LauncherProgramFile{RoleText: "XDG_STATE_HOME"}, "XDG_STATE_HOME"},
		"the command for the model key":             {shimwire.LauncherProgramFile{Environment: map[string]string{"LEGION_CLAUDE_MODEL_KEY_COMMAND_FILE": "/missing"}}, "LEGION_CLAUDE_MODEL_KEY_COMMAND_FILE"},
		"a variable of the worker image":            {shimwire.LauncherProgramFile{Environment: map[string]string{"HOME": "/tmp"}}, "HOME"},
		"a name of provider_keys":                   {shimwire.LauncherProgramFile{RoleText: "HELPER_MODELS"}, "HELPER_MODELS"},
		"from one that no role has":                 {shimwire.LauncherProgramFile{Environment: map[string]string{"HELPER_ROOT": "$HELPER_STATE/x"}}, "$HELPER_STATE"},
		"from one of Legion's that it does not set": {shimwire.LauncherProgramFile{Environment: map[string]string{"HELPER_ROOT": "$PI_CODING_AGENT_DIR/x"}}, "$PI_CODING_AGENT_DIR"},
		"from one of pod.env":                       {shimwire.LauncherProgramFile{Environment: map[string]string{"HELPER_URL": "$OPERATOR_URL"}}, "$OPERATOR_URL"},
		"from one of provider_keys":                 {shimwire.LauncherProgramFile{Environment: map[string]string{"HELPER_LIST": "$HELPER_MODELS"}}, "$HELPER_MODELS"},
		"skills below one of pod.env":               {shimwire.LauncherProgramFile{Skills: "$OPERATOR_URL/skills"}, "$OPERATOR_URL"},
		"skills below one that no role has":         {shimwire.LauncherProgramFile{Skills: "$HELPER_STATE/skills"}, "$HELPER_STATE"},
		"control: variables of its own": {shimwire.LauncherProgramFile{
			Environment: map[string]string{"HELPER_ROOT": "$XDG_STATE_HOME/$$1", "HELPER_HOME": "$HOME", "HELPER_KEY_FILE": "$LEGION_CLAUDE_MODEL_KEY_COMMAND_FILE"},
			RoleText:    "HELPER_ROLE", Skills: "$HELPER_ROOT/skills",
		}, ""},
	} {
		_, err := checkOperatorConfig(config.Config{
			ModelKeyCommand: "cat /etc/model-key",
			ProviderKeys:    []config.ProviderKey{{Env: "HELPER_MODELS", Secret: "helper-models"}},
			AgentPrograms:   map[runtime.Backend]config.AgentProgram{"helper": {File: "/etc/legion/helper.yaml", ProgramFile: runtime.ProgramFile{Launch: tc.launch}}},
			Runtime:         config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{Pod: config.PodConfig{Env: map[string]string{"OPERATOR_URL": "http://models"}}}},
		}, func(string) (string, bool) { return "", false })
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "/etc/legion/helper.yaml")) {
			t.Errorf("%s: the answer is %v, want a refusal of %q with the file", name, err, tc.want)
		}
	}
}

func TestTheControllerTakesTheProgramAndTheTextOfItsSetting(t *testing.T) {
	t.Parallel()
	today, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	commanded, err := prompts.NewFor(t.TempDir(), prompts.Options{Review: prompts.ReviewApprove, TaskByCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		set     bool
		backend runtime.Backend
		want    string
	}{
		{"in acp_roles on Claude Code", true, runtime.BackendClaude, shimwire.AgentProgramClaudeCode},
		{"in acp_roles on Oh My Pi", true, runtime.BackendOmp, shimwire.AgentProgramOhMyPi},
		{"not in acp_roles", false, runtime.BackendOmp, ""},
	} {
		s := specs{stateDir: t.TempDir(), project: "s1", prompts: today, commandPrompts: commanded, appOwners: noAppOwners,
			agentRole:  func(claim.Role) bool { return tc.set },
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
		if names := strings.Contains(text, "`legion controller state`"); names != tc.set {
			t.Errorf("the text of a controller %s names `legion controller state`: %t, want %t", tc.name, names, tc.set)
		}
		if strings.Contains(text, "`read_state`") == tc.set {
			t.Errorf("the text of a controller %s names the plugin's read_state: %t, want %t", tc.name, tc.set, !tc.set)
		}
	}
}
