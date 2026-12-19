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

// Composer keeps the state-local prompt snapshots under dir: each part (Part), and each
// composition's text, its parts joined whole, at the path its parts name (composedPath).
type Composer struct {
	dir string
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

// Review is the review the reviewer of the daemon's project submits on GitHub, as the project's
// `review_on_github` names it (config.Project.CommentReviews). The reviewer's and the merger's
// texts differ by it: a line of a part that ends with `<!-- review_on_github: <review> -->`, after
// one space, is in that Review's texts alone.
type Review string

const (
	// ReviewApprove is the reviewer's APPROVE or REQUEST_CHANGES deciding its round.
	ReviewApprove Review = "approve"
	// ReviewComment is the reviewer's COMMENT, which decides nothing, beside the verdict its
	// completion carries.
	ReviewComment Review = "comment"
)

// reviews are the Reviews a line of a part can be marked for.
var reviews = []Review{ReviewApprove, ReviewComment}

// The two ends of a Review's marker, an HTML comment, so that a part reads as Markdown where it is
// shown whole.
var (
	reviewMarkerStart = []byte(" <!-- review_on_github: ")
	reviewMarkerEnd   = []byte(" -->")
)

// forReview is body with each line marked for review kept without its marker, and each line
// marked for another Review left out.
func forReview(body []byte, review Review) []byte {
	if !bytes.Contains(body, reviewMarkerStart) {
		return body
	}
	var out bytes.Buffer
	out.Grow(len(body))
	for line := range bytes.Lines(body) {
		text, newline := bytes.CutSuffix(line, []byte("\n"))
		if unmarked, marked, ok := markedFor(text); ok {
			if marked != review {
				continue
			}
			text = unmarked
		}
		out.Write(text)
		if newline {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
}

// markedFor is line without the Review's marker that ends it, and that Review; ok is false where
// no Review's marker ends it.
func markedFor(line []byte) (unmarked []byte, review Review, ok bool) {
	rest, closed := bytes.CutSuffix(line, reviewMarkerEnd)
	at := bytes.LastIndex(rest, reviewMarkerStart)
	if !closed || at < 0 {
		return nil, "", false
	}
	word := rest[at+len(reviewMarkerStart):]
	for _, review := range reviews {
		if string(word) == string(review) {
			return rest[:at], review, true
		}
	}
	return nil, "", false
}

// New is NewForReview for ReviewApprove, the texts of a project whose reviewer approves on GitHub,
// for a caller whose roles' texts no project's `review_on_github` sets: the controller's, and a
// test's.
func New(stateDir string) (*Composer, error) {
	return NewForReview(stateDir, ReviewApprove)
}

// NewForReview snapshots the role catalog for every launch, each part as review reads it
// (forReview). The daemon owns these files; an operator's own texts are the deployment
// `instructions`, for every agent, and `plan_guidance`, for an owner alone. A file already holding
// the current content is left as it is, so an ordinary restart changes nothing, and one an older
// daemon wrote, or one written for another Review, is rewritten.
func NewForReview(stateDir string, review Review) (*Composer, error) {
	source := make(map[string][]byte)
	if err := eachPart(func(name string, body []byte) error {
		source[name] = body
		return nil
	}); err != nil {
		return nil, err
	}
	return newComposer(filepath.Join(stateDir, "prompts", partsDir), source, review)
}

// newComposer snapshots source, the role prompt parts by their path under roles/, as review reads
// them (forReview), into dir, each part's file in lexical order of the paths (syncPrompt), and
// assembles each composition from them (assemblePrompts). NewForReview gives it the embedded parts;
// a test gives it stand-ins. A Review no marker can name is refused.
func newComposer(dir string, source map[string][]byte, review Review) (*Composer, error) {
	if !slices.Contains(reviews, review) {
		return nil, fmt.Errorf("compose role prompts: review %q is none of %s and %s", review, ReviewApprove, ReviewComment)
	}
	resolved := make(map[string][]byte, len(source))
	for name, body := range source {
		resolved[name] = forReview(body, review)
	}
	c := &Composer{dir: dir}
	for _, name := range slices.Sorted(maps.Keys(resolved)) {
		if err := syncPrompt(filepath.Join(dir, name), resolved[name]); err != nil {
			return nil, err
		}
	}
	if err := c.assemblePrompts(resolved); err != nil {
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

// assemblePrompts writes the text of every composition a Composer method gives, its parts joined
// whole (joinParts), at the path that method returns for those parts (composedPath). Each method
// builds its parts with the functions this one calls, so every path a method returns names a file
// written here.
func (c *Composer) assemblePrompts(source map[string][]byte) error {
	every := [][]string{replacedParts()}
	for _, role := range ComposedRoles() {
		every = append(every, composeParts(role, false))
		if role == claim.RoleArchitect {
			every = append(every, composeParts(role, true))
		}
	}
	for _, role := range subOwnerRoles {
		every = append(every, subOwnerParts(role))
	}
	for _, headless := range []bool{false, true} {
		every = append(every, controllerParts(headless), controllerReplacedParts(headless))
	}
	for _, parts := range every {
		if err := syncPrompt(c.composedPath(parts), joinParts(parts, source)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Composer) composedPath(parts []string) string {
	return filepath.Join(c.dir, "composed", composedName(parts))
}

func (c *Composer) composed(parts []string) Parts {
	return Parts{RolePromptPaths: []string{c.composedPath(parts)}}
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
	return c.composed(controllerParts(headless)).RolePromptPaths, nil
}

// ControllerReplacedPromptPaths is ControllerPromptPaths for a controller whose repository's role
// file says `mode: replace` (RepositoryRole): the file takes the place of the controller's own
// part, and the launch keeps the common part and the part that says how it runs.
func (c *Composer) ControllerReplacedPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	return c.composed(controllerReplacedParts(headless)).RolePromptPaths, nil
}

func controllerParts(headless bool) []string {
	return []string{controllerPart, commonPart, controllerLaunchPart(headless)}
}

func controllerReplacedParts(headless bool) []string {
	return []string{commonPart, controllerLaunchPart(headless)}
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
	return c.composed(composeParts(role, isRoot)), nil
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
	return c.composed(replacedParts()), nil
}

func composeParts(role claim.Role, isRoot bool) []string {
	return slices.Concat(compositions[role](isRoot), issueParts)
}

// replacedParts is the parts ComposeReplaced joins and assemblePrompts writes. It stays a function
// of its own because its one return line is what role-profile-tmux.sh's
// replace-drops-the-shared-parts control rewrites (scripts/e2e/lib/role-profile-controls.sh).
func replacedParts() []string {
	return issueParts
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
	return c.composed(subOwnerParts(role)), nil
}

func subOwnerParts(role claim.Role) []string {
	var parts []string
	if role != claim.RoleArchitect {
		parts = ownPart(role)(false)
	}
	return slices.Concat(parts, []string{architectPart, subOwnerPart}, issueParts)
}

// ComposeStep puts a deployment-defined role's prompt, or a plan role's prompt from the issue's
// plan, between the shared pod and common guidance.
// The runtime adds addressing and deployment instructions.
func (c *Composer) ComposeStep(promptFile string) Parts {
	return Parts{RolePromptPaths: []string{c.Part(podPart), promptFile, c.Part(commonPart)}}
}
