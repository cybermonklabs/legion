package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/taskgraph"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

const roleTypesKey = "role_types"

const roleGrammarWords = "a word of a-z, 0-9 and -, from a letter, at most 32 characters, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

func roleWordShape(word string) bool {
	return claim.IsRoleName(word) && !tokenShaped(word)
}

func roleEntryAt(key string, index int, what string) error {
	return fmt.Errorf("%s entry %d is outside the role grammar: %s %s", key, index+1, what, roleGrammarWords)
}

var builtinTypes = plan.BuiltinTypes()

func readRoleTypes(value *yaml.Node, key string) ([]plan.Type, error) {
	words, err := readStrings(value, key)
	if err != nil || len(words) == 0 {
		return nil, err
	}
	types := make([]plan.Type, 0, len(words))
	for index, word := range words {
		if !roleWordShape(word) {
			return nil, roleEntryAt(key, index, "a type is")
		}
		roleType := plan.Type(word)
		switch {
		case slices.Contains(builtinTypes, roleType):
			return nil, fmt.Errorf("%s names %s, which is one of Legion's five types", key, word)
		case slices.Contains(types, roleType):
			return nil, fmt.Errorf("%s names %s twice", key, word)
		}
		types = append(types, roleType)
	}
	return types, nil
}

func checkDeploymentRoleKeys(cfg Config) error {
	if err := namedRoles(cfg.WorkerBackends, "worker_backends", "a Legion role", claim.RolesByCommand); err != nil {
		return err
	}
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", RoleConfigRoles); err != nil {
		return err
	}
	hookRoles := slices.DeleteFunc(slices.Clone(claim.Roles), func(role claim.Role) bool { return role == claim.RoleArchitect })
	for index, hook := range cfg.Hooks {
		for _, role := range hook.Roles {
			if !slices.Contains(hookRoles, role) {
				return fmt.Errorf("%s[%d].roles names %q, which is not a role a hook takes (%s)", hooksKey, index, role, runtime.JoinRoles(hookRoles))
			}
		}
	}
	return checkDefaultSteps(cfg)
}

func checkDefaultSteps(cfg Config) error {
	deployment := cfg.Deployment()
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		project := cfg.Projects[key]
		field := projectField(key, project) + ".default_steps"
		if project.DefaultSteps != nil {
			if refusals := plan.DefaultStepRefusals(project.DefaultSteps, deployment); len(refusals) > 0 {
				reasons := make([]string, len(refusals))
				for i, refusal := range refusals {
					reasons[i] = refusal.Reason
				}
				return fmt.Errorf("%s: %s", field, strings.Join(reasons, " "))
			}
		}
	}
	return nil
}

func checkDefaultStepAttestations(cfg *Config, purpose loadPurpose) error {
	if purpose != loadRuntime && purpose != loadConfigCheck {
		return nil
	}
	deployment := cfg.Deployment()
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		project := cfg.Projects[key]
		graph := taskgraph.DefaultGraph(project.DefaultTaskRoles(deployment), false, false)
		if err := DefaultTaskAttestationError(graph); err != nil {
			refusal := fmt.Errorf("%s.default_steps: %w", projectField(key, project), err)
			if purpose == loadConfigCheck {
				return refusal
			}
			cfg.Warnings = append(cfg.Warnings, refusal.Error())
		}
	}
	return nil
}

// DefaultTaskRoles returns the roles for the project's generated default plan.
func (p Project) DefaultTaskRoles(deployment plan.Deployment) []taskgraph.Role {
	steps := p.RunsByDefault()
	roles := make([]taskgraph.Role, 0, len(steps))
	for _, step := range steps {
		role := deployment.Roles[step.Role]
		together := step.Together || p.DefaultSteps == nil && step.Role == "reviewer"
		roles = append(roles, taskgraph.Role{
			Name: step.Role, Agent: step.Key, Type: string(role.Type), Model: role.Model, Together: together,
		})
	}
	return roles
}

// DefaultTaskAttestationError names the first production task without a check.
func DefaultTaskAttestationError(graph []taskgraph.Task) error {
	attested := make(map[string]bool)
	for _, task := range graph {
		for _, target := range task.Attests {
			attested[target] = true
		}
	}
	for _, task := range graph {
		switch task.Role.Type {
		case string(plan.TypeImplementation), "joining":
			if !attested[task.ID] {
				return fmt.Errorf("no task checks %s. Add a task whose attests names %s.", task.ID, task.ID)
			}
		}
	}
	return nil
}

func namedRoles[V any](named map[claim.Role]V, key, what string, roles []claim.Role) error {
	for _, role := range slices.Sorted(maps.Keys(named)) {
		if !slices.Contains(roles, role) {
			return fmt.Errorf("%s names %q, which is not %s (%s)", key, role, what, runtime.JoinRoles(roles))
		}
	}
	return nil
}

func (c Config) Deployment() plan.Deployment {
	roles := plan.BuiltinRoles()
	for name, role := range roles {
		role.Backend = string(c.BackendFor(claim.Role(name)))
		roles[name] = role
	}
	d := plan.Deployment{Roles: roles, Models: c.ListedModels(), ModelsShown: c.ModelsShown(), GHDirBesideFiles: c.Runtime.Kubernetes == nil}
	if c.Runtime.Kubernetes != nil {
		d.PodSlots = true
		for _, volume := range c.Runtime.Kubernetes.Pod.Volumes {
			d.PodVolumes = append(d.PodVolumes, volume.Name)
		}
	}
	return d
}
