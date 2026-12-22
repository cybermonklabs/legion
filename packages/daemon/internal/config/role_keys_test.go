package config

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The check across keys runs once every key it judges is set, so a name that is no issue role is
// refused through the daemon's load and through the check's load alike, with a list of the issue
// roles; it is the one refusal of a name no claim can be on (claim.IsRole), so the sub-owner and the
// controller, names of the grammar that are no issue role, each name an issue pod uses for itself
// (claim.PodNames), and `foo_bar`, a key's name outside the role grammar, are refused with that list
// on `claude` as on `omp`, and never with Claude Code's refusal of a role it does not run. A name
// with neither a key's shape nor the role grammar's, such as one holding an upper-case letter, is
// refused when the key is read, by its line alone (unknownKeyAt).
func TestTheCheckAcrossKeysSeesEveryKeyItJudges(t *testing.T) {
	entries := []string{"ghost: omp", "sub-owner: omp", "controller: omp", "controller: claude", "sub-owner: claude", "foo_bar: claude"}
	for _, name := range []string{"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer"} {
		entries = append(entries, name+": claude")
	}
	for _, entry := range entries {
		name, _, _ := strings.Cut(entry, ":")
		want := `worker_backends names "` + name + `", which is not an issue role (architect, planner, implementer, tester, reviewer, merger)`
		path := writeConfigFile(t, minimalFile+"worker_backends: {"+entry+"}\n")
		for loader, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
			if _, err := load(path, noEnv); err == nil || err.Error() != want {
				t.Errorf("%s of {%s} = %v, want %q", loader, entry, err, want)
			}
		}
	}

	_, err := Load(writeConfigFile(t, minimalFile+"worker_backends: {Checker: omp}\n"), noEnv)
	want := "unknown key at line 18 under worker_backends, whose name has no key's shape (" + keyShapeWords +
		"): it must be an issue role (architect, planner, implementer, tester, reviewer, merger)"
	if err == nil || err.Error() != want {
		t.Fatalf("Load of a name outside the grammar = %v, want %q", err, want)
	}
}

// worker_stall_backstop_hours and role_config_files take Legion's roles, the controller among them
// (RoleConfigRoles), so the check across keys refuses the sub-owner, a name of the grammar that is
// none of them, listing them; a name with neither a key's shape nor the role grammar's is refused
// when the key is read, by its line alone (unknownKeyAt).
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

// A hook's `roles` takes the issue roles a hook writes to, and the check across keys refuses every
// other name of the role grammar, the controller, the sub-owner and a name an issue pod uses for
// itself among them, listing those roles; a name outside the role grammar is refused by its place
// (roleEntryAt). A project's `default_steps` is judged once the whole file is read, in the order of
// the projects' keys, so a refusal of an earlier key comes first, and of two projects the one whose
// key sorts first is told. A role at two default steps is taken, and each of its steps is named a
// fresh agent of its own, as the engine names a default plan's agents (record.NameAgents).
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
		{"a refusal of an earlier key first", writeConfigFile(t, steps("  DEMO: {default_steps: [acceptance]}\n")+"admission_cap: 0\n"),
			"admission_cap must be a positive integer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Load(tc.path, noEnv); err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}

	t.Run("the project whose key sorts first", func(t *testing.T) {
		path := writeConfigFile(t, steps("  DEMO: {}\n  BETA: {default_steps: [acceptance]}\n  ACME: {default_steps: [acceptance]}\n"))
		for range 20 {
			if _, err := Load(path, noEnv); err == nil || !strings.HasPrefix(err.Error(), "projects.ACME.default_steps: ") {
				t.Fatalf("Load = %v, want the refusal of projects.ACME.default_steps", err)
			}
		}
	})

	t.Run("default_steps that name a role at two steps", func(t *testing.T) {
		cfg, err := Load(writeConfigFile(t, steps("  DEMO: {default_steps: [implementer, tester, reviewer, tester]}\n")), noEnv)
		if err != nil {
			t.Fatalf("Load = %v, want the default steps taken", err)
		}
		taken := cfg.Projects["DEMO"].DefaultSteps
		if want := []plan.Step{{Role: "implementer"}, {Role: "tester"}, {Role: "reviewer"}, {Role: "tester"}}; !slices.Equal(taken, want) {
			t.Fatalf("DefaultSteps = %+v, want %+v", taken, want)
		}
		rows := make([]record.PlanStep, len(taken))
		for i, step := range taken {
			rows[i] = record.PlanStep{Task: plan.DefaultTask, Position: i + 1, Role: step.Role, AgentKey: step.Key}
		}
		var agents []claim.Agent
		for _, row := range record.NameAgents(nil, nil, nil, rows) {
			agents = append(agents, row.Agent)
		}
		if want := []claim.Agent{"implementer", "tester", "reviewer", "tester-2"}; !slices.Equal(agents, want) {
			t.Fatalf("the agents of the default steps = %q, want %q: each tester step a fresh agent", agents, want)
		}
	})
}
