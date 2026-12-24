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

//go:embed roles/*.md roles/core/*.md
var roleParts embed.FS

const partsDir = "roles"

const (
	commonPart     = "core/common.md"
	podPart        = "pod.md"
	architectPart  = "architect.md"
	subOwnerPart   = "sub-owner.md"
	controllerPart = "controller.md"
)

type Parts struct {
	RolePromptPaths []string
}

type Composer struct {
	dir          string
	assembled    map[rolePromptKey]string
	legion       map[rolePromptKey]string
	compositions map[claim.Role]func(isRoot bool) []string
	a2           *Composer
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

var modeMarkerStart = []byte(" <!-- mode: ")

func forMode(body []byte, mode string) []byte {
	if !bytes.Contains(body, modeMarkerStart) {
		return body
	}
	var out bytes.Buffer
	out.Grow(len(body))
	for line := range bytes.Lines(body) {
		text, newline := bytes.CutSuffix(line, []byte("\n"))
		if rest, closed := bytes.CutSuffix(text, reviewMarkerEnd); closed {
			if at := bytes.LastIndex(rest, modeMarkerStart); at >= 0 {
				if string(rest[at+len(modeMarkerStart):]) != mode {
					continue
				}
				text = rest[:at]
			}
		}
		out.Write(text)
		if newline {
			out.WriteByte('\n')
		}
	}
	return out.Bytes()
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
	c, err := newComposer(filepath.Join(stateDir, "prompts", partsDir), source, review, modeA1, compositions)
	if err != nil {
		return nil, err
	}
	if c.a2, err = newComposer(filepath.Join(stateDir, "prompts", partsDir+"-a2"), source, review, modeA2, a2Compositions); err != nil {
		return nil, err
	}
	return c, nil
}

const (
	modeA1 = "a1"
	modeA2 = "a2"
)

func (c *Composer) ForMode(mode string) *Composer {
	if mode == modeA2 && c != nil && c.a2 != nil {
		return c.a2
	}
	return c
}

func newComposer(dir string, source map[string][]byte, review Review, mode string, parts map[claim.Role]func(bool) []string) (*Composer, error) {
	if !slices.Contains(reviews, review) {
		return nil, fmt.Errorf("compose role prompts: review %q is none of %s and %s", review, ReviewApprove, ReviewComment)
	}
	resolved := make(map[string][]byte, len(source))
	for name, body := range source {
		resolved[name] = forMode(forReview(body, review), mode)
	}
	c := &Composer{dir: dir, compositions: parts}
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

func (c *Composer) ControllerPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	return c.prompt(claim.RoleController, controllerVariant(headless)).RolePromptPaths, nil
}

func (c *Composer) ControllerWorkingWithLegion(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	return []string{c.legion[rolePromptKey{claim.RoleController, controllerVariant(headless)}]}, nil
}

func controllerVariant(headless bool) roleVariant {
	if headless {
		return headlessController
	}
	return terminalController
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

const workerA2Part = "worker-a2.md"

var a2Compositions = map[claim.Role]func(isRoot bool) []string{
	claim.RoleArchitect:   a2Parts("architect-a2.md"),
	claim.RolePlanner:     a2Parts("planner-a2.md", workerA2Part),
	claim.RoleImplementer: a2Parts("core/implementer.md", "implementer-a2.md", workerA2Part),
	claim.RoleTester:      a2Parts("core/tester.md", workerA2Part),
	claim.RoleReviewer:    a2Parts("core/reviewer.md", workerA2Part),
	claim.RoleMerger:      a2Parts("merger.md", workerA2Part),
	claim.RoleRetro:       a2Parts("retro-a2.md", workerA2Part),
}

func a2Parts(parts ...string) func(bool) []string {
	return func(bool) []string { return slices.Clone(parts) }
}

var issueParts = []string{podPart, commonPart}

var coreRoles = []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}

func ownPart(role claim.Role) func(bool) []string {
	own := string(role) + ".md"
	if slices.Contains(coreRoles, role) {
		return func(bool) []string { return []string{"core/" + own, own} }
	}
	return func(bool) []string { return []string{own} }
}

func ComposedRoles() []claim.Role {
	return slices.Sorted(maps.Keys(compositions))
}

func (c *Composer) Compose(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := c.compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	return c.prompt(role, composedVariant(role, isRoot)), nil
}

func (c *Composer) WorkingWithLegion(role claim.Role, isRoot bool) (Parts, error) {
	if c == nil {
		return Parts{}, fmt.Errorf("compose role prompt: nil composer")
	}
	if _, ok := c.compositions[role]; !ok {
		return Parts{}, fmt.Errorf("compose role prompt: unsupported role %q", role)
	}
	return Parts{RolePromptPaths: []string{c.legion[rolePromptKey{role, composedVariant(role, isRoot)}]}}, nil
}

func composedVariant(role claim.Role, isRoot bool) roleVariant {
	if role == claim.RoleArchitect && isRoot {
		return rootArchitect
	}
	return workerRole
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

func (c *Composer) ComposeStep(promptFile string) Parts {
	return Parts{RolePromptPaths: []string{c.Part(podPart), promptFile, c.Part(commonPart)}}
}
