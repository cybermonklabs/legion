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
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
)

//go:embed roles/*.md
var roleParts embed.FS

const partsDir = "roles"

const (
	commonPart              = "common.md"
	podPart                 = "pod.md"
	architectPart           = "architect.md"
	architectOperationsPart = "architect-operations.md"
	controllerPart          = "controller.md"
	claudePart              = "claude-mechanics.md"
	codexPart               = "codex-mechanics.md"
)

type Parts struct {
	RolePromptPaths []string
}

type Composer struct {
	dir           string
	taskByCommand bool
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

// RolePromptFiles gives, for each role whose prompt the daemon composes, the role prompt files that one of its
// prompts holds, named as RoleReferences names them.
func RolePromptFiles() map[claim.Role][]string {
	files := map[claim.Role][]string{}
	add := func(role claim.Role, parts ...[]string) {
		for _, part := range slices.Concat(parts...) {
			if file := partsDir + "/" + part; !slices.Contains(files[role], file) {
				files[role] = append(files[role], file)
			}
		}
	}
	for _, role := range ComposedRoles() {
		add(role, composeParts(role, true), composeParts(role, false))
	}
	add(claim.RoleArchitect, architectReplacedParts())
	for _, headless := range []bool{false, true} {
		add(claim.RoleController, controllerParts(headless), controllerReplacedParts(headless))
	}
	return files
}

type Review string

const (
	ReviewApprove Review = "approve"
	ReviewComment Review = "comment"
)

// Options says for which deployment and which kind of agent a Composer writes. TaskByCommand is for
// an agent that reads its task with a dispatch command and reports it with one. Only the texts of
// claim.RolesByCommand are ready for it, so its Composer refuses every other role.
type Options struct {
	Review        Review
	TaskByCommand bool
}

const (
	reviewMarker  = "review_on_github"
	commandMarker = "task_by_command"
)

var markers = map[string][]string{
	reviewMarker:  {string(ReviewApprove), string(ReviewComment)},
	commandMarker: {"yes", "no"},
}

var (
	markerStart = []byte(" <!-- ")
	markerEnd   = []byte(" -->")
)

func (o Options) lines() map[string]string {
	byCommand := "no"
	if o.TaskByCommand {
		byCommand = "yes"
	}
	return map[string]string{reviewMarker: string(o.Review), commandMarker: byCommand}
}

func keepLines(body []byte, words map[string]string) []byte {
	if !bytes.Contains(body, markerStart) {
		return body
	}
	var out bytes.Buffer
	out.Grow(len(body))
	for line := range bytes.Lines(body) {
		text, newline := bytes.CutSuffix(line, []byte("\n"))
		if unmarked, marker, word, ok := markedFor(text); ok {
			if words[marker] != word {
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

func markedFor(line []byte) (unmarked []byte, marker, word string, ok bool) {
	rest, closed := bytes.CutSuffix(line, markerEnd)
	at := bytes.LastIndex(rest, markerStart)
	if !closed || at < 0 {
		return nil, "", "", false
	}
	marker, word, _ = strings.Cut(string(rest[at+len(markerStart):]), ": ")
	if !slices.Contains(markers[marker], word) {
		return nil, "", "", false
	}
	return rest[:at], marker, word, true
}

func New(stateDir string) (*Composer, error) {
	return NewFor(stateDir, Options{Review: ReviewApprove})
}

func NewFor(stateDir string, options Options) (*Composer, error) {
	source := make(map[string][]byte)
	if err := eachPart(func(name string, body []byte) error {
		source[name] = body
		return nil
	}); err != nil {
		return nil, err
	}
	dir := partsDir
	if options.TaskByCommand {
		dir = "roles-task-by-command"
	}
	return newComposer(filepath.Join(stateDir, "prompts", dir), source, options)
}

func newComposer(dir string, source map[string][]byte, options Options) (*Composer, error) {
	if !slices.Contains(markers[reviewMarker], string(options.Review)) {
		return nil, fmt.Errorf("compose role prompts: review mode %q is invalid (use %s or %s)", options.Review, ReviewApprove, ReviewComment)
	}
	resolved := make(map[string][]byte, len(source))
	for name, body := range source {
		resolved[name] = keepLines(body, options.lines())
	}
	c := &Composer{dir: dir, taskByCommand: options.TaskByCommand}
	parts := slices.Sorted(maps.Keys(resolved))
	if c.taskByCommand {
		parts = []string{claudePart, codexPart, podPart, commonPart}
		for typ, part := range stepParts {
			if claim.ByCommand(typ.ServesAs()) {
				parts = append(parts, part)
			}
		}
	}
	for _, name := range parts {
		if err := syncPrompt(filepath.Join(dir, name), resolved[name]); err != nil {
			return nil, err
		}
	}
	if err := c.assemblePrompts(resolved); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Composer) refuseTaskByCommand(role string) error {
	if c.taskByCommand && !claim.ByCommand(claim.Role(role)) {
		return fmt.Errorf("compose role prompt: the text of the role %q is not ready for an agent that gets its task with a command", role)
	}
	return nil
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
		if c.refuseTaskByCommand(string(role)) != nil {
			continue
		}
		every = append(every, composeParts(role, false))
		if role == claim.RoleArchitect {
			every = append(every, composeParts(role, true), architectReplacedParts())
		}
	}
	if c.refuseTaskByCommand(string(claim.RoleController)) == nil {
		for _, headless := range []bool{false, true} {
			every = append(every, controllerParts(headless), controllerReplacedParts(headless))
		}
	}
	every = append(every, checkerParts())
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
	if err := c.refuseTaskByCommand(string(claim.RoleController)); err != nil {
		return nil, err
	}
	return c.composed(controllerParts(headless)).RolePromptPaths, nil
}

func (c *Composer) ControllerReplacedPromptPaths(headless bool) ([]string, error) {
	if c == nil {
		return nil, fmt.Errorf("controller role prompt: nil composer")
	}
	if err := c.refuseTaskByCommand(string(claim.RoleController)); err != nil {
		return nil, err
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
			return []string{architectPart, "architect-root.md", architectOperationsPart}
		}
		return []string{architectPart, "architect-child.md", architectOperationsPart}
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
	if err := c.refuseTaskByCommand(string(role)); err != nil {
		return Parts{}, err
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
	if err := c.refuseTaskByCommand(string(role)); err != nil {
		return Parts{}, err
	}
	if role == claim.RoleArchitect {
		return c.composed(architectReplacedParts()), nil
	}
	return c.composed(replacedParts()), nil
}

// ComposeChecker gives a built-in producer the role text for an attestation task.
func (c *Composer) ComposeChecker() Parts {
	return c.composed(checkerParts())
}

func checkerParts() []string {
	return append([]string{"checker.md"}, issueParts...)
}

func composeParts(role claim.Role, isRoot bool) []string {
	return slices.Concat(compositions[role](isRoot), issueParts)
}

func replacedParts() []string {
	return issueParts
}

func architectReplacedParts() []string {
	return slices.Concat([]string{architectOperationsPart}, replacedParts())
}

var stepParts = func() map[plan.Type]string {
	parts := make(map[plan.Type]string)
	for _, role := range plan.BuiltinRolesInOrder() {
		compose := compositions[claim.Role(role.Name)]
		if compose == nil || role.Type == plan.TypeDesign {
			continue
		}
		if own := compose(false); len(own) == 1 {
			parts[role.Type] = own[0]
		}
	}
	return parts
}()

func (c *Composer) ComposeStep(typ plan.Type, promptFile string) (Parts, error) {
	if c.taskByCommand && typ != "" && !claim.ByCommand(typ.ServesAs()) {
		return Parts{}, fmt.Errorf("compose role prompt: the text of the type %q is not ready for an agent that gets its task with a command", typ)
	}
	paths := []string{c.Part(podPart)}
	if part, ok := stepParts[typ]; ok {
		paths = append(paths, c.Part(part))
	}
	return Parts{RolePromptPaths: append(paths, promptFile, c.Part(commonPart))}, nil
}
