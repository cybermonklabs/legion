// Package prompts composes the role instructions the daemon gives an agent, from the role
// prompt parts it embeds.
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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

// roleParts are the role prompt parts, Markdown files under roles/. No line is in two parts: a
// role's text is the parts its composition joins, in order. The parts under roles/core/ are also
// fetched by path, from the default branch, by sjawhar/dotfiles' `sdd` skill, which joins them with
// roles/mechanics/interactive.md for a subagent of an interactive coordinator. So they hold no
// daemon mechanics, and they keep their paths. The daemon never composes roles/mechanics/, so it
// embeds none of it.
//
//go:embed roles/*.md roles/core/*.md
var roleParts embed.FS

// partsDir is the directory of roleParts, and the name of the snapshot directory New writes.
const partsDir = "roles"

// The parts more than one composition joins.
const (
	// commonPart is every role's.
	commonPart = "core/common.md"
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
// --append-system-prompt names, because Oh My Pi applies only the final occurrence of that flag.
type Parts struct {
	RolePromptPaths []string
}

// Composer keeps the state-local prompt snapshots: assembled, each composition's whole text, and
// legion, the Working with Legion section alone of each composition whose launch reads its
// repository's role file (WorkingWithLegion, ControllerWorkingWithLegion).
type Composer struct {
	dir       string
	assembled map[rolePromptKey]string
	legion    map[rolePromptKey]string
	legacy    *legacyComposer
}

// eachPart calls visit with every role prompt part, by its path under roles/, in lexical order.
func eachPart(visit func(name string, body []byte) error) error {
	return fs.WalkDir(roleParts, partsDir, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		body, err := roleParts.ReadFile(file)
		if err != nil {
			return err
		}
		return visit(strings.TrimPrefix(file, partsDir+"/"), body)
	})
}

// RoleReferences are the task agents and skills the role prompt parts name, each file named
// `roles/<path>`, or `legacy/<path>` for the legacy catalog: the daemon hands these prompts to
// every worker, so a gate or an image probe resolves what they name beside the plugin's own.
func RoleReferences() promptrefs.Names {
	names := promptrefs.New()
	if err := eachPart(func(name string, body []byte) error {
		names.Text(partsDir+"/"+name, body)
		return nil
	}); err != nil {
		panic(fmt.Sprintf("prompts: read the embedded role prompts: %v", err))
	}
	names.Merge(legacyReferences())
	return names
}

// New snapshots the selected role catalog. Omission and explicit legacy preserve the legacy
// catalog's roles. Each profile has its own snapshots, so changing the setting in either direction
// is reversible.
func New(stateDir string, profiles ...config.RoleProfile) (*Composer, error) {
	profile := config.RoleProfileLegacy
	if len(profiles) > 1 {
		return nil, fmt.Errorf("role prompt: expected one profile")
	}
	if len(profiles) == 1 {
		profile = config.RoleProfile(profiles[0].Word())
	}
	if profile == config.RoleProfileLegacy {
		legacy, err := newLegacy(stateDir)
		if err != nil {
			return nil, err
		}
		return &Composer{legacy: legacy}, nil
	}
	if profile != config.RoleProfileRebuilt {
		return nil, fmt.Errorf("role prompt: unsupported profile %q", profile)
	}
	dir := filepath.Join(stateDir, "prompts", partsDir)
	c := &Composer{dir: dir}
	source := make(map[string][]byte)
	if err := eachPart(func(name string, body []byte) error {
		source[name] = body
		return syncPrompt(filepath.Join(dir, name), body)
	}); err != nil {
		return nil, err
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

// ControllerPromptPaths returns the assembled file for the selected controller launch.
// The daemon supervises a headless pod or tmux pane. An operator starts an interactive
// controller in their terminal with `legion controller start`.
func (c *Composer) ControllerPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	if c.legacy != nil {
		return c.legacy.controller(headless), nil
	}
	return c.prompt(claim.RoleController, controllerVariant(headless)).RolePromptPaths, nil
}

// ControllerWorkingWithLegion is ControllerPromptPaths' text cut to its `Working with Legion`
// section, under its title: what the controller keeps of Legion's role text where its repository's
// role file says `mode: replace` (RepositoryRole). The legacy profile reads no repository role
// file, so it has no such text.
func (c *Composer) ControllerWorkingWithLegion(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	if c.legacy != nil {
		return nil, fmt.Errorf("controller role prompt: the legacy profile reads no repository role file, so no file takes the place of its role text")
	}
	return []string{c.legion[rolePromptKey{claim.RoleController, controllerVariant(headless)}]}, nil
}

// controllerVariant is the controller's composition for its launch: the daemon's headless one, or
// the operator's in a terminal.
func controllerVariant(headless bool) roleVariant {
	if headless {
		return headlessController
	}
	return terminalController
}

// Part returns a snapshot path for an extra backend instruction file.
func (c *Composer) Part(name string) string {
	if c.legacy != nil {
		return filepath.Join(c.legacy.goDir, name)
	}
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

// issueParts adds pod guidance and shared guidance to an issue role's sections.
var issueParts = []string{podPart, commonPart}

// coreRoles are the roles whose own part has a craft part, `core/<role>.md`, that an interactive
// coordinator's subagent also composes, before the part that holds their work with Legion.
var coreRoles = []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

// ownPart is the composition of a phase worker: `core/<role>.md` for a role of coreRoles, then its
// own part, `<role>.md`.
func ownPart(role claim.Role) func(bool) []string {
	own := string(role) + ".md"
	if slices.Contains(coreRoles, role) {
		return func(bool) []string { return []string{"core/" + own, own} }
	}
	return func(bool) []string { return []string{own} }
}

// ComposedRoles are the roles Compose takes, in lexical order.
func ComposedRoles() []claim.Role {
	return slices.Sorted(maps.Keys(compositions))
}

// Compose returns the assembled prompt for the role. The runtime appends addressing and
// deployment instructions.
func (c *Composer) Compose(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	if c.legacy != nil {
		return c.legacy.compose(role, isRoot), nil
	}
	return c.prompt(role, composedVariant(role, isRoot)), nil
}

// WorkingWithLegion is Compose's text cut to its `Working with Legion` section, under its title:
// what a launch keeps of Legion's role text where its repository's role file says `mode: replace`
// (RepositoryRole), the part that tells the role its task, its handoff and its `legion`
// operations. The legacy profile reads no repository role file, so it has no such text.
func (c *Composer) WorkingWithLegion(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	if c.legacy != nil {
		return Parts{}, fmt.Errorf("compose role prompt: the legacy profile reads no repository role file, so no file takes the place of its role text")
	}
	return Parts{RolePromptPaths: []string{c.legion[rolePromptKey{role, composedVariant(role, isRoot)}]}}, nil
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
	if c.legacy != nil {
		return c.legacy.subOwner(role), nil
	}
	return c.prompt(role, subOwnerRole), nil
}

func subOwnerParts(role claim.Role) []string {
	var parts []string
	if role != claim.RoleArchitect {
		parts = ownPart(role)(false)
	}
	return slices.Concat(parts, []string{architectPart, subOwnerPart}, issueParts)
}

func (c *Composer) prompt(role claim.Role, variant roleVariant) Parts {
	return Parts{RolePromptPaths: []string{c.assembled[rolePromptKey{role, variant}]}}
}

// ComposeStep puts a deployment-defined role's own prompt between its profile's shared guidance:
// headless mechanics and worker-common under legacy, pod and common under rebuilt.
// The runtime adds addressing and deployment instructions.
func (c *Composer) ComposeStep(promptFile string) Parts {
	if c.legacy != nil {
		return c.legacy.step(promptFile, []string{legacyWorkerCommon})
	}
	return c.rebuiltStep(promptFile)
}

// ComposeStepWithPrompt replaces the built-in step role's job text and keeps its daemon parts:
// go/<role>.md and worker-common under legacy, the role's Legion-specific part under rebuilt.
// The role is one of the four steps that `role_prompt_files` allows.
func (c *Composer) ComposeStepWithPrompt(role claim.Role, promptFile string) Parts {
	if c.legacy != nil {
		_, daemon := legacyRoleParts(role, false)
		return c.legacy.step(promptFile, daemon)
	}
	return c.rebuiltStep(promptFile, c.assembled[rolePromptKey{role, configuredStep}])
}

func (c *Composer) rebuiltStep(promptFile string, own ...string) Parts {
	paths := make([]string, 0, 3+len(own))
	paths = append(paths, c.Part(podPart), promptFile)
	paths = append(paths, own...)
	return Parts{RolePromptPaths: append(paths, c.Part(commonPart))}
}
