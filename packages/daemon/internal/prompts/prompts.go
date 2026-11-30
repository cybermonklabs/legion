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
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

// roleParts are the role prompt parts, one flat directory of Markdown files. No line is in two
// parts: a role's text is the parts its composition joins, in order.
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
// --append-system-prompt names, because Oh My Pi applies only the final occurrence of that flag.
type Parts struct {
	RolePromptPaths []string
}

// Composer keeps the state-local copy of the role prompt parts.
type Composer struct {
	dir string
}

// eachPart calls visit with every role prompt part, by its file name, in lexical order.
func eachPart(visit func(name string, body []byte) error) error {
	entries, err := fs.ReadDir(roleParts, partsDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		body, err := roleParts.ReadFile(path.Join(partsDir, entry.Name()))
		if err != nil {
			return err
		}
		if err := visit(entry.Name(), body); err != nil {
			return err
		}
	}
	return nil
}

// RoleReferences are the task agents and skills the role prompt parts name, each file named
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

// New snapshots the embedded role prompt parts to <state_dir>/prompts/roles.
// It leaves snapshots from previous releases alone so an older process can still
// read its prompt during a rolling restart or rollback.
func New(stateDir string) (*Composer, error) {
	dir := filepath.Join(stateDir, "prompts", partsDir)
	if err := eachPart(func(name string, body []byte) error {
		return syncPrompt(filepath.Join(dir, name), body)
	}); err != nil {
		return nil, err
	}
	return &Composer{dir: dir}, nil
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

// ControllerPromptPaths are the controller's prompt files, in order: the controller's own part,
// every role's part, then the part for how it was launched — headless in a pod the daemon
// supervises (`controller: daemon`), or in the operator's terminal by `legion controller start`.
func (c *Composer) ControllerPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	launch := "controller-interactive.md"
	if headless {
		launch = "controller-headless.md"
	}
	return c.paths(controllerPart, commonPart, launch).RolePromptPaths, nil
}

// Part is the snapshot path of the role prompt part name: what a backend's launch is told after
// its role's parts (runtime.BackendInfo.PromptPart).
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

// issueParts are the parts every role that works in an issue ends with: the part of every role in
// an issue's pod, then every role's part.
var issueParts = []string{podPart, commonPart}

// ownPart is the composition of a phase worker: its own part, `<role>.md`.
func ownPart(role claim.Role) func(bool) []string {
	return func(bool) []string { return []string{string(role) + ".md"} }
}

// ComposedRoles are the roles Compose takes, in lexical order.
func ComposedRoles() []claim.Role {
	return slices.Sorted(maps.Keys(compositions))
}

// Compose returns the role prompt parts of role, in order: the role's own (compositions), the part
// of every role in an issue, then every role's part. The runtime appends addressing and deployment
// instructions after these paths.
func (c *Composer) Compose(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	composed, ok := compositions[role]
	if !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	return c.paths(slices.Concat(composed(isRoot), issueParts)...), nil
}

// subOwnerRoles are the roles the `owner` of a task can name for its sub-owner, each a role of
// compositions: the one list of them, which ComposeSubOwner composes and its refusal names. A role
// added to compositions is no sub-owner's role until it is added here too.
var subOwnerRoles = []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

// ComposeSubOwner returns the prompt parts of the sub-owner of a task whose `owner` names role:
// the role's own part unless the role is the architect, the architects' part and the sub-owner's
// own, then the part of every role in an issue and every role's part. A sub-owner of an architect's
// task joins neither architect's own part: it writes the parts of a task, not a spec or a child.
// The role is one of subOwnerRoles, and any other role answers an error that names it and lists
// subOwnerRoles.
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
	var parts []string
	if role != claim.RoleArchitect {
		parts = ownPart(role)(false)
	}
	return c.paths(slices.Concat(parts, []string{architectPart, subOwnerPart}, issueParts)...), nil
}

// paths is the snapshot path of each of names, in order.
func (c *Composer) paths(names ...string) Parts {
	paths := make([]string, len(names))
	for i, name := range names {
		paths[i] = c.Part(name)
	}
	return Parts{RolePromptPaths: paths}
}
