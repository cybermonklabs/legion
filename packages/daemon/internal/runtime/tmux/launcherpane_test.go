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
			spec.CutTurn, spec.StoppedGeneration = true, 4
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
				SkillInstaller: "/opt/legion/bin/activate-role", ProviderEnvDir: "/keys", NewTries: start.Agent.NewTries, CutTurn: true, StoppedGeneration: 4,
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
		spec.CutTurn, spec.StoppedGeneration = true, 4
		launcher := claudeLauncher{launch: ClaudeLaunch{Binary: "/bin/true", PluginDir: state, Bun: "/bin/true", Adapter: []string{"/bin/true"}, SkillInstaller: "/bin/true"}}
		start, err := launcher.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: prompt, workDir: state})
		if err != nil {
			t.Fatal(err)
		}
		if start.Agent.Role != string(tc.role) || start.Agent.RoleType != string(tc.skillsOf) {
			t.Errorf("the order of %s names the role %q with the skills of %q, want the skills of %s", tc.role, start.Agent.Role, start.Agent.RoleType, tc.skillsOf)
		}
		if !start.Agent.CutTurn || start.Agent.StoppedGeneration != 4 {
			t.Errorf("the order of %s says that a turn was cut off: %t, and that the work up to run %d was stopped; want true and 4",
				tc.role, start.Agent.CutTurn, start.Agent.StoppedGeneration)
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
