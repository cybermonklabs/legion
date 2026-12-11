package config

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// rolesKey and roleTypesKey are the two top-level keys a deployment defines roles of its own with.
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
	Name       claim.Role
	Type       plan.Type
	PromptFile string
	Model      string
	GitHubApp  string
	// promptUnshaped is whether the file writes prompt_file in no path's shape (pathShape), so a
	// refusal of the file names the key and never the path (ReadRolePrompt). It is judged on the
	// path as written, before resolveRoles joins it to the file's directory, which is no value of
	// the operator's.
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

// roleGrammarWords is the role grammar as a refusal states it: what roleWordShape takes.
const roleGrammarWords = "a word of a-z, 0-9 and -, from a letter, at most 32 characters, with no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits"

// roleWordShape reports whether a reader of a role's name or of a type may name word as written:
// a word of the role grammar (claim.IsRoleName, at most 32 characters) that holds no token's run
// (tokenShaped). The grammar is the guard against a credential pasted where a name goes: a token
// holding an upper-case letter, a "_", a "/", a "+" or a "=", as a `ghp_…`, an `sk-ant-…` or a
// base64 token does, or longer than 32 characters, falls outside it, whatever runs it holds;
// tokenShaped then refuses the lower-case token that fits it, such as a 32-hex API key that
// starts with a letter. The readers of `roles`, a role's type, `role_types`, a project's
// `default_steps`, a hook's `roles` and an experiment's `roles` refuse any other word by its line,
// its place in its list (roleEntryAt) or its field, never as written, and state roleGrammarWords;
// a word of this shape that is no role, a name of Legion's own or a name given twice is named.
// The three role-keyed settings (`worker_backends`, `role_config_files` and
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

// builtinTypes are Legion's five types of a step, in the order a refusal lists them.
var builtinTypes = []plan.Type{plan.TypeDesign, plan.TypePlanning, plan.TypeImplementation, plan.TypeTesting, plan.TypeReview}

// legionNames are the names Legion gives roles of its own, which no role of the deployment takes,
// as and in the order plan.LegionNames lists them, whose doc names each part. readRoles refuses
// each of them (plan.IsLegionName), as plan.Validate refuses each as the name of a role of a plan,
// and the key table lists them (codeWords).
var legionNames = func() []claim.Role {
	names := plan.LegionNames()
	roles := make([]claim.Role, len(names))
	for i, name := range names {
		roles[i] = claim.Role(name)
	}
	return roles
}()

// readRoles is `roles`: a mapping of a role's name to its block, read in the file's order. A name
// outside the role grammar (roleWordShape: one holding an upper-case letter, a "_" or a token's
// run, or longer than Dispatch's step record takes) is refused by its line alone, since it can be
// a credential pasted where a name goes; a name of Legion's own or named twice is refused naming
// it. The block's type is held to the grammar as it is read (readRole), and to Legion's five and
// `role_types` in resolveRoles, once `role_types` is read too, wherever the file names it. Once
// every name is read, a name that is the name Legion gives a second or later agent of another role
// (claim.NumberedAgentRole), Legion's or one of `roles` before or after it, is refused naming
// both: an agent of each role would hold one claim token, and so one slot and one session.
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

// readRole is one role's block: its `type` and its `prompt_file`, which it must name, and its
// optional `model` and `github_app`. A type outside the role grammar (roleWordShape) is refused by
// its field alone, never as written, and so is a `github_app` of no key's shape, by its field and
// line (shapelessWord), since the reader takes any word there, and a `model` that is no one
// argument of the agent's command line (modelArgument). A role of the type review acts as the
// review App: the account that reviews a change is never the one that wrote it, a review step's
// fail counts a review round, and GitHub refuses an approval from a pull request's author.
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

// modelArgument reports whether model may stand as one argument of the agent's command line, as a
// launch passes it after `--model`: it does not begin with "-", which the command would read as an
// option of its own (`--resume=…`), and holds no white space, no control character, NUL among them,
// and no format character, such as U+202E, which turns the text after it around where the model is
// printed (unicode.IsSpace, unicode.IsControl, unicode.Cf). A role's model that is not is refused
// by its key alone, never as written (readRole), and an entry of `models` by its key and index,
// its value quoted only where it holds no token-shaped run (modelEntryNamed, readModels); the
// reader takes every other word there, a token among them.
func modelArgument(model string) bool {
	return !strings.HasPrefix(model, "-") && !strings.ContainsFunc(model, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
	})
}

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

// resolveRoles settles `roles` and `role_types` onto cfg: each role's type must be one of Legion's
// five or of `role_types`, and its prompt_file is resolved against the directory of the file that
// set it, as a hook's is (underConfig), and kept as a path.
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

// withRoles is legion's roles followed by each role of `roles`, in the file's order, as a list of
// its own.
func (c Config) withRoles(legion []claim.Role) []claim.Role {
	roles := slices.Clone(legion)
	for _, role := range c.Roles {
		roles = append(roles, role.Name)
	}
	return roles
}

// checkDeploymentRoleKeys is the one check across keys of the names a role-keyed setting takes:
// each key's reader takes any name of a key's shape or of the role grammar (nameShape), and a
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
	}
	if err := namedRoles(cfg.RoleConfigFiles, "role_config_files", "a Legion role", cfg.OverlayRoles()); err != nil {
		return err
	}
	if err := namedRoles(cfg.WorkerStallBackstops, stallBackstopKey, "a Legion role", cfg.OverlayRoles()); err != nil {
		return err
	}
	// readHookRoles refuses the architect, so a hook takes every other role of an issue.
	hookRoles := slices.DeleteFunc(issueRoles, func(role claim.Role) bool { return role == claim.RoleArchitect })
	for index, hook := range cfg.Hooks {
		for _, role := range hook.Roles {
			if !slices.Contains(hookRoles, role) {
				return fmt.Errorf("%s[%d].roles names %q, which is not a role a hook takes (%s)", hooksKey, index, role, runtime.JoinRoles(hookRoles))
			}
		}
	}
	return checkDefaultSteps(cfg)
}

// checkDefaultSteps holds each project's `default_steps` to the checks a plan of the one task
// `default` with those steps passes against the deployment's roles, Legion's and those of `roles`
// (plan.Refusals: plan.Supported, then plan.Validate), so the steps a task with none runs are
// steps this release carries out. The projects are judged in the order of their keys, and a
// refusal names the key, then gives every reason of both checks.
func checkDefaultSteps(cfg Config) error {
	deployment := cfg.Deployment()
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		steps := cfg.Projects[key].DefaultSteps
		if steps == nil {
			continue
		}
		task := plan.Plan{Tasks: []plan.Task{{ID: plan.DefaultTask, Steps: steps}}}
		refusals := plan.Refusals(task, deployment)
		if len(refusals) == 0 {
			continue
		}
		reasons := make([]string, len(refusals))
		for i, refusal := range refusals {
			reasons[i] = refusal.Reason
		}
		return fmt.Errorf("%s.default_steps: %s", projectField(key, cfg.Projects[key]), strings.Join(reasons, " "))
	}
	return nil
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

// typeList is types as a refusal lists them: comma-separated, in order.
func typeList(types []plan.Type) string {
	words := make([]string, len(types))
	for i, t := range types {
		words[i] = string(t)
	}
	return strings.Join(words, ", ")
}

// checkNumberedAgentSettings reserves every numbered agent's slot volumes under pod runtimes
// and its adjacent GitHub directory under tmux, even when no deployment role has that name:
// an issue's plan can define the role later, and a single step can need a numbered agent.
func checkNumberedAgentSettings(cfg Config) error {
	if cfg.Runtime.Kubernetes != nil {
		for i, volume := range cfg.Runtime.Kubernetes.Pod.Volumes {
			for _, prefix := range claim.SlotVolumePrefixes {
				agent, ok := strings.CutPrefix(volume.Name, prefix+"-")
				if !ok || !claim.IsNumberedAgentName(agent) {
					continue
				}
				field := fmt.Sprintf("%s.volumes[%d].name", podKey, i)
				namedAgent := "agent"
				// The known slot prefix can make a volume longer than the role grammar permits.
				// Print both names only when the agent fits that grammar and holds no token's run.
				if roleWordShape(agent) {
					field += " " + strconv.Quote(volume.Name)
					namedAgent += " " + strconv.Quote(agent)
				}
				return fmt.Errorf("%s is a slot volume for the numbered %s; Kubernetes refuses a pod with two volumes of one name: rename the volume",
					field, namedAgent)
			}
		}
	} else {
		for _, role := range cfg.Roles {
			agent, ok := strings.CutSuffix(string(role.Name), claim.GHDirSuffix)
			if ok && claim.IsNumberedAgentName(agent) {
				return fmt.Errorf("%s.%s is the name of the GitHub directory the tmux runtime keeps for the numbered agent %s beside its files: give the role another name",
					rolesKey, role.Name, agent)
			}
		}
	}
	return nil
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
