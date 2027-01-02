package config

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	helperFile = `command: [/usr/local/bin/helper, acp]
environment: {HELPER_ROOT: $XDG_STATE_HOME/helper}
capabilities:
  session/load: true
  role-text: HELPER_ROLE
  skills: $HELPER_ROOT/skills
`
	helperPods  = "    pod:\n      env: {NATS_AUTH: broker}\n"
	helperRoles = "controller: daemon\nacp_roles: [architect, implementer]\nworker_backends: {architect: helper, implementer: helper}\n"
	helperKey   = "agent_programs: {helper: helper.yaml}\n"
)

func loadWithProgram(t *testing.T, project, program string) (cfg Config, file string, err error) {
	t.Helper()
	legion := writeConfigFile(t, project)
	file = filepath.Join(filepath.Dir(legion), "helper.yaml")
	if program != "" {
		if err := os.WriteFile(file, []byte(program), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err = LoadForValidation(legion, noEnv)
	return cfg, file, err
}

func TestARoleRunsTheProgramOfAFile(t *testing.T) {
	t.Parallel()
	cfg, file, err := loadWithProgram(t, brokeredCodexKubernetes+helperPods+helperRoles+helperKey, helperFile)
	if err != nil {
		t.Fatal(err)
	}
	program := cfg.AgentPrograms[cfg.BackendFor(claim.RoleImplementer)]
	if program.File != file || !slices.Equal(program.Command, []string{"/usr/local/bin/helper", "acp"}) ||
		!maps.Equal(program.Launch.Environment, map[string]string{"HELPER_ROOT": "$XDG_STATE_HOME/helper"}) ||
		program.Launch.RoleText != "HELPER_ROLE" || program.Launch.Skills != "$HELPER_ROOT/skills" {
		t.Errorf("the implementer runs %+v, want what %s says", program, file)
	}
	if got := cfg.BackendFor(claim.RoleReviewer); got != runtime.BackendOmp {
		t.Errorf("the reviewer runs %s, want omp: no setting names it", got)
	}
}

func TestARoleNeedsEachCapabilityOfItsProgram(t *testing.T) {
	t.Parallel()
	project := brokeredCodexKubernetes + helperPods + helperKey
	for capability, line := range map[string]string{
		"session/load": "  session/load: true\n",
		"role-text":    "  role-text: HELPER_ROLE\n",
		"skills":       "  skills: $HELPER_ROOT/skills\n",
	} {
		for _, role := range claim.RolesByCommand {
			t.Run(string(role)+" without "+capability, func(t *testing.T) {
				t.Parallel()
				roles := "controller: daemon\nacp_roles: [" + string(role) + "]\nworker_backends: {" + string(role) + ": helper}\n"
				_, file, err := loadWithProgram(t, project+roles, strings.Replace(helperFile, line, "", 1))
				if err == nil {
					t.Fatal("the daemon takes the program")
				}
				for _, part := range []string{"worker_backends." + string(role) + " is helper", file} {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("the refusal is %q, want it to name %s", err, part)
					}
				}
				if !strings.HasSuffix(err.Error(), ": "+capability) {
					t.Errorf("the refusal is %q, want %s as the one capability that is missing", err, capability)
				}
			})
		}
	}
	_, _, err := loadWithProgram(t, project+helperRoles, strings.Replace(helperFile, "session/load: true", "session/load: false", 1))
	if err == nil || !strings.HasSuffix(err.Error(), ": session/load") {
		t.Errorf("with session/load: false the answer is %v, want the refusal of a program without it", err)
	}
	if _, _, err := loadWithProgram(t, project, "command: [/usr/local/bin/helper]\n"); err != nil {
		t.Errorf("a program that no role runs is refused: %v", err)
	}
}

func TestAWrongFileOfAProgramIsRefused(t *testing.T) {
	t.Parallel()
	change := func(old, changed string) string {
		t.Helper()
		if !strings.Contains(helperFile, old) {
			t.Fatalf("the file has no %q", old)
		}
		return strings.Replace(helperFile, old, changed, 1)
	}
	for name, tc := range map[string]struct{ file, want string }{
		"no file":                      {"", "no such file"},
		"no command":                   {change("command: [/usr/local/bin/helper, acp]\n", ""), "command"},
		"a command from the PATH":      {change("/usr/local/bin/helper", "helper"), `"helper"`},
		"an unknown key":               {helperFile + "models: [large]\n", "models"},
		"an unknown capability":        {helperFile + "  session/fork: true\n", "session/fork"},
		"a capability of a wrong kind": {change("session/load: true", "session/load: [yes]"), "line 4"},
		"a wrong name of a variable":   {change("HELPER_ROOT:", "HELPER-ROOT:"), "HELPER-ROOT"},
		"a key in the file":            {change("HELPER_ROOT:", "HELPER_API_KEY:"), "HELPER_API_KEY"},
		"a file as role-text":          {change("role-text: HELPER_ROLE", "role-text: /etc/role.md"), "/etc/role.md"},
		"a key as role-text":           {change("role-text: HELPER_ROLE", "role-text: ANTHROPIC_API_KEY"), "ANTHROPIC_API_KEY"},
		"skills below no directory":    {change("$HELPER_ROOT/skills", ".agents/skills"), ".agents/skills"},
		"skills below a dollar sign":   {change("$HELPER_ROOT/skills", "$$HELPER_ROOT/skills"), "$$HELPER_ROOT/skills"},
		"skills below no known path":   {change("$HELPER_ROOT/skills", "$LEGION_ISSUE/skills"), "$LEGION_ISSUE/skills"},
		"skills below a relative path": {change("$XDG_STATE_HOME/helper", "helper"), "$HELPER_ROOT/skills"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, file, err := loadWithProgram(t, brokeredCodexKubernetes+helperPods+helperRoles+helperKey, tc.file)
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), file) || !strings.Contains(err.Error(), "agent_programs.helper") {
				t.Errorf("the answer is %v, want a refusal with the setting, the file and %q", err, tc.want)
			}
		})
	}
}

func TestWhereAProgramOfAFileCannotRun(t *testing.T) {
	t.Parallel()
	const implementer = "acp_roles: [implementer]\nworker_backends: {implementer: helper}\n"
	pods := brokeredCodexKubernetes + helperPods
	for name, tc := range map[string]struct{ project, want string }{
		"a program that no setting names": {pods + implementer, `worker_backends.implementer must be one of claude, codex, omp, or a program that agent_programs names (got "helper")`},
		"a role outside acp_roles":        {pods + "worker_backends: {implementer: helper}\n" + helperKey, "name implementer in acp_roles"},
		"tmux":                            {minimalFile + implementer + helperKey, "runtime.kubernetes"},
		"no login at Envoy of its own":    {brokeredCodexKubernetes + implementer + helperKey, "NATS_AUTH: broker"},
		"a name of Legion's own":          {pods + "agent_programs: {codex: helper.yaml}\n", "agent_programs names codex"},
		"no path":                         {pods + "agent_programs: {helper: }\n", "agent_programs.helper must be the path"},
		"a list":                          {pods + "agent_programs: [helper.yaml]\n", "agent_programs must be a mapping"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, _, err := loadWithProgram(t, tc.project, helperFile); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the answer is %v, want a refusal with %q", err, tc.want)
			}
		})
	}
}
