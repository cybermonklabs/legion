// Package agentdef reads agent definitions, resolves the models they name through a deployment's
// table, and reads the skills index a session's requests carry.
//
// A definition is a Markdown file with YAML front matter, in the form Claude Code and Oh My Pi
// agent files share: name, description, model, fallback_models, tools, skills (autoloadSkills is
// Oh My Pi's name for skills) and compaction, the order of compaction methods. A model is a
// selector: `provider/model`, a role `@role` or a bare alias the deployment defines as a role,
// each with an optional effort suffix such as `:high`. A model list is tried in order, and its
// fallback models after it.
package agentdef

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// Definition is one agent definition, as its file states it.
type Definition struct {
	Name, Description string
	// Models are the model selectors in the order they are tried: the model field's, then
	// fallback_models'. A definition names at least one.
	Models []string
	// Skills are the skill names whose index the session's requests carry.
	Skills []string
	// Tools are the tool names the agent may call, lower-cased. Nil means the definition sets no
	// tools key and bounds nothing.
	Tools []string
	// Prompt is the body after the front matter: the role prompt.
	Prompt string
	// Compaction is the order in which compaction methods are tried, DefaultCompaction where the
	// definition names none.
	Compaction []event.Method
}

// DefaultCompaction is the order of compaction methods a definition that names none takes.
var DefaultCompaction = []event.Method{event.MethodShake, event.MethodRemote, event.MethodSnapcompact, event.MethodHandoff, event.MethodSoft}

// compactionMethods are the methods a definition may name: every method but the first window's.
var compactionMethods = []event.Method{event.MethodShake, event.MethodRemote, event.MethodSnapcompact, event.MethodHandoff,
	event.MethodSoft, event.MethodNewWindow}

// CompactionOrder is the methods a compaction tries, in order: the one a compact_requested names,
// or the definition's order where it names none.
func (d Definition) CompactionOrder(requested event.Method) []event.Method {
	if requested != "" {
		return []event.Method{requested}
	}
	return slices.Clone(d.Compaction)
}

// Load reads and parses the definition at path.
func Load(path string) (Definition, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Definition{}, err
	}
	def, err := Parse(data)
	if err != nil {
		return Definition{}, fmt.Errorf("agent definition %s: %w", path, err)
	}
	return def, nil
}

// frontMatter is the part of a definition's front matter the harness reads; other keys, such as
// color, are left alone.
type frontMatter struct {
	Name           string `yaml:"name"`
	Description    string `yaml:"description"`
	Model          names  `yaml:"model"`
	FallbackModels names  `yaml:"fallback_models"`
	Tools          *names `yaml:"tools"`
	Skills         names  `yaml:"skills"`
	AutoloadSkills names  `yaml:"autoloadSkills"`
	Compaction     names  `yaml:"compaction"`
}

// names is a list written as a YAML sequence of strings or as one comma-separated string.
type names []string

func (n *names) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		*n = splitList(node.Value)
		return nil
	case yaml.SequenceNode:
		out := names{}
		for _, item := range node.Content {
			if item.Kind != yaml.ScalarNode {
				return fmt.Errorf("line %d: a list item is no string", item.Line)
			}
			out = append(out, splitList(item.Value)...)
		}
		*n = out
		return nil
	default:
		return fmt.Errorf("line %d: want a string or a list of strings", node.Line)
	}
}

func splitList(s string) []string {
	out := []string{}
	for part := range strings.SplitSeq(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// readFrontMatter splits a Markdown file with YAML front matter into its front matter and body.
func readFrontMatter(data []byte) (frontMatter, []byte, error) {
	var fm frontMatter
	text := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	rest, ok := bytes.CutPrefix(text, []byte("---\n"))
	if !ok {
		return fm, nil, errors.New("no front matter: the file does not start with ---")
	}
	head, body, ok := bytes.Cut(rest, []byte("\n---\n"))
	if !ok {
		if head, ok = bytes.CutSuffix(rest, []byte("\n---")); !ok {
			return fm, nil, errors.New("the front matter has no closing ---")
		}
	}
	if err := yaml.Unmarshal(head, &fm); err != nil {
		return fm, nil, fmt.Errorf("front matter: %w", err)
	}
	return fm, body, nil
}

// Parse reads a definition from its file's bytes.
func Parse(data []byte) (Definition, error) {
	fm, body, err := readFrontMatter(data)
	if err != nil {
		return Definition{}, err
	}
	def := Definition{
		Name:        fm.Name,
		Description: fm.Description,
		Models:      append(append([]string{}, fm.Model...), fm.FallbackModels...),
		Skills:      dedupe(append(append([]string{}, fm.Skills...), fm.AutoloadSkills...)),
		Prompt:      string(body),
	}
	if fm.Tools != nil {
		tools := make([]string, len(*fm.Tools))
		for i, name := range *fm.Tools {
			tools[i] = strings.ToLower(name)
		}
		def.Tools = dedupe(tools)
	}
	if len(def.Models) == 0 {
		return Definition{}, errors.New("the definition names no model: the harness uses only a model its definition lists")
	}
	for _, sel := range def.Models {
		if _, err := ParseSelector(sel); err != nil {
			return Definition{}, fmt.Errorf("model %q: %w", sel, err)
		}
	}
	for _, name := range def.Skills {
		if !skillName(name) {
			return Definition{}, fmt.Errorf("skill %q is not a skill directory's name: a name is one path element, not empty, . or .., with no / or \\", name)
		}
	}
	def.Compaction = slices.Clone(DefaultCompaction)
	if fm.Compaction != nil {
		def.Compaction = def.Compaction[:0]
		for _, name := range dedupe(fm.Compaction) {
			method := event.Method(name)
			if !slices.Contains(compactionMethods, method) {
				return Definition{}, fmt.Errorf("compaction method %q is none of %q", name, compactionMethods)
			}
			def.Compaction = append(def.Compaction, method)
		}
	}
	return def, nil
}

func dedupe(in []string) []string {
	out := in[:0]
	seen := make(map[string]bool, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// skillName reports whether name can only name a directory inside a skill directory: LoadSkills
// joins it to each directory, and a client's definition supplies it.
func skillName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/\\\x00")
}

// efforts are the effort words a selector's suffix may carry, Oh My Pi's thinking levels. A colon
// followed by anything else belongs to the model id.
var efforts = map[string]bool{"off": true, "minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}

// Selector is one model selector, parsed: a role (Role set) or a provider's model, and the effort
// its suffix names.
type Selector struct {
	Role            string
	Provider, Model string
	Effort          string
}

// ParseSelector parses `provider/model[:effort]`, `@role[:effort]` or a bare alias, which names a
// role of the deployment.
func ParseSelector(sel string) (Selector, error) {
	var s Selector
	sel = strings.TrimSpace(sel)
	if i := strings.LastIndexByte(sel, ':'); i >= 0 && efforts[sel[i+1:]] {
		sel, s.Effort = sel[:i], sel[i+1:]
	}
	if role, ok := strings.CutPrefix(sel, "@"); ok {
		sel = role
		if sel == "" || strings.ContainsAny(sel, "/@ ") {
			return Selector{}, errors.New("a role reference names no role")
		}
		s.Role = sel
		return s, nil
	}
	provider, model, ok := strings.Cut(sel, "/")
	if !ok {
		if sel == "" || strings.ContainsAny(sel, "@ ") {
			return Selector{}, errors.New("names no model")
		}
		s.Role = sel
		return s, nil
	}
	if provider == "" || model == "" {
		return Selector{}, errors.New("want provider/model")
	}
	s.Provider, s.Model = provider, model
	return s, nil
}

// Route is one model a turn may call: a provider's model at an effort.
type Route struct {
	Provider, Model, Effort string
}

func (r Route) String() string {
	if r.Effort == "" {
		return r.Provider + "/" + r.Model
	}
	return r.Provider + "/" + r.Model + ":" + r.Effort
}

// Deployment is a deployment's model table.
type Deployment struct {
	// Roles maps a role, such as plan, to its selectors in order; a bare alias such as opus is a
	// role too. Each entry is `provider/model[:effort]`, or a comma list of them.
	Roles map[string][]string
	// Providers maps a provider's name, the part of a selector before its slash, to where and how
	// its models are called.
	Providers map[string]Provider
}

// Provider is where a provider's models are called, and as whom.
type Provider struct {
	API     agentloop.Kind
	BaseURL string
	// TokenFile holds the credential, read on each HTTP attempt so a rotated key takes effect.
	TokenFile string
	// Account names who the calls are billed to, for the span of each model call.
	Account string
	// APIVersion is recorded on each reply, which is replayed only to the same API and model.
	APIVersion string
	// Models holds what the deployment knows of each of the provider's models, by model id; a
	// model it does not list calls at no price, with no image, remote compaction or tool changes.
	Models map[string]ModelEntry
}

// ModelEntry is what a deployment knows of one model: what it charges, whether it reads images and
// how many one request may carry, whether its provider compacts its context remotely, its context
// window in tokens, 0 where the deployment does not know it, and whether it takes tool changes
// (agentloop.Model.ToolChanges), which depends on the platform as well as the model: Bedrock and
// Google-managed Google Cloud serve Claude without the header agentloop sends.
type ModelEntry struct {
	Price            agentloop.Price
	Vision           bool
	ImageLimit       int
	RemoteCompaction bool
	ContextWindow    int
	ToolChanges      bool
	// OutputTokens budgets the answer; ThinkingTokens is additional room for reasoning
	// where the provider counts both toward one limit. Zero output uses the driver's default.
	OutputTokens   int
	ThinkingTokens int
}

// Entry is the deployment's entry for the route's model.
func (d Deployment) Entry(r Route) ModelEntry {
	return d.Providers[r.Provider].Models[r.Model]
}

// Resolve is the ordered list of routes a turn of def may call: the definition's models, each role
// it names expanded through the table. A model reached twice is tried once, at its first place. No
// route comes from anywhere else.
func (d Deployment) Resolve(def Definition) ([]Route, error) {
	if len(def.Models) == 0 {
		return nil, fmt.Errorf("agent %s names no model", def.Name)
	}
	sels := def.Models
	var routes []Route
	seen := map[Route]bool{}
	add := func(r Route) {
		if !seen[r] {
			seen[r] = true
			routes = append(routes, r)
		}
	}
	for _, sel := range sels {
		ref, err := ParseSelector(sel)
		if err != nil {
			return nil, fmt.Errorf("agent %s: model %q: %w", def.Name, sel, err)
		}
		if ref.Role == "" {
			add(Route{ref.Provider, ref.Model, ref.Effort})
			continue
		}
		entries, ok := d.Roles[ref.Role]
		if !ok {
			return nil, fmt.Errorf("agent %s names the model role %q, which the deployment does not define", def.Name, ref.Role)
		}
		for _, entry := range entries {
			for _, item := range splitList(entry) {
				target, err := ParseSelector(item)
				if err != nil {
					return nil, fmt.Errorf("role %s: %q: %w", ref.Role, item, err)
				}
				if target.Role != "" {
					return nil, fmt.Errorf("role %s: %q names a role, not a provider's model", ref.Role, item)
				}
				effort := target.Effort
				if ref.Effort != "" {
					effort = ref.Effort
				}
				add(Route{target.Provider, target.Model, effort})
			}
		}
	}
	return routes, nil
}

// Model is the agentloop model a route calls.
func (d Deployment) Model(r Route) (agentloop.Model, error) {
	p, ok := d.Providers[r.Provider]
	if !ok {
		return agentloop.Model{}, fmt.Errorf("route %s: the deployment lists no provider %q", r, r.Provider)
	}
	token := &tokenFile{path: p.TokenFile, every: tokenCheck, now: time.Now, read: os.ReadFile}
	return agentloop.Model{
		Endpoint: agentloop.Endpoint{
			Kind:    p.API,
			BaseURL: p.BaseURL,
			Token:   token.get,
		},
		ID:          r.Model,
		Effort:      r.Effort,
		Price:       p.Models[r.Model].Price,
		ToolChanges: p.Models[r.Model].ToolChanges,
	}, nil
}

const tokenCheck = time.Second

type tokenFile struct {
	path  string
	every time.Duration
	now   func() time.Time
	read  func(string) ([]byte, error)

	mu    sync.Mutex
	token string
	info  os.FileInfo
	seen  time.Time
	err   error
}

func (f *tokenFile) get(context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	if f.seen.IsZero() || now.Sub(f.seen) >= f.every {
		f.seen = now
		info, err := os.Stat(f.path)
		f.err = err
		if err == nil && (f.info == nil || !os.SameFile(info, f.info) ||
			info.Size() != f.info.Size() || !info.ModTime().Equal(f.info.ModTime())) {
			data, err := f.read(f.path)
			f.err = err
			if err == nil {
				f.token, f.info = strings.TrimSpace(string(data)), info
			}
		}
	}
	if f.err != nil {
		return "", f.err
	}
	return f.token, nil
}

// Skill is one entry of the skills index: what a skill is called, when to use it, and where the
// model reads it.
type Skill struct {
	Name, Description, Path string
}

// LoadSkills finds each named skill as <dir>/<name>/SKILL.md in the first install root that
// holds it. A skill definition cannot read outside that root, including via a symbolic link.
func LoadSkills(dirs, names []string) ([]Skill, error) {
	out := make([]Skill, 0, len(names))
	for _, name := range names {
		skill, err := findSkill(dirs, name)
		if err != nil {
			return nil, err
		}
		out = append(out, skill)
	}
	return out, nil
}

func findSkill(dirs []string, name string) (Skill, error) {
	if !filepath.IsLocal(name) || filepath.Clean(name) == "." {
		return Skill{}, fmt.Errorf("skill %q must name a path inside the install root", name)
	}
	rel := filepath.Join(name, "SKILL.md")
	for _, dir := range dirs {
		base, err := filepath.Abs(dir)
		if err == nil {
			base, err = filepath.EvalSymlinks(base)
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Skill{}, fmt.Errorf("resolve skill root %q: %w", dir, err)
		}
		path, err := filepath.EvalSymlinks(filepath.Join(base, rel))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Skill{}, fmt.Errorf("resolve skill %q: %w", name, err)
		}
		resolved, err := filepath.Rel(base, path)
		if err != nil || !filepath.IsLocal(resolved) {
			return Skill{}, fmt.Errorf("skill %q resolves outside its install root %q", name, base)
		}
		root, err := os.OpenRoot(base)
		if err != nil {
			return Skill{}, fmt.Errorf("open skill root %q: %w", base, err)
		}
		data, err := root.ReadFile(resolved)
		_ = root.Close()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return Skill{}, err
		}
		fm, _, err := readFrontMatter(data)
		if err != nil {
			return Skill{}, fmt.Errorf("skill %s: %w", path, err)
		}
		return Skill{Name: name, Description: strings.TrimSpace(fm.Description), Path: path}, nil
	}
	return Skill{}, fmt.Errorf("skill %q is in none of %q", name, dirs)
}
