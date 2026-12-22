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

// roleTypesKey is the top-level key a deployment adds types of a step to Legion's five with.
const roleTypesKey = "role_types"

// roleGrammarWords is the role grammar as a refusal states it: what roleWordShape takes.
const roleGrammarWords = "a word of a-z, 0-9 and -, from a letter, at most 32 characters, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

// roleWordShape reports whether a reader of a role's name or of a type may name word as written:
// a word of the role grammar (claim.IsRoleName, at most 32 characters) that holds no token's run
// (tokenShaped). The grammar is the guard against a credential pasted where a name goes: a token
// holding an upper-case letter, a "_", a "/", a "+" or a "=", as a `ghp_…`, an `sk-ant-…` or a
// base64 token does, or longer than 32 characters, falls outside it, whatever runs it holds;
// tokenShaped then refuses the lower-case token that fits it, such as a 32-hex API key that
// starts with a letter. The readers of `role_types`, a project's `default_steps`, a hook's `roles`
// and an experiment's `roles` refuse any other word by its place in its list (roleEntryAt), never
// as written, and state roleGrammarWords; a word of this shape that is no role, or a name given
// twice, is named. The three role-keyed settings (`worker_backends`, `role_config_files` and
// `worker_stall_backstop_hours`) refuse by its line a name that fits neither this shape nor a
// key's (nameShape), and leave every other name to checkDeploymentRoleKeys.
func roleWordShape(word string) bool {
	return claim.IsRoleName(word) && !tokenShaped(word)
}

// roleEntryAt is the refusal of the entry at index (from 0) of the list key whose word no
// roleWordShape takes: its place, never its text, then what the entry must be (what: `a type
// is`, `a role's name is`), as the role grammar. It is the one refusal of such an entry in every
// list of roles' names or of types: `role_types`, a project's `default_steps`, a hook's `roles`
// and an experiment's `roles`.
func roleEntryAt(key string, index int, what string) error {
	return fmt.Errorf("%s entry %d is outside the role grammar: %s %s", key, index+1, what, roleGrammarWords)
}

// builtinTypes are Legion's five types of a step, in the order a refusal lists them
// (plan.BuiltinTypes).
var builtinTypes = plan.BuiltinTypes()

// readRoleTypes is `role_types`: the types of a step the deployment adds to Legion's five, each a
// word of the role grammar Dispatch's step record takes (roleWordShape), none of the five and none
// named twice. A word outside the grammar is refused by its place alone (roleEntryAt), never as
// written; one of the five or one named twice is named.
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

// checkDeploymentRoleKeys is the one check across keys of the names a role-keyed setting takes:
// each key's reader takes any name of a key's shape or of the role grammar (nameShape), and a
<<<<<<< HEAD
// hook's reader any name of the role grammar other than the architect (readHookRoles), since
// `roles` may be read after it, and this check, run once every key it judges is set, refuses a
// name that is neither one of Legion's roles for that key nor a role of `roles`, listing both. It
// is the one refusal of such a name. Its keys: `worker_backends`, `role_config_files`,
// `worker_stall_backstop_hours` and each hook's `roles`. Then it judges each project's
// `default_steps`, which readDefaultSteps only parses, in the order of the projects' keys, and
// answers the warnings that check gives (checkDefaultSteps).
func checkDeploymentRoleKeys(cfg Config) ([]string, error) {
	issueRoles := cfg.IssueRoles()
	if err := namedRoles(cfg.WorkerBackends, "worker_backends", "an issue role", issueRoles); err != nil {
		return nil, err
||||||| merged common ancestors
// hook's reader any name of the role grammar other than the architect (readHookRoles), since
// `roles` may be read after it, and this check, run once every key it judges is set, refuses a
// name that is neither one of Legion's roles for that key nor a role of `roles`, listing both. It
// is the one refusal of such a name. Its keys: `worker_backends`, `role_config_files`,
// `worker_stall_backstop_hours` and each hook's `roles`. Then it judges each project's
// `default_steps`, which readDefaultSteps only parses, in the order of the projects' keys
// (checkDefaultSteps).
func checkDeploymentRoleKeys(cfg Config) error {
	issueRoles := cfg.IssueRoles()
	if err := namedRoles(cfg.WorkerBackends, "worker_backends", "an issue role", issueRoles); err != nil {
		return err
=======
// hook's reader any name of the role grammar other than the architect (readHookRoles), and this
// check, run once every key it judges is set, refuses a name that is none of Legion's roles for
// that key, listing them. It is the one refusal of such a name. Its keys: `worker_backends`,
// `role_config_files`, `worker_stall_backstop_hours` and each hook's `roles`. Then it judges each
// project's `default_steps`, which readDefaultSteps only parses, in the order of the projects'
// keys (checkDefaultSteps).
func checkDeploymentRoleKeys(cfg Config) error {
	if err := namedRoles(cfg.WorkerBackends, "worker_backends", "an issue role", claim.Roles); err != nil {
		return err
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	}
<<<<<<< HEAD
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", cfg.OverlayRoles()); err != nil {
		return nil, err
||||||| merged common ancestors
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", cfg.OverlayRoles()); err != nil {
		return err
=======
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", RoleConfigRoles); err != nil {
		return err
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	}
<<<<<<< HEAD
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", cfg.OverlayRoles()); err != nil {
		return nil, err
||||||| merged common ancestors
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", cfg.OverlayRoles()); err != nil {
		return err
=======
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", RoleConfigRoles); err != nil {
		return err
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	}
	// readHookRoles refuses the architect, so a hook takes every other role of an issue.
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

// checkDefaultSteps holds each project's `default_steps` to the checks a plan of the one task
<<<<<<< HEAD
// `default` with those steps passes against the deployment's roles, Legion's and those of `roles`
// (plan.Refusals: plan.Supported, then plan.Validate), so the steps a task with none runs are
// steps this release carries out. The projects are judged in the order of their keys, and a
// refusal names the key, then gives every reason of both checks. Steps it takes that leave the
// task with a step of the type implementation that no step attests (plan.Unattested) give one
// warning line naming the key, which boot logs and `legion config check` prints (Config.Warnings):
// this release takes such steps, so a deployment learns what a release that refuses them would
// refuse before it does. The line names only a step to add after the last step of the type
// implementation, since a task that needs `default` is no fix a list of steps can hold. A refusal
// gives no warnings.
func checkDefaultSteps(cfg Config) ([]string, error) {
||||||| merged common ancestors
// `default` with those steps passes against the deployment's roles, Legion's and those of `roles`
// (plan.Refusals: plan.Supported, then plan.Validate), so the steps a task with none runs are
// steps this release carries out. The projects are judged in the order of their keys, and a
// refusal names the key, then gives every reason of both checks.
func checkDefaultSteps(cfg Config) error {
=======
// `default` with those steps passes against Legion's roles (plan.Refusals: plan.Supported, then
// plan.Validate, judged as default steps, plan.Deployment.DefaultSteps), so the steps a task with
// none runs are steps this release carries out. The projects are judged in the order of their
// keys, and a refusal names the key, then gives every reason of both checks.
func checkDefaultSteps(cfg Config) error {
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
	deployment := cfg.Deployment()
<<<<<<< HEAD
	var warnings []string
||||||| merged common ancestors
=======
	deployment.DefaultSteps = true
>>>>>>> b1118023d0dfbe5caf20db192dcf60da7b524cf3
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

// namedRoles refuses the first role in name order that key names and roles does not hold, as the
// key's reader words a name that is not what (`an issue role`, `a Legion role`) and listing roles.
func namedRoles[V any](named map[claim.Role]V, key, what string, roles []claim.Role) error {
	for _, role := range slices.Sorted(maps.Keys(named)) {
		if !slices.Contains(roles, role) {
			return fmt.Errorf("%s names %q, which is not %s (%s)", key, role, what, runtime.JoinRoles(roles))
		}
	}
	return nil
}

// Deployment is what a plan is judged against: the roles a step of a plan may name, Legion's own
// (plan.BuiltinRoles), each with its type and its harness (BackendFor); the models a role may name
// (ListedModels), with their safe display names
// (ModelsShown); under the kubernetes runtime the names of the operator's pod volumes
// (runtime.kubernetes.pod.volumes), which every issue pod carries beside its slots' volumes; and
// whether the runtime keeps a claim's GitHub directory beside the claim's files, as tmux does
// (runtime.GHConfigDir) and a pod, whose directory is a volume of its own, does not. A role an
// issue's plan defines is added by the reader of that plan (plan.RolesOf).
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
