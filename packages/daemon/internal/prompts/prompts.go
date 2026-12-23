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

//go:embed roles/*.md
var roleParts embed.FS

const partsDir = "roles"

const (
	commonPart     = "common.md"
	podPart        = "pod.md"
	architectPart  = "architect.md"
	subOwnerPart   = "sub-owner.md"
	controllerPart = "controller.md"
)

type Parts struct {
	RolePromptPaths []string
}

type Composer struct {
	dir string
}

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

type Review string

const (
	ReviewApprove Review = "approve"
	ReviewComment Review = "comment"
)

var reviews = []Review{ReviewApprove, ReviewComment}

var (
	reviewMarkerStart = []byte(" <!-- review_on_github: ")
	reviewMarkerEnd   = []byte(" -->")
)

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

func New(stateDir string) (*Composer, error) {
	return NewForReview(stateDir, ReviewApprove)
}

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

func joinParts(parts []string, source map[string][]byte) []byte {
	texts := make([][]byte, len(parts))
	for i, part := range parts {
		texts[i] = source[part]
	}
	return bytes.Join(texts, []byte("\n"))
}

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

func (c *Composer) ControllerPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	return c.composed(controllerParts(headless)).RolePromptPaths, nil
}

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

func controllerLaunchPart(headless bool) string {
	if headless {
		return "controller-headless.md"
	}
	return "controller-interactive.md"
}

func (c *Composer) Part(name string) string {
	return filepath.Join(c.dir, name)
}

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

var issueParts = []string{podPart, commonPart}

func ownPart(role claim.Role) func(bool) []string {
	own := string(role) + ".md"
	return func(bool) []string { return []string{own} }
}

func ComposedRoles() []claim.Role {
	return slices.Sorted(maps.Keys(compositions))
}

func (c *Composer) Compose(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	return c.composed(composeParts(role, isRoot)), nil
}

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

func replacedParts() []string {
	return issueParts
}

var subOwnerRoles = []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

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

func (c *Composer) ComposeStep(promptFile string) Parts {
	return Parts{RolePromptPaths: []string{c.Part(podPart), promptFile, c.Part(commonPart)}}
}
