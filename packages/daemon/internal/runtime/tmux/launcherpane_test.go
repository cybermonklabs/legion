package tmux

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestTheOrderOfAnOhMyPiPane(t *testing.T) {
	t.Parallel()
	const conversation = "01a2c573-907b-73c1-982f-1973c7ba6c22"
	for name, tc := range map[string]struct {
		stateHome, resume, resumeFile, resumeID string
		database                                bool
		environment, want                       string
	}{
		"a new conversation in a file":             {environment: "unset XDG_STATE_HOME; "},
		"the state home of the panes":              {stateHome: "/home/a person/state", environment: "export XDG_STATE_HOME='/home/a person/state'; "},
		"the sessions database":                    {database: true, environment: "unset XDG_STATE_HOME; "},
		"a conversation of the launcher":           {resume: conversation, environment: "unset XDG_STATE_HOME; ", want: conversation},
		"a conversation of the worker shim":        {resumeFile: "/home/p/.omp/agent/sessions/--work--/1_x.jsonl", resumeID: conversation, environment: "unset XDG_STATE_HOME; ", want: conversation},
		"a conversation that has only its file":    {resumeFile: "/home/p/.omp/agent/sessions/--work--/2026-12-30T05-36-54-907Z_" + conversation + ".jsonl", environment: "unset XDG_STATE_HOME; ", want: conversation},
		"a file that is no conversation's by name": {resumeFile: "/home/p/notes.txt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			prompt := filepath.Join(state, "role.md")
			spec := testSpec()
			spec.Backend, spec.AgentProgram, spec.Model = runtime.BackendOmp, shimwire.AgentProgramOhMyPi, "gateway/a-model"
			spec.ResumeSession, spec.ResumeSessionFile, spec.ResumeSessionID = tc.resume, tc.resumeFile, tc.resumeID
			launcher := NewOmpAgentLauncher([]string{"nice", "-n", "5"}, "mise x omp -- omp", "/opt/omp/bin/omp", "/opt/legion/bin/activate-role").(ompLauncher)
			start, err := launcher.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: prompt, workDir: "/work", providerEnvDir: "/keys", stateHome: tc.stateHome, sessionDatabase: tc.database})
			if tc.environment == "" {
				if err == nil {
					t.Fatalf("the order is %+v, want a refusal: nobody knows which conversation goes on", start)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"/bin/sh", "-c", tc.environment + `exec nice -n 5 mise x omp -- omp "$@"`, "omp", "acp"}; !slices.Equal(start.Argv, want) {
				t.Errorf("the command is %q, want %q", start.Argv, want)
			}
			own := filepath.Join(state, "agents", string(spec.Claim))
			environment := []string{"XDG_STATE_HOME=" + own, "LEGION_PROCESS_KEY_FILE=" + filepath.Join(own, processKeyFile), "OMP_SESSION_EXCLUSIVE=1"}
			if !tc.database {
				environment = append(environment, "OMP_SESSION_STORAGE=file")
			}
			if !slices.Equal(start.Env, environment) {
				t.Errorf("the launcher's environment is %q, want %q", start.Env, environment)
			}
			if info, err := os.Stat(own); err != nil || !info.IsDir() {
				t.Errorf("the directory of the agent's state was not made: %v", err)
			}
			want := shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramOhMyPi, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(cmp.Or(spec.ServesAs, spec.Role)),
				Directory: "/work", Conversation: tc.want, Executable: "/opt/omp/bin/omp", Model: "gateway/a-model", RoleTextFile: prompt,
				SkillInstaller: "/opt/legion/bin/activate-role", ProviderEnvDir: "/keys", NewTries: start.Agent.NewTries,
			}
			if !reflect.DeepEqual(*start.Agent, want) || start.Agent.NewTries == 0 {
				t.Errorf("the order is %+v, want %+v", *start.Agent, want)
			}
			if err := start.Validate(); err != nil {
				t.Errorf("the launcher refuses the order: %v", err)
			}
		})
	}
}

func TestTheOrderOfACodexPane(t *testing.T) {
	t.Parallel()
	const conversation = "01991617-91b2-7000-8000-000000000007"
	const codex, adapter, installer, token = "/opt/codex/bin/codex", "/opt/codex-acp/bin/codex-acp", "/opt/legion/bin/activate-role", "/etc/legion/gateway-token"
	install := runtime.CodexInstall{Binary: codex}
	for name, tc := range map[string]struct {
		stateHome, resume, resumeID string
		servesAs                    claim.Role
		environment, want           string
	}{
		"a new conversation":                    {environment: "unset XDG_STATE_HOME; "},
		"the state home of the panes":           {stateHome: "/home/a person/state", environment: "export XDG_STATE_HOME='/home/a person/state'; "},
		"a conversation of the launcher":        {resume: conversation, environment: "unset XDG_STATE_HOME; ", want: conversation},
		"a conversation that the claim records": {resumeID: conversation, environment: "unset XDG_STATE_HOME; ", want: conversation},
		"a role of a plan":                      {servesAs: claim.RoleReviewer, environment: "unset XDG_STATE_HOME; "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			prompt := filepath.Join(state, "role.md")
			spec := testSpec()
			spec.Backend, spec.AgentProgram, spec.Model = runtime.BackendCodex, shimwire.AgentProgramCodex, "openai/gpt-example:xhigh"
			spec.ResumeSession, spec.ResumeSessionID, spec.ServesAs = tc.resume, tc.resumeID, tc.servesAs
			launcher := NewCodexAgentLauncher(install, "https://models.example/v1", "codex-example", token, adapter, installer).(codexLauncher)
			start, err := launcher.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: prompt, workDir: "/work", providerEnvDir: "/keys", stateHome: tc.stateHome})
			if err != nil {
				t.Fatal(err)
			}
			if want := []string{"/bin/sh", "-c", tc.environment + `exec "$@"`, "codex-acp", adapter}; !slices.Equal(start.Argv, want) {
				t.Errorf("the command is %q, want %q", start.Argv, want)
			}
			own := filepath.Join(state, "agents", string(spec.Claim))
			if want := []string{"XDG_STATE_HOME=" + own, "LEGION_PROCESS_KEY_FILE=" + filepath.Join(own, processKeyFile)}; !slices.Equal(start.Env, want) {
				t.Errorf("the launcher's environment is %q, want %q", start.Env, want)
			}
			if info, err := os.Stat(own); err != nil || !info.IsDir() {
				t.Errorf("the directory of the agent's state was not made: %v", err)
			}
			want := shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramCodex, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(cmp.Or(spec.ServesAs, spec.Role)),
				Directory: "/work", Conversation: tc.want, Executable: codex, Model: "gpt-example", Effort: "xhigh",
				ModelGateway: &shimwire.LauncherModelGateway{URL: "https://models.example/v1", TokenFile: token},
				RoleTextFile: prompt, SkillInstaller: installer, ProviderEnvDir: "/keys", NewTries: start.Agent.NewTries,
			}
			if !reflect.DeepEqual(*start.Agent, want) || start.Agent.NewTries == 0 {
				t.Errorf("the order is %+v, want %+v", *start.Agent, want)
			}
			if err := start.Validate(); err != nil {
				t.Errorf("the launcher refuses the order: %v", err)
			}
		})
	}
	bridge := NewCodexLauncher(install, "https://models.example/v1", "codex-example", token).(codexLauncher)
	state := t.TempDir()
	spec := testSpec()
	spec.Backend, spec.AgentProgram = runtime.BackendCodex, shimwire.AgentProgramCodex
	if start, err := bridge.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: filepath.Join(state, "role.md"), workDir: "/work"}); err == nil || !strings.Contains(err.Error(), "codex-acp") {
		t.Errorf("without codex-acp the order is %+v (%v), want a refusal that names the adapter", start, err)
	}
}

// Where no secrets broker serves the panes, the agent of a Codex pane presents the token of dispatch_token_file as an
// agent of Oh My Pi in the pane of a launcher does, and its adoption writes nothing to a broker.
func TestACodexPaneOfALauncherWithoutASecretsBrokerPresentsTheTokenOfItsFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakeServerRuntimeWith(t, nil, quietLog(), func(o *Options) {
		o.DispatchURL, o.DispatchTokenFile = "https://dispatch.example", "/state/secrets/dispatch-token"
		o.Launchers[runtime.BackendCodex] = NewCodexAgentLauncher(runtime.CodexInstall{Binary: "/bin/true"}, "https://models.example/v1", "codex-example",
			"/state/gateway-token", "/bin/true", "/bin/true")
	})
	spec := f.spec(t, claim.RoleReviewer)
	spec.Backend, spec.AgentProgram, spec.Generation = runtime.BackendCodex, shimwire.AgentProgramCodex, 3
	var start shimwire.LauncherStart
	loc, err := f.launchPane(ctx, spec, &start)
	if err != nil {
		t.Fatal(err)
	}
	pairs := f.pairs(t)
	if file, _ := pairValue(pairs, "DISPATCH_TOKEN_FILE"); file != "/state/secrets/dispatch-token" {
		t.Errorf("the pane has DISPATCH_TOKEN_FILE=%q, want the file of dispatch_token_file", file)
	}
	for _, name := range []string{"AGENT_SECRETS_KEY_DIR", "LEGION_CODEX_PANE_RECEIPT", shimwire.DispatchTokenBrokerVariable, "CODEX_HOME", "LEGION_CODEX_THREAD_FILE"} {
		if value, ok := pairValue(pairs, name); ok {
			t.Errorf("the pane of a launcher has %s=%q, which neither a pane without a secrets broker nor the launcher's agent gets", name, value)
		}
	}
	for _, argv := range f.argvs {
		if verb(argv) == "new-window" && strings.Contains(argv[len(argv)-1], "DISPATCH_TOKEN_FILE ") {
			t.Errorf("the command of the pane unsets DISPATCH_TOKEN_FILE: %s", argv[len(argv)-1])
		}
	}
	adoption := runtime.SessionAdoption{Locator: loc, Backend: runtime.BackendCodex, Generation: 3, Session: "01991617-91b2-7000-8000-000000000003"}
	if _, err := f.PrepareSessionAdoption(ctx, adoption); err == nil {
		t.Error("control: a registration that is not the launcher's was adopted without a transcript")
	}
	adoption.Launcher = true
	earlier := adoption
	earlier.Generation = 2
	if _, err := f.PrepareSessionAdoption(ctx, earlier); err == nil {
		t.Error("the registration of a launcher of another run was adopted")
	}
	activate, err := f.PrepareSessionAdoption(ctx, adoption)
	if err != nil || activate != nil {
		t.Errorf("the adoption without a secrets broker gave a write %t and the error %v, want neither", activate != nil, err)
	}
}

func TestTheOrderOfAPaneNamesTheRoleWhoseSkillsItsAgentGets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ role, servesAs, skillsOf claim.Role }{
		{"checker", claim.RoleReviewer, claim.RoleReviewer},
		{claim.RoleTester, "", claim.RoleTester},
	} {
		state := t.TempDir()
		prompt := filepath.Join(state, "role.md")
		if err := os.WriteFile(prompt, []byte("Check the work."), 0o600); err != nil {
			t.Fatal(err)
		}
		spec := testSpec()
		spec.Role, spec.ServesAs = tc.role, tc.servesAs
		spec.Backend, spec.AgentProgram = runtime.BackendClaude, shimwire.AgentProgramClaudeCode
		launcher := claudeLauncher{launch: ClaudeLaunch{Binary: "/bin/true", PluginDir: state, Bun: "/bin/true", Adapter: []string{"/bin/true"}, SkillInstaller: "/bin/true"}}
		start, err := launcher.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: prompt, workDir: state})
		if err != nil {
			t.Fatal(err)
		}
		if start.Agent.Role != string(tc.role) || start.Agent.RoleType != string(tc.skillsOf) {
			t.Errorf("the order of %s names the role %q with the skills of %q, want the skills of %s", tc.role, start.Agent.Role, start.Agent.RoleType, tc.skillsOf)
		}
	}
}

func TestNoOtherConversationOpensWhereOhMyPiDoesNotKnowTheOneOfAPane(t *testing.T) {
	t.Parallel()
	const conversation = "01a2c573-907b-73c1-982f-1973c7ba6c22"
	for _, tc := range []struct {
		backend  runtime.Backend
		program  string
		replaced bool
	}{
		{runtime.BackendOmp, shimwire.AgentProgramOhMyPi, false},
		{runtime.BackendClaude, shimwire.AgentProgramClaudeCode, true},
	} {
		spec := testSpec()
		spec.Backend, spec.AgentProgram, spec.ResumeSession = tc.backend, tc.program, conversation
		prev := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: spec.Claim, Incarnation: "4242:77", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: 1}}
		r := &Runtime{conversationUnknown: map[string]bool{prev.LauncherID(): true}}
		_, err := r.Resume(context.Background(), &prev, spec)
		if errors.Is(err, runtime.ErrSessionFileMissing) != tc.replaced {
			t.Errorf("%s: Resume = %v; an empty conversation in its place: want %v", tc.program, err, tc.replaced)
		}
		if !tc.replaced && (err == nil || !strings.Contains(err.Error(), conversation) || !strings.Contains(err.Error(), "--claim "+string(spec.Claim)+" --fresh-session")) {
			t.Errorf("%s: Resume = %v, want the conversation and the command that starts a new one", tc.program, err)
		}
	}
}
