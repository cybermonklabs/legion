// Package prompts composes the role instructions the daemon gives an OMP pane, from the role
// prompts it embeds.
package prompts

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

// roleParts are the role prompt parts, Markdown files under roles/. No line is in two parts: a
// role's text is the parts its composition joins, in order.
//
//go:embed roles/*.md
var roleParts embed.FS

// partsDir is the directory of roleParts, and the name of the snapshot directory New writes.
const partsDir = "roles"

// The parts more than one composition joins.
const (
	// commonPart is every role's.
	commonPart = "common.md"
	// podPart is every role's that works in an issue: every role but the controller.
	podPart = "pod.md"
	// architectPart is both architects', and the sub-owner's after its task's role.
	architectPart = "architect.md"
	// subOwnerPart is the sub-owner's own, last.
	subOwnerPart = "sub-owner.md"
	// controllerPart is the controller's own, before the part of how it was launched.
	controllerPart = "controller.md"
)

// Parts is the ordered role-prompt files a launch concatenates before its addressing and
// deployment-instruction fragments (runtime.ComposePrompt). The whole text rides one file that one
// --append-system-prompt names, because OMP applies only the final occurrence of that flag.
type Parts struct {
	RolePromptPaths []string
}

// Composer keeps the state-local prompt snapshots: each part (Part), and assembled, the file of
// each composition's text, its parts joined whole (assemblePrompts).
type Composer struct {
	dir       string
	assembled map[rolePromptKey]string
}

// roleVariant is which of a role's compositions a launch takes.
type roleVariant uint8

const (
	workerRole roleVariant = iota
	rootArchitect
	subOwnerRole
	terminalController
	headlessController
)

// rolePromptKey names one composition: its role, its variant, and whether its launch's repository
// role file replaces the role's own parts (Replace).
type rolePromptKey struct {
	role     claim.Role
	variant  roleVariant
	replaced bool
}

// eachPart calls visit with every role prompt part, by its path under roles/, in lexical order.
func eachPart(visit func(name string, body []byte) error) error {
	return fs.WalkDir(roleParts, partsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := roleParts.ReadFile(path)
		if err != nil {
			return err
		}
		return visit(strings.TrimPrefix(path, partsDir+"/"), body)
	})
}

// RoleReferences are the task agents and skills the shared role prompts name, each file named
// `roles/<file>`: the daemon hands these prompts to every worker, so a gate or an image probe
// resolves what they name beside the plugin's own.
func RoleReferences() promptrefs.Names {
	names := promptrefs.New()
	if err := eachPart(func(name string, body []byte) error {
		names.Text(partsDir+"/"+name, body)
		return nil
	}); err != nil {
		panic(fmt.Sprintf("prompts: read the embedded role prompts: %v", err))
	}
	return names
}

// New snapshots the role catalog for every launch. The daemon owns these files; an operator's own
// texts are the deployment `instructions`, for every agent, and `plan_guidance`, for an owner alone.
// A file already holding the current content is left as it is, so an ordinary restart changes
// nothing, and one an older daemon wrote is rewritten.
func New(stateDir string) (*Composer, error) {
	source := make(map[string][]byte)
	if err := eachPart(func(name string, body []byte) error {
		source[name] = body
		return nil
	}); err != nil {
		return nil, err
	}
	return newComposer(filepath.Join(stateDir, "prompts", partsDir), source)
}

// newComposer snapshots source, the role prompt parts by their path under roles/, into dir, each
// part's file in lexical order of the paths (syncPrompt), and assembles each composition from them
// (assemblePrompts). New gives it the embedded parts; a test gives it stand-ins.
func newComposer(dir string, source map[string][]byte) (*Composer, error) {
	c := &Composer{dir: dir}
	for _, name := range slices.Sorted(maps.Keys(source)) {
		if err := syncPrompt(filepath.Join(dir, name), source[name]); err != nil {
			return nil, err
		}
	}
	if err := c.assemblePrompts(source); err != nil {
		return nil, err
	}
	return c, nil
}

func syncPrompt(path string, body []byte) error {
	written, err := os.ReadFile(path)
	if err == nil && bytes.Equal(written, body) {
		return nil
	}
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect role prompt %s: %w", path, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create role prompt directory %s: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		return fmt.Errorf("write role prompt %s: %w", path, err)
	}
	return nil
}

// assemblePrompts writes the text of each composition Compose, ComposeReplaced, ComposeSubOwner,
// ControllerPromptPaths and ControllerReplacedPromptPaths give, its parts joined whole
// (joinParts), to composed/ under the file name of its parts (composedName), and keeps each file's
// path by its composition. Every issue role's replaced composition joins the same parts, so they
// share one file.
func (c *Composer) assemblePrompts(source map[string][]byte) error {
	c.assembled = make(map[rolePromptKey]string, 2*len(compositions)+len(subOwnerRoles)+5)
	write := func(parts []string) (string, error) {
		file := filepath.Join(c.dir, "composed", composedName(parts))
		return file, syncPrompt(file, joinParts(parts, source))
	}
	put := func(key rolePromptKey, parts []string) error {
		file, err := write(parts)
		c.assembled[key] = file
		return err
	}
	replaced, err := write(issueParts)
	if err != nil {
		return err
	}
	for _, role := range ComposedRoles() {
		c.assembled[rolePromptKey{role: role, variant: workerRole, replaced: true}] = replaced
		parts := compositions[role]
		if err := put(rolePromptKey{role: role, variant: workerRole}, append(parts(false), issueParts...)); err != nil {
			return err
		}
		if role == claim.RoleArchitect {
			if err := put(rolePromptKey{role: role, variant: rootArchitect}, append(parts(true), issueParts...)); err != nil {
				return err
			}
		}
	}
	for _, role := range subOwnerRoles {
		if err := put(rolePromptKey{role: role, variant: subOwnerRole}, subOwnerParts(role)); err != nil {
			return err
		}
	}
	for _, headless := range []bool{false, true} {
		variant, launch := controllerVariant(headless), controllerLaunchPart(headless)
		if err := put(rolePromptKey{role: claim.RoleController, variant: variant}, []string{controllerPart, commonPart, launch}); err != nil {
			return err
		}
		if err := put(rolePromptKey{role: claim.RoleController, variant: variant, replaced: true}, []string{commonPart, launch}); err != nil {
			return err
		}
	}
	return nil
}

// joinParts is the text of a composition: each of its parts' files whole, in the order of parts,
// with one newline between two of them. Every part ends with one newline, so two parts meet at one
// blank line. No heading of a part is read.
func joinParts(parts []string, source map[string][]byte) []byte {
	texts := make([][]byte, len(parts))
	for i, part := range parts {
		texts[i] = source[part]
	}
	return bytes.Join(texts, []byte("\n"))
}

// composedName is the name of the file of the composition that joins parts: their names without
// `.md`, in order, joined by `+`.
func composedName(parts []string) string {
	var name strings.Builder
	for i, part := range parts {
		if i > 0 {
			name.WriteByte('+')
		}
		name.WriteString(strings.TrimSuffix(part, ".md"))
	}
	name.WriteString(".md")
	return name.String()
}

// ControllerPromptPaths returns the assembled file for the selected controller launch.
// The daemon supervises a headless pod or tmux pane. An operator starts an interactive
// controller in their terminal with `legion controller start`.
func (c *Composer) ControllerPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	return c.prompt(rolePromptKey{role: claim.RoleController, variant: controllerVariant(headless)}).RolePromptPaths, nil
}

// ControllerReplacedPromptPaths is ControllerPromptPaths for a controller whose repository's role
// file says `mode: replace` (RepositoryRole): the file takes the place of the controller's own
// part, and the launch keeps the common part and the part that says how it runs.
func (c *Composer) ControllerReplacedPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	return c.prompt(rolePromptKey{role: claim.RoleController, variant: controllerVariant(headless), replaced: true}).RolePromptPaths, nil
}

// controllerVariant is the controller's composition for its launch: the daemon's headless one, or
// the operator's in a terminal.
func controllerVariant(headless bool) roleVariant {
	if headless {
		return headlessController
	}
	return terminalController
}

// controllerLaunchPart is the part that says how the controller runs: headless where the daemon
// launched it, or in the operator's terminal.
func controllerLaunchPart(headless bool) string {
	if headless {
		return "controller-headless.md"
	}
	return "controller-interactive.md"
}

// Part returns a snapshot path for an extra backend instruction file.
func (c *Composer) Part(name string) string {
	return filepath.Join(c.dir, name)
}

// compositions are the parts Compose joins for each role it takes, before the part of every role
// in an issue and every role's part (issueParts), so each prompt opens with its role's job. isRoot
// changes the architect's alone. It is the one list of those roles: ComposedRoles lists its roles,
// so a role added here is composed and listed with no second edit.
var compositions = map[claim.Role]func(isRoot bool) []string{
	claim.RoleArchitect: func(isRoot bool) []string {
		if isRoot {
			return []string{architectPart, "architect-root.md"}
		}
		return []string{architectPart, "architect-child.md"}
	},
	claim.RolePlanner:     ownPart(claim.RolePlanner),
	claim.RoleImplementer: ownPart(claim.RoleImplementer),
	claim.RoleTester:      ownPart(claim.RoleTester),
	claim.RoleReviewer:    ownPart(claim.RoleReviewer),
	claim.RoleMerger:      ownPart(claim.RoleMerger),
}

// issueParts are the parts every role in an issue joins after its own: pod guidance, then shared
// guidance. They hold the role's task rules, its handoff and its `legion` operations, so they are
// what a launch keeps of Legion's text where its repository's role file replaces the role's own
// parts (ComposeReplaced).
var issueParts = []string{podPart, commonPart}

// ownPart is the composition of a phase worker: its own part, `<role>.md`.
func ownPart(role claim.Role) func(bool) []string {
	own := string(role) + ".md"
	return func(bool) []string { return []string{own} }
}

// ComposedRoles are the roles Compose takes, in lexical order.
func ComposedRoles() []claim.Role {
	return slices.Sorted(maps.Keys(compositions))
}

// Compose returns the assembled prompt for the role. An owner's composition is the compositions
// row of claim.RoleArchitect, the role claim.OwnsPlan names. The runtime appends addressing, an
// owner's plan guidance and the deployment instructions.
func (c *Composer) Compose(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	return c.prompt(rolePromptKey{role: role, variant: composedVariant(role, isRoot)}), nil
}

// ComposeReplaced is Compose for a launch whose repository's role file says `mode: replace`
// (RepositoryRole): the file takes the place of the role's own parts, an architect's both, and the
// launch keeps the parts of every role in an issue (issueParts), which tell the role its task, its
// handoff and its `legion` operations.
func (c *Composer) ComposeReplaced(role claim.Role) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	return c.prompt(rolePromptKey{role: role, variant: workerRole, replaced: true}), nil
}

// composedVariant is the composition Compose takes for role: the root architect's for an architect
// on its tree's root, and the role's own otherwise.
func composedVariant(role claim.Role, isRoot bool) roleVariant {
	if role == claim.RoleArchitect && isRoot {
		return rootArchitect
	}
	return workerRole
}

// subOwnerRoles are the roles the `owner` of a task can name for its sub-owner, each a role of
// compositions: the one list of them, which ComposeSubOwner composes and its refusal names. A role
// added to compositions is no sub-owner's role until it is added here too.
var subOwnerRoles = []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

// ComposeSubOwner returns the assembled prompt for a sub-owner of the named task role.
// It includes the task role and architect material as context. It includes neither of
// the architect's issue variants. An unsupported role returns the allowed roles.
func (c *Composer) ComposeSubOwner(role claim.Role) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose sub-owner prompt: nil composer")
	}
	if _, composable := compositions[role]; !composable || !slices.Contains(subOwnerRoles, role) {
		names := make([]string, len(subOwnerRoles))
		for i, subOwner := range subOwnerRoles {
			names[i] = string(subOwner)
		}
		return Parts{}, fmt.Errorf("compose sub-owner prompt: role %q has no sub-owner's prompt; a sub-owner's role is %s or %s",
			role, strings.Join(names[:len(names)-1], ", "), names[len(names)-1])
	}
	return c.prompt(rolePromptKey{role: role, variant: subOwnerRole}), nil
}

func subOwnerParts(role claim.Role) []string {
	var parts []string
	if role != claim.RoleArchitect {
		parts = ownPart(role)(false)
	}
	return slices.Concat(parts, []string{architectPart, subOwnerPart}, issueParts)
}

func (c *Composer) prompt(key rolePromptKey) Parts {
	return Parts{RolePromptPaths: []string{c.assembled[key]}}
}

// ComposeStep puts a deployment-defined role's prompt between the shared pod and common guidance.
// The runtime adds addressing and deployment instructions.
func (c *Composer) ComposeStep(promptFile string) Parts {
	return Parts{RolePromptPaths: []string{c.Part(podPart), promptFile, c.Part(commonPart)}}
}
