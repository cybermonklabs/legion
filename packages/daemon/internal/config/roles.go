package config

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	rolesKey     = "roles"
	roleTypesKey = "role_types"
)

// The two Apps a role of the deployment may name (`github_app`), the review App where the file
// names none.
const (
	RoleAppImplement = "implement"
	RoleAppReview    = "review"
)

// Role is one role of the deployment's own, `roles.<name>`: its name, its type (one of Legion's
// five or of `role_types`), its prompt file (resolved against the configuration file's directory),
// its model ("" where the file names none) and the GitHub App it names.
type Role struct {
	Name           claim.Role
	Type           plan.Type
	PromptFile     string
	Model          string
	GitHubApp      string
	promptUnshaped bool
}

// ModelShown is the role's model as a reader of the settings may print it: as written, or, where
// it holds a token's run (tokenShaped), its key `roles.<name>.model` alone. The reader takes a
// model that holds such a run (a dated model's id holds 8 digits), a credential pasted where the
// model goes among them, and `legion config check`'s line (cmd/legion's roleLine) and the state's
// settings (api's SettingsOf) print it; only the printing narrows, never what the reader takes.
func (r Role) ModelShown() string {
	if tokenShaped(r.Model) {
		return rolesKey + "." + string(r.Name) + ".model"
	}
	return r.Model
}

const roleGrammarWords = "a word of a-z, 0-9 and -, from a letter, at most 32 characters, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

func roleWordShape(word string) bool {
	return claim.IsRoleName(word) && !tokenShaped(word)
}

func roleEntryAt(key string, index int, what string) error {
	return fmt.Errorf("%s entry %d is outside the role grammar: %s %s", key, index+1, what, roleGrammarWords)
}

var builtinTypes = plan.BuiltinTypes()

var legionNames = func() []claim.Role {
	names := plan.LegionNames()
	roles := make([]claim.Role, len(names))
	for i, name := range names {
		roles[i] = claim.Role(name)
	}
	return roles
}()

func readRoles(value *yaml.Node, key string) ([]Role, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of a role's name to its block, e.g. {checker: {type: testing, prompt_file: checker.md}}", key)
	}
	if len(value.Content) == 0 {
		return nil, nil
	}
	roles := make([]Role, 0, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, block := value.Content[i], value.Content[i+1]
		name := nameNode.Value
		if nameNode.Kind != yaml.ScalarNode || !roleWordShape(name) {
			return nil, fmt.Errorf("%s names a role at line %d whose name is outside the role grammar: a role's name is %s", key, nameNode.Line, roleGrammarWords)
		}
		field := key + "." + name
		switch {
		case plan.IsLegionName(name):
			return nil, fmt.Errorf("%s names a role of Legion's own: a deployment defines roles of its own names", field)
		case slices.ContainsFunc(roles, func(r Role) bool { return string(r.Name) == name }):
			return nil, fmt.Errorf("%s names %s twice", key, name)
		}
		role, err := readRole(block, field)
		if err != nil {
			return nil, err
		}
		role.Name = claim.Role(name)
		roles = append(roles, role)
	}
	names := Config{Roles: roles}.withRoles(legionNames)
	for _, role := range roles {
		if of, ok := claim.NumberedAgentRole(string(role.Name), names); ok {
			return nil, fmt.Errorf("%s.%s is the name Legion gives a second or later agent of the role %s, so an agent of each role would hold one claim: give the role another name", key, role.Name, of)
		}
	}
	return roles, nil
}

func readRole(value *yaml.Node, field string) (Role, error) {
	if value.Kind != yaml.MappingNode {
		return Role{}, fmt.Errorf("%s must be a mapping", field)
	}
	fields, err := describedMembers(value, field, rolesKey+".<NAME>")
	if err != nil {
		return Role{}, err
	}
	role := Role{GitHubApp: RoleAppReview}
	roleType, err := requiredString(fields["type"], field+".type", ": a role of the deployment has the type of its steps")
	if err != nil {
		return Role{}, err
	}
	if !roleWordShape(roleType) {
		return Role{}, fmt.Errorf("%s.type is outside the role grammar: a type is %s", field, roleGrammarWords)
	}
	role.Type = plan.Type(roleType)
	if role.PromptFile, err = requiredString(fields["prompt_file"], field+".prompt_file", ": a role of the deployment starts with its own prompt"); err != nil {
		return Role{}, err
	}
	role.promptUnshaped = !pathShape(role.PromptFile)
	if role.Model, err = optionalString(fields["model"], field+".model"); err != nil {
		return Role{}, err
	}
	if role.Model != "" && !modelArgument(role.Model) {
		return Role{}, fmt.Errorf("%s.model begins with a hyphen or holds white space, a control character or a format character: a model is one argument of the agent's command line and is printed as written: a leading hyphen would make it an option, white space would split it, and a control or a format character would not print as written", field)
	}
	app, err := optionalString(fields["github_app"], field+".github_app")
	switch {
	case err != nil:
		return Role{}, err
	case app == RoleAppImplement && role.Type == plan.TypeReview:
		return Role{}, fmt.Errorf("%s.github_app is %s, and a role of the type %s acts as the %s App: the account that reviews a change is never the one that wrote it",
			field, RoleAppImplement, plan.TypeReview, RoleAppReview)
	case app == RoleAppImplement || app == RoleAppReview:
		role.GitHubApp = app
	case app != "" && !keyShape(app):
		return Role{}, shapelessWord(lineOf(field+".github_app", fields["github_app"]), RoleAppImplement+" or "+RoleAppReview)
	case app != "":
		return Role{}, fmt.Errorf("%s.github_app is %s, which is neither %s nor %s", field, app, RoleAppImplement, RoleAppReview)
	}
	return role, nil
}

func modelArgument(model string) bool {
	return !strings.HasPrefix(model, "-") && !strings.ContainsFunc(model, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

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

func resolveRoles(file fileConfig, configDir string, cfg *Config) error {
	cfg.RoleTypes = file.RoleTypes
	if len(file.Roles) == 0 {
		return nil
	}
	roles := slices.Clone(file.Roles)
	for i, role := range roles {
		if !slices.Contains(builtinTypes, role.Type) && !slices.Contains(cfg.RoleTypes, role.Type) {
			return fmt.Errorf("%s.%s.type is %s, which is none of %s and %s", rolesKey, role.Name, role.Type, typeList(builtinTypes), roleTypesKey)
		}
		roles[i].PromptFile = underConfig(role.PromptFile, configDir)
	}
	cfg.Roles = roles
	return nil
}

// IssueRoles are the roles of an issue the deployment defines: Legion's six (claim.Roles), in the
// order the default steps reach them, then each role of `roles`, in the file's order.
func (c Config) IssueRoles() []claim.Role {
	return c.withRoles(claim.Roles)
}

// OverlayRoles are the roles `role_config_files` and `worker_stall_backstop_hours` may name:
// Legion's (RoleConfigRoles, the controller among them), then each role of `roles`, in the
// file's order. The loader's checks of both keys walk it, and so does the daemon's boot, which
// reads each role's overlays (internal/daemon's checkRoleConfigFiles and checkPaneRoleOverlays).
func (c Config) OverlayRoles() []claim.Role {
	return c.withRoles(RoleConfigRoles)
}

func (c Config) withRoles(legion []claim.Role) []claim.Role {
	roles := slices.Clone(legion)
	for _, role := range c.Roles {
		roles = append(roles, role.Name)
	}
	return roles
}

func checkDeploymentRoleKeys(cfg Config) ([]string, error) {
	issueRoles := cfg.IssueRoles()
	if err := namedRoles(cfg.WorkerBackends, "worker_backends", "an issue role", issueRoles); err != nil {
		return nil, err
	}
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", cfg.OverlayRoles()); err != nil {
		return nil, err
	}
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", cfg.OverlayRoles()); err != nil {
		return nil, err
	}
	hookRoles := slices.DeleteFunc(issueRoles, func(role claim.Role) bool { return role == claim.RoleArchitect })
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

func typeList(types []plan.Type) string {
	words := make([]string, len(types))
	for i, t := range types {
		words[i] = string(t)
	}
	return strings.Join(words, ", ")
}

// Deployment is what a plan is judged against: the roles a step of a plan may name, Legion's own
// (plan.BuiltinRoles) and each role of `roles`, each with its type, its model ("" for Legion's
// own, which start on the default model) and its harness (BackendFor); the models a role may name
// (ListedModels), with their safe display names (ModelsShown); under the kubernetes runtime the
// names of the operator's pod volumes (runtime.kubernetes.pod.volumes), which every issue pod
// carries beside its slots' volumes; and whether the runtime keeps a claim's GitHub directory
// beside the claim's files, as tmux does (runtime.GHConfigDir) and a pod, whose directory is a
// volume of its own, does not. It names no phase for a role of the deployment: how a step runs
// is decided by its role.
func (c Config) Deployment() plan.Deployment {
	roles := plan.BuiltinRoles()
	for name, role := range roles {
		role.Backend = string(c.BackendFor(claim.Role(name)))
		roles[name] = role
	}
	for _, role := range c.Roles {
		roles[string(role.Name)] = role.Def(c.BackendFor(role.Name))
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

// Def is r's definition as a step of a plan reads it: its name, its type, its model, and backend,
// the harness it runs on (BackendFor). It is the one conversion of a role of `roles` to a
// plan.RoleDef: Deployment builds each role of the deployment with it, and so does a claim's
// resolution of its role (internal/daemon's resolveClaimRole), so a field RoleDef gains is added
// here once.
func (r Role) Def(backend runtime.Backend) plan.RoleDef {
	return plan.RoleDef{Name: string(r.Name), Type: r.Type, Model: r.Model, Backend: string(backend)}
}

// RoleOf is the role of the deployment named name, and whether `roles` defines one.
func (c Config) RoleOf(name claim.Role) (Role, bool) {
	index := slices.IndexFunc(c.Roles, func(r Role) bool { return r.Name == name })
	if index < 0 {
		return Role{}, false
	}
	return c.Roles[index], true
}
