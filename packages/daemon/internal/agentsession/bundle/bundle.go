// Package bundle loads deployment-owned extensions in Claude Code's plugin layout.
package bundle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
)

type Bundle struct {
	Name, Root string
	Hooks      []hooks.Spec
	MCPServers []mcpclient.ServerSpec
	Skills     []agentdef.Skill
	Agents     []agentdef.Definition
	Skipped    []string
}

// LoadError lists the refused parts of a source. Each part is a location and a reason.
type LoadError struct {
	Path  string
	Parts []string
}

func (e *LoadError) Error() string {
	return e.Path + ": " + strings.Join(e.Parts, "; ")
}

func (e *LoadError) add(where, what string) {
	e.Parts = append(e.Parts, where+": "+what)
}

const manifestPath = ".claude-plugin/plugin.json"

type manifest struct {
	Name       string          `json:"name"`
	Hooks      json.RawMessage `json:"hooks"`
	MCPServers json.RawMessage `json:"mcpServers"`
}

// LoadBundle reads a plugin without running any of its code. A refusal returns no extensions.
func LoadBundle(dir, dataRoot string) (Bundle, error) {
	problem := &LoadError{Path: dir}
	path, err := realPath(dir)
	if err != nil {
		problem.add("bundle directory", err.Error())
		return Bundle{}, problem
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		problem.add("bundle directory", err.Error())
		return Bundle{}, problem
	}
	defer root.Close()
	files := root.FS()
	m, fields, ok := readManifest(files, problem)
	if !ok {
		return Bundle{}, problem
	}
	if dataRoot == "" {
		problem.add("bundle data directory", "no data root")
		return Bundle{}, problem
	}
	dataDir, err := filepath.Abs(filepath.Join(dataRoot, m.Name))
	if err != nil {
		problem.add("bundle data directory", err.Error())
		return Bundle{}, problem
	}
	src := hooks.Source{Kind: hooks.SourceBundle, Name: m.Name, Root: path, DataDir: dataDir}
	b := Bundle{Name: m.Name, Root: path}
	if _, ok := fields["modules"]; ok {
		problem.add(manifestPath, "modules")
	}
	for _, item := range []struct{ field, path, label string }{
		{"commands", "commands", "commands/"},
		{"outputStyles", "output-styles", "outputStyles"},
		{"lspServers", ".lsp.json", "lspServers"},
		{"monitors", "monitors", "monitors"},
	} {
		_, declared := fields[item.field]
		_, err := fs.Stat(files, item.path)
		switch {
		case declared || err == nil:
			b.Skipped = append(b.Skipped, item.label)
		case !errors.Is(err, fs.ErrNotExist):
			problem.add(item.path, err.Error())
		}
	}
	for _, field := range []string{"agents", "skills", "workflows"} {
		if _, declared := fields[field]; declared {
			b.Skipped = append(b.Skipped, field)
		}
	}
	if raw, declared := fields["experimental"]; declared {
		var experimental map[string]json.RawMessage
		if err := json.Unmarshal(raw, &experimental); err != nil {
			problem.add(manifestPath, "experimental: expected an object")
		} else if _, monitors := experimental["monitors"]; monitors {
			b.Skipped = append(b.Skipped, "experimental.monitors")
		}
	}
	for _, part := range []struct {
		field, conventional string
		declared            json.RawMessage
	}{
		{"hooks", "hooks/hooks.json", m.Hooks},
		{"mcpServers", ".mcp.json", m.MCPServers},
	} {
		// The conventional file still applies when the manifest adds an inline object or another file.
		path := part.conventional
		var additional string
		if raw := bytes.TrimSpace(part.declared); len(raw) > 0 && raw[0] == '"' {
			if err := json.Unmarshal(raw, &additional); err != nil || !filepath.IsLocal(additional) {
				problem.add(manifestPath+"."+part.field, "expected a relative path within the plugin")
				additional = ""
			} else {
				additional = filepath.ToSlash(filepath.Clean(additional))
			}
			part.declared = nil
		}
		load := func(where string, raw json.RawMessage) {
			if raw == nil {
				return
			}
			if part.field == "hooks" {
				b.Hooks = append(b.Hooks, parseHooks(src, where, raw, problem)...)
			} else {
				b.MCPServers = append(b.MCPServers, parseServers(src, where, raw, false, problem)...)
			}
		}
		load(path, readObjectPart(files, path, part.field, path != additional, problem))
		if additional != "" && additional != path {
			load(additional, readObjectPart(files, additional, part.field, false, problem))
		}
		load(manifestPath+"."+part.field, part.declared)
	}
	if err := checkServerNames(b.MCPServers); err != nil {
		problem.add("mcpServers", err.Error())
	}
	seenHooks := make(map[string]bool, len(b.Hooks))
	for _, hook := range b.Hooks {
		if seenHooks[hook.ID] {
			problem.add("hooks", fmt.Sprintf("duplicate %s hook %s in bundle %s", hook.Event, hook.ID, b.Name))
		}
		seenHooks[hook.ID] = true
	}
	b.Agents = indexAgents(files, b, problem)
	if len(problem.Parts) == 0 {
		b.Skills = indexSkills(files, b, problem)
	}
	if len(problem.Parts) != 0 {
		return Bundle{}, problem
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		problem.add("bundle data directory", err.Error())
		return Bundle{}, problem
	}
	return b, nil
}

func readManifest(files fs.FS, problem *LoadError) (manifest, map[string]json.RawMessage, bool) {
	var m manifest
	var fields map[string]json.RawMessage
	if body := readPart(files, manifestPath, false, problem); body != nil {
		if !validateJSONKeys(body, manifestPath, jsonManifest, problem) {
			return manifest{}, nil, false
		}
		if err := json.Unmarshal(body, &m); err != nil {
			problem.add(manifestPath, err.Error())
			return manifest{}, nil, false
		}
		if err := json.Unmarshal(body, &fields); err != nil {
			problem.add(manifestPath, err.Error())
			return manifest{}, nil, false
		}
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		// Unlike Claude Code's warning, refusing an unknown key prevents a mistyped
		// hooks field from disabling the guard. See the plugin manifest reference's Fields table.
		switch key {
		case "$schema", "name", "displayName", "version", "description", "author", "homepage",
			"repository", "license", "keywords", "metadata", "icon", "documentationUrl",
			"supportUrl", "privacyPolicyUrl", "termsOfServiceUrl", "defaultEnabled", "engines",
			"dependencies", "network", "userConfig", "types", "channels", "skills", "commands",
			"agents", "hooks", "mcpServers", "lspServers", "outputStyles", "workflows",
			"experimental", "themes", "monitors", "modules":
		default:
			problem.add(manifestPath+"."+key, "unknown manifest key")
		}
	}
	if !filepath.IsLocal(m.Name) || filepath.Base(m.Name) != m.Name || m.Name == "." || strings.Contains(m.Name, ":") {
		problem.add(manifestPath, "name must be one non-empty path component without ':'")
		return manifest{}, nil, false
	}
	return m, fields, true
}

func readPart(files fs.FS, path string, optional bool, problem *LoadError) []byte {
	info, err := fs.Stat(files, path)
	// A missing default is fine; a dangling link at the file or at a directory above it advertises
	// a part that cannot be loaded.
	if optional && errors.Is(err, fs.ErrNotExist) && !danglingLink(files, path) {
		return nil
	}
	if err != nil {
		problem.add(path, err.Error())
		return nil
	}
	if !info.Mode().IsRegular() {
		problem.add(path, "expected a regular file")
		return nil
	}
	body, err := fs.ReadFile(files, path)
	if err != nil {
		problem.add(path, err.Error())
		return nil
	}
	return body
}

// danglingLink reports whether name, or the nearest directory above it that exists as an entry,
// is a link whose target is missing.
func danglingLink(files fs.FS, name string) bool {
	for {
		if _, err := fs.Lstat(files, name); err == nil {
			_, err := fs.Stat(files, name)
			return errors.Is(err, fs.ErrNotExist)
		}
		i := strings.LastIndexByte(name, '/')
		if i < 0 {
			return false
		}
		name = name[:i]
	}
}

func readObjectPart(files fs.FS, path, field string, optional bool, problem *LoadError) json.RawMessage {
	body := readPart(files, path, optional, problem)
	if body == nil || !validateJSONKeys(body, path, jsonExact, problem) {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(body, &object); err != nil || object == nil {
		problem.add(path, "expected a JSON object")
		return nil
	}
	if field == "hooks" {
		if _, ok := object["modules"]; ok {
			problem.add(path, "modules")
		}
	}
	if raw, ok := object[field]; ok {
		if field == "hooks" {
			for _, key := range slices.Sorted(maps.Keys(object)) {
				switch key {
				case "description", "hooks", "modules":
				default:
					problem.add(path, "event "+key+" must be inside hooks")
				}
			}
		} else if field == "mcpServers" {
			for _, key := range slices.Sorted(maps.Keys(object)) {
				if key != field {
					problem.add(path, fmt.Sprintf("unexpected top-level key %q; server names belong inside mcpServers", key))
				}
			}
		}
		return raw
	}
	// A standalone .mcp.json may be a map of server names without the mcpServers wrapper.
	if field == "mcpServers" {
		return body
	}
	delete(object, "modules")
	// A manifest may point to a bare hooks object as well as a hooks.json file.
	delete(object, "description")
	raw, err := json.Marshal(object)
	if err != nil {
		problem.add(path, err.Error())
		return nil
	}
	return raw
}

func indexAgents(files fs.FS, b Bundle, problem *LoadError) []agentdef.Definition {
	entries, err := fs.ReadDir(files, "agents")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		problem.add("agents/", err.Error())
		return nil
	}
	var agents []agentdef.Definition
	seen := make(map[string]bool)
	for _, ent := range entries {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".md") {
			continue
		}
		path := "agents/" + name
		body := readPart(files, path, false, problem)
		if body == nil {
			continue
		}
		d, err := agentdef.ParseBundleAgent(body)
		if err != nil {
			problem.add(path, err.Error())
			continue
		}
		if d.Name == "" {
			d.Name = strings.TrimSuffix(name, ".md")
		}
		d.Name = b.Name + ":" + d.Name
		// Claude Code does not apply these keys to plugin agents. Refuse rather than
		// silently dropping a guard or a server the author expects to use.
		if d.Hooks != nil {
			problem.add(path, "hooks is not supported in a bundle agent")
		}
		if d.MCPServers != nil {
			problem.add(path, "mcpServers is not supported in a bundle agent")
		}
		if seen[d.Name] {
			problem.add(path, "duplicate agent "+d.Name)
			continue
		}
		seen[d.Name] = true
		d.Path, err = realPath(filepath.Join(b.Root, filepath.FromSlash(path)))
		if err != nil {
			problem.add(path, err.Error())
			continue
		}
		agents = append(agents, d)
	}
	return agents
}
