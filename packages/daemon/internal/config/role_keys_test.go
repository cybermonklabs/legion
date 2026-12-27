package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestTheCheckAcrossKeysSeesEveryKeyItJudges(t *testing.T) {
	loaders := map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation}
	for _, name := range append([]claim.Role{claim.RoleSubOwner}, claim.PodNames...) {
		want := `worker_backends names "` + string(name) + `", which Legion keeps for itself: name the controller or a role an issue's plan runs`
		path := writeConfigFile(t, minimalFile+"worker_backends: {"+string(name)+": claude}\n")
		for loader, load := range loaders {
			if _, err := load(path, noEnv); err == nil || err.Error() != want {
				t.Errorf("%s of {%s: claude} = %v, want %q", loader, name, err, want)
			}
		}
	}
	for _, entry := range []string{"controller: claude", "architect: claude", "ghost: claude"} {
		path := writeConfigFile(t, minimalFile+claudeKeyLine+"worker_backends: {"+entry+"}\n")
		for loader, load := range loaders {
			if _, err := load(path, noEnv); err != nil {
				t.Errorf("%s of {%s} = %v, want the deployment taken", loader, entry, err)
			}
		}
	}

	_, err := Load(writeConfigFile(t, minimalFile+"worker_backends: {Checker: omp}\n"), noEnv)
	want := "unknown key at line 18 under worker_backends, whose name has no key's shape (" + keyShapeWords +
		"): it must be the controller or a role's name"
	if err == nil || err.Error() != want {
		t.Fatalf("Load of a name outside the grammar = %v, want %q", err, want)
	}
}

func TestALegionRoleKeyRefusesANameThatIsNoLegionRole(t *testing.T) {
	const legionRoles = "(architect, planner, implementer, tester, reviewer, merger, controller)"
	for _, tc := range []struct{ name, body, want string }{
		{"a backstop of the sub-owner", "worker_stall_backstop_hours: {sub-owner: 2}\n",
			`worker_stall_backstop_hours names "sub-owner", which is not a Legion role ` + legionRoles},
		{"a backstop of a name outside the grammar", "worker_stall_backstop_hours: {Checker: 2}\n",
			"unknown key at line 18 under worker_stall_backstop_hours, whose name has no key's shape (" + keyShapeWords +
				"): it must be a Legion role " + legionRoles},
		{"an overlay of the sub-owner", "role_config_files: {sub-owner: [/etc/checker.yml]}\n",
			`role_config_files names "sub-owner", which is not a Legion role ` + legionRoles},
		{"an overlay of a name outside the grammar", "role_config_files: {Checker: [/etc/checker.yml]}\n",
			"unknown key at line 18 under role_config_files, whose name has no key's shape (" + keyShapeWords +
				"): it must be a Legion role " + legionRoles},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(writeConfigFile(t, minimalFile+tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAHooksRolesAndDefaultStepsAreJudgedOnceTheFileIsRead(t *testing.T) {
	hook := func(role string) string {
		return writeConfigFile(t, minimalFile+"hooks: [{name: nudge, on: work_back, every: 1, roles: ["+role+"], prompt: Look again.}]\n")
	}
	steps := func(projects string) string {
		return strings.Replace(minimalFile, "projects:\n  DEMO: {}\n", "projects:\n"+projects, 1)
	}

	for _, tc := range []struct{ name, path, want string }{
		{"a hook of the controller", hook("controller"),
			`hooks[0].roles names "controller", which is not a role a hook takes (planner, implementer, tester, reviewer, merger)`},
		{"a hook of the sub-owner", hook("sub-owner"),
			`hooks[0].roles names "sub-owner", which is not a role a hook takes (planner, implementer, tester, reviewer, merger)`},
		{"a hook of a pod name", hook("launcher"),
			`hooks[0].roles names "launcher", which is not a role a hook takes (planner, implementer, tester, reviewer, merger)`},
		{"a hook of a name outside the grammar", hook("Checker"),
			"hooks[0].roles entry 1 is outside the role grammar: a role's name is " + roleGrammarWords},
		{"default_steps that name a role at two steps",
			writeConfigFile(t, steps("  DEMO: {default_steps: [implementer, tester, reviewer, tester]}\n")),
			"projects.DEMO.default_steps: task default names the role tester at steps 2 and 4. This release of Legion does not carry it out yet."},
		{"a refusal of an earlier key first", writeConfigFile(t, steps("  DEMO: {default_steps: [tester]}\n")+"admission_cap: 0\n"),
			"admission_cap must be a positive integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(tc.path, noEnv); err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("the project whose key sorts first", func(t *testing.T) {
		path := writeConfigFile(t, steps("  DEMO: {}\n  BETA: {default_steps: [tester]}\n  ACME: {default_steps: [tester]}\n"))
		for range 20 {
			if _, err := Load(path, noEnv); err == nil || !strings.HasPrefix(err.Error(), "projects.ACME.default_steps: ") {
				t.Fatalf("Load = %v, want the refusal of projects.ACME.default_steps", err)
			}
		}
	})
}
