package config

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// checkerRole is a role of the deployment, `checker`, whose prompt file no one writes: the loader
// reads none.
const checkerRole = "roles: {checker: {type: testing, prompt_file: checker.md, model: checker-model}}\n"

// worker_backends takes a role the deployment defines as a key, and Claude Code runs it; a file
// that defines no such role is refused with the text of any other name that is no issue role.
func TestWorkerBackendsTakesARoleOfTheDeployment(t *testing.T) {
	cfg, err := Load(rolesFile(t, checkerRole+"worker_backends: {checker: claude}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.BackendFor("checker"); got != runtime.BackendClaude {
		t.Errorf("BackendFor(checker) = %q, want claude", got)
	}

	_, err = Load(rolesFile(t, "worker_backends: {checker: claude}\n"), noEnv)
	want := `worker_backends names "checker", which is not an issue role (architect, planner, implementer, tester, reviewer, merger)`
	if err == nil || err.Error() != want {
		t.Fatalf("Load without roles = %v, want %q", err, want)
	}
}

// The check across keys runs once every key it judges is set, so a name no role holds is refused
// through the daemon's load and through the check's load alike, with a list that names the roles
// of the deployment beside Legion's; it is the one refusal of a name no claim can be on, so the
// sub-owner and the controller, names of the grammar that are no issue role, and `foo_bar`, a
// key's name outside the role grammar, are refused with that list too, on `claude` as on `omp`,
// and never with Claude Code's refusal of a role it does not run. A name with neither a key's
// shape nor the role grammar's, such as one holding an upper-case letter, is refused when the key
// is read, by its line alone (unknownKeyAt).
func TestTheCheckAcrossKeysSeesEveryKeyItJudges(t *testing.T) {
	for _, entry := range []string{"ghost: omp", "sub-owner: omp", "controller: omp", "ghost: claude", "controller: claude", "sub-owner: claude", "foo_bar: claude"} {
		name, _, _ := strings.Cut(entry, ":")
		want := `worker_backends names "` + name + `", which is not an issue role (architect, planner, implementer, tester, reviewer, merger, checker)`
		path := rolesFile(t, checkerRole+"worker_backends: {"+entry+"}\n")
		for loader, load := range map[string]func(string, func(string) string) (Config, error){"Load": Load, "LoadForValidation": LoadForValidation} {
			if _, err := load(path, noEnv); err == nil || err.Error() != want {
				t.Errorf("%s of {%s} = %v, want %q", loader, entry, err, want)
			}
		}
	}

	_, err := Load(rolesFile(t, checkerRole+"worker_backends: {Checker: omp}\n"), noEnv)
	want := "unknown key at line 19 under worker_backends, whose name has no key's shape (" + keyShapeWords +
		"): it must be an issue role (architect, planner, implementer, tester, reviewer, merger) or a role of the deployment"
	if err == nil || err.Error() != want {
		t.Fatalf("Load of a name outside the grammar = %v, want %q", err, want)
	}
}

// worker_stall_backstop_hours takes a role the deployment defines as a key, and its check walks
// it as it walks Legion's roles: its bound below its own stall ladder is refused. A file that
// defines no such role is refused with the text of any other name that is no Legion role, and a
// name no role holds with a list that names the roles of the deployment beside Legion's.
func TestTheStallBackstopTakesARoleOfTheDeployment(t *testing.T) {
	cfg, err := Load(rolesFile(t, checkerRole+"worker_stall_backstop_hours: {checker: 2}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.WorkerStallBackstops["checker"]; got != 2*time.Hour {
		t.Errorf("WorkerStallBackstops[checker] = %s, want 2h", got)
	}

	for _, tc := range []struct{ name, body, want string }{
		{"a backstop without roles", "worker_stall_backstop_hours: {checker: 2}\n",
			`worker_stall_backstop_hours names "checker", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`},
		{"a backstop of a name no role holds", checkerRole + "worker_stall_backstop_hours: {ghost: 2}\n",
			`worker_stall_backstop_hours names "ghost", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller, checker)`},
		{"a backstop of the sub-owner", checkerRole + "worker_stall_backstop_hours: {sub-owner: 2}\n",
			`worker_stall_backstop_hours names "sub-owner", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller, checker)`},
		{"a backstop of a name outside the grammar", checkerRole + "worker_stall_backstop_hours: {Checker: 2}\n",
			"unknown key at line 19 under worker_stall_backstop_hours, whose name has no key's shape (" + keyShapeWords +
				"): it must be a Legion role (architect, planner, implementer, tester, reviewer, merger, controller) or a role of the deployment"},
		{"a backstop below the role's own ladder", checkerRole + "worker_stall_backstop_hours: {checker: 1}\n",
			"worker_stall_backstop_hours.checker (1h0m0s) is below the whole stall ladder the checker's own plugin runs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(rolesFile(t, tc.body), noEnv)
			if err == nil || !strings.HasPrefix(err.Error(), tc.want) {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

// role_config_files takes a role the deployment defines as a key, and its checks walk it as they
// walk Legion's roles: a role on claude, or an overlay every role already names, is refused. A file
// that defines no such role is refused with the text of any other name that is no Legion role, and
// a name no role holds with a list that names the roles of the deployment beside Legion's.
func TestRoleConfigFilesTakesARoleOfTheDeployment(t *testing.T) {
	cfg, err := Load(rolesFile(t, checkerRole+"role_config_files: {checker: [/etc/checker.yml]}\n"), noEnv)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.RoleConfigFiles["checker"]; len(got) != 1 || got[0] != "/etc/checker.yml" {
		t.Errorf("RoleConfigFiles[checker] = %q, want [/etc/checker.yml]", got)
	}

	for _, tc := range []struct{ name, body, want string }{
		{"an overlay without roles", "role_config_files: {checker: [/etc/checker.yml]}\n",
			`role_config_files names "checker", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller)`},
		{"an overlay of a name no role holds", checkerRole + "role_config_files: {ghost: [/etc/checker.yml]}\n",
			`role_config_files names "ghost", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller, checker)`},
		{"an overlay of the sub-owner", checkerRole + "role_config_files: {sub-owner: [/etc/checker.yml]}\n",
			`role_config_files names "sub-owner", which is not a Legion role (architect, planner, implementer, tester, reviewer, merger, controller, checker)`},
		{"an overlay of a name outside the grammar", checkerRole + "role_config_files: {Checker: [/etc/checker.yml]}\n",
			"unknown key at line 19 under role_config_files, whose name has no key's shape (" + keyShapeWords +
				"): it must be a Legion role (architect, planner, implementer, tester, reviewer, merger, controller) or a role of the deployment"},
		{"a deployment role on claude", checkerRole + "worker_backends: {checker: claude}\nrole_config_files: {checker: [/etc/checker.yml]}\n",
			"role_config_files.checker names Oh My Pi overlays, and worker_backends.checker is claude, which reads none: drop the role from one of the two"},
		{"an overlay every pane names", checkerRole + "runtime: {tmux: {pi_config_files: [/etc/checker.yml]}}\nrole_config_files: {checker: [/etc/checker.yml]}\n",
			"role_config_files.checker entry /etc/checker.yml is already every role's overlay (runtime.tmux.pi_config_files): name only what this role adds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(rolesFile(t, tc.body), noEnv)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("Load = %v, want %q", err, tc.want)
			}
		})
	}
}

// A project's `memory` overlays reach every role of a memory-group tree, so a role of the
// deployment on Claude Code, which reads no PI_CONFIG_FILES, refuses them as an issue role of
// Legion's on Claude Code does; on Oh My Pi it takes them.
func TestADeploymentRolesOverlaysAreJudgedAsAnIssueRolesAre(t *testing.T) {
	const block = "{mode: on, config_files: [/etc/x.yml]}"
	_, err := Load(writeConfigFile(t, memoryFile(block, checkerRole+"worker_backends: {checker: claude}\n")), noEnv)
	want := "projects.DEMO.memory names config_files, and worker_backends.checker is claude, which reads no PI_CONFIG_FILES: put every issue role on omp, or take the overlays out of the block"
	if err == nil || err.Error() != want {
		t.Fatalf("Load with the role on Claude Code = %v, want %q", err, want)
	}
	if _, err := Load(writeConfigFile(t, memoryFile(block, checkerRole+"worker_backends: {checker: omp}\n")), noEnv); err != nil {
		t.Fatalf("Load with the role on Oh My Pi: %v", err)
	}
}

// No role of the deployment takes a name an issue pod uses for itself (claim.PodNames): the
// launcher's own log prefix, the test database program's, the Go runtime's crash lines of the
// launcher, and the pod's own entries of its roles directory. The loader refuses each as it
// refuses Legion's own names (legionNames), and claim.IsRole refuses each, so no token, trailer or
// probe flag of it is taken. The control is the list emptied, which every row fails.
func TestNoRoleOfTheDeploymentTakesANameAnIssuePodUsesForItself(t *testing.T) {
	for _, name := range []string{"launcher", "legion-testpg", "panic", "runtime", "testpg", "workload-identity", "session-writer"} {
		t.Run(name, func(t *testing.T) {
			body := "roles: {" + name + ": {type: testing, prompt_file: checker.md}}\n"
			_, err := Load(rolesFile(t, body), noEnv)
			want := "roles." + name + " names a role of Legion's own: a deployment defines roles of its own names"
			if err == nil || err.Error() != want {
				t.Errorf("Load with a role named %s = %v, want %q", name, err, want)
			}
			if claim.IsRole(claim.Role(name)) {
				t.Errorf("claim.IsRole(%s) = true, want false: a claim of a role of that name would be taken for the pod's own", name)
			}
		})
	}
}

// A hook's `roles` and a project's `default_steps` take a role the deployment defines; a file
// that defines no such role is refused with the text of any other name no role holds, which for
// `default_steps` is the plan's own refusal of a role nobody defines, and a name outside the role
// grammar is refused by its place (roleEntryAt). The judgments of `default_steps` run once the
// whole file is read, in the order of the projects' keys, so a refusal of an earlier key comes
// first, and of two projects the one whose key sorts first is told.
func TestAHooksRolesAndDefaultStepsTakeARoleOfTheDeployment(t *testing.T) {
	const hook = "hooks: [{name: nudge, on: work_back, every: 1, roles: [checker], prompt: Look again.}]\n"
	steps := func(projects string) string {
		return strings.Replace(minimalFile, "projects:\n  DEMO: {}\n", "projects:\n"+projects, 1)
	}

	cfg, err := Load(rolesFile(t, checkerRole+hook), noEnv)
	if err != nil {
		t.Fatalf("Load of a hook of the role: %v", err)
	}
	if got := cfg.Hooks[0].Roles; len(got) != 1 || got[0] != "checker" {
		t.Errorf("Hooks[0].Roles = %v, want [checker]", got)
	}
	cfg, err = Load(writeConfigFile(t, steps("  DEMO: {default_steps: [implementer, checker, acceptance:owner]}\n")+checkerRole), noEnv)
	if err != nil {
		t.Fatalf("Load of default_steps naming the role: %v", err)
	}
	if got := cfg.Projects["DEMO"].DefaultSteps; len(got) != 3 || got[1].Role != "checker" {
		t.Errorf("DefaultSteps = %v, want [implementer checker acceptance:owner]", got)
	}
	// checker is of the type testing in this deployment, so its step attests the implementer's
	// work: the loader judges the steps against the deployment's roles, and warns of none.
	if slices.ContainsFunc(cfg.Warnings, func(line string) bool { return strings.Contains(line, "no step attests") }) {
		t.Errorf("Warnings = %q, want none about attestation when the checker is of type testing", cfg.Warnings)
	}

	for _, tc := range []struct{ name, path, want string }{
		{"a hook of the role without roles", rolesFile(t, hook),
			`hooks[0].roles names "checker", which is not a role a hook takes (planner, implementer, tester, reviewer, merger)`},
		{"a hook of a name no role holds", rolesFile(t, checkerRole+strings.Replace(hook, "[checker]", "[ghost]", 1)),
			`hooks[0].roles names "ghost", which is not a role a hook takes (planner, implementer, tester, reviewer, merger, checker)`},
		{"a hook of the controller", rolesFile(t, checkerRole+strings.Replace(hook, "[checker]", "[controller]", 1)),
			`hooks[0].roles names "controller", which is not a role a hook takes (planner, implementer, tester, reviewer, merger, checker)`},
		{"a hook of the sub-owner", rolesFile(t, checkerRole+strings.Replace(hook, "[checker]", "[sub-owner]", 1)),
			`hooks[0].roles names "sub-owner", which is not a role a hook takes (planner, implementer, tester, reviewer, merger, checker)`},
		{"a hook of a pod name", rolesFile(t, checkerRole+strings.Replace(hook, "[checker]", "[launcher]", 1)),
			`hooks[0].roles names "launcher", which is not a role a hook takes (planner, implementer, tester, reviewer, merger, checker)`},
		{"a hook of a name outside the grammar", rolesFile(t, checkerRole+strings.Replace(hook, "[checker]", "[Checker]", 1)),
			"hooks[0].roles entry 1 is outside the role grammar: a role's name is " + roleGrammarWords},
		{"default_steps of the role without roles", writeConfigFile(t, steps("  DEMO: {default_steps: [implementer, checker, reviewer, acceptance:owner]}\n")),
			"projects.DEMO.default_steps: step 2 of task default names the role checker, which neither the deployment nor the plan defines."},
		{"default_steps whose role of the deployment does implementation work after the implementer",
			writeConfigFile(t, steps("  DEMO: {default_steps: [implementer, checker, reviewer, acceptance:owner]}\n")+strings.Replace(checkerRole, "type: testing", "type: implementation", 1)),
			"projects.DEMO.default_steps: task default names checker at step 2, a step of the type implementation after the step implementer at step 1, and Legion's retro is done by the implementer in this release. This release of Legion does not carry it out yet."},
		// A role runs at most one step of a task, a role of the deployment as Legion's own.
		{"default_steps that name a role of the deployment at two steps",
			writeConfigFile(t, steps("  DEMO: {default_steps: [implementer, checker, reviewer, checker, acceptance:owner]}\n")+checkerRole),
			"projects.DEMO.default_steps: task default names the role checker at steps 2 and 4. This release of Legion does not carry it out yet."},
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
