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

const workerBackendsKey = "worker_backends"

const workerBackendRoleWords = "it must be the controller or a role's name"

var reservedRoleNames = append([]claim.Role{claim.RoleSubOwner}, claim.PodNames...)

func checkWorkerBackendRoles(backends map[claim.Role]runtime.Backend) error {
	for _, role := range slices.Sorted(maps.Keys(backends)) {
		switch {
		case role == claim.RoleController, claim.IsRole(role):
		case slices.Contains(reservedRoleNames, role):
			return fmt.Errorf("%s names %q, which Legion keeps for itself: name the controller or a role an issue's plan runs", workerBackendsKey, role)
		default:
			return fmt.Errorf("%s names %q, which is no role's name: %s", workerBackendsKey, role, roleGrammarWords)
		}
	}
	return nil
}

func checkDeploymentRoleKeys(cfg Config) error {
	if err := checkWorkerBackendRoles(cfg.WorkerBackends); err != nil {
		return err
	}
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", RoleConfigRoles); err != nil {
		return err
	}
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", RoleConfigRoles); err != nil {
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
	deployment.DefaultSteps = true
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		steps := cfg.Projects[key].DefaultSteps
		if steps == nil {
			continue
		}
		task := plan.Plan{Tasks: []plan.Task{{ID: plan.DefaultTask, Steps: steps}}}
		if refusals := plan.Refusals(task, deployment); len(refusals) > 0 {
			reasons := make([]string, len(refusals))
			for i, refusal := range refusals {
				reasons[i] = refusal.Reason
			}
			return fmt.Errorf("%s.default_steps: %s", projectField(key, cfg.Projects[key]), strings.Join(reasons, " "))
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
	var backends map[string]string
	for role, backend := range c.WorkerBackends {
		if backends == nil {
			backends = make(map[string]string, len(c.WorkerBackends))
		}
		backends[string(role)] = string(backend)
	}
	d := plan.Deployment{Roles: roles, Backends: backends, Models: c.ListedModels(), ModelsShown: c.ModelsShown(), GHDirBesideFiles: c.Runtime.Kubernetes == nil}
	if c.Runtime.Kubernetes != nil {
		d.PodSlots = true
		for _, volume := range c.Runtime.Kubernetes.Pod.Volumes {
			d.PodVolumes = append(d.PodVolumes, volume.Name)
		}
	}
	return d
}
