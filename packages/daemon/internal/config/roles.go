package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func checkDeploymentRoleKeys(cfg Config) ([]string, error) {
	if err := namedRoles(cfg.WorkerBackends, "worker_backends", "an issue role", claim.Roles); err != nil {
		return nil, err
	}
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", RoleConfigRoles); err != nil {
		return nil, err
	}
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", RoleConfigRoles); err != nil {
		return nil, err
	}
	hookRoles := slices.DeleteFunc(slices.Clone(claim.Roles), func(role claim.Role) bool { return role == claim.RoleArchitect })
	for index, hook := range cfg.Hooks {
		for _, role := range hook.Roles {
			if !slices.Contains(hookRoles, role) {
				return nil, fmt.Errorf("%s[%d].roles names %q, which is not a role a hook takes (%s)", hooksKey, index, role, runtime.JoinRoles(hookRoles))
			}
		}
	}
	return checkDefaultSteps(cfg)
}

func checkDefaultSteps(cfg Config) ([]string, error) {
	deployment := cfg.Deployment()
	deployment.DefaultSteps = true
	var warnings []string
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		steps := cfg.Projects[key].DefaultSteps
		if steps == nil {
			continue
		}
		field := projectField(key, cfg.Projects[key])
		task := plan.Plan{Tasks: []plan.Task{{ID: plan.DefaultTask, Steps: steps}}}
		if refusals := plan.Refusals(task, deployment); len(refusals) > 0 {
			reasons := make([]string, len(refusals))
			for i, refusal := range refusals {
				reasons[i] = refusal.Reason
			}
			return nil, fmt.Errorf("%s.default_steps: %s", field, strings.Join(reasons, " "))
		}
		if len(plan.Unattested(task, deployment)) > 0 {
			warnings = append(warnings, field+".default_steps: no step attests the work of the task default: add a tester or reviewer step after the last step of the type implementation. "+
				"A later release refuses these default steps.")
		}
	}
	return warnings, nil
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
