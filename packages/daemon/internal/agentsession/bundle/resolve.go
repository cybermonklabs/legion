package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
)

type Extensions struct {
	Hooks      []hooks.Spec
	MCPServers []mcpclient.ServerSpec
	Skills     []agentdef.Skill
	Agents     []agentdef.Definition
	Digest     string
}

// Resolve merges deployment, selected bundle and root definition extensions, in that order.
// Workspace files never provide extensions. A client definition may add only HTTP servers
// without access to deployment credentials.
func Resolve(root agentdef.Definition, clientSupplied bool, c Config, bundles []Bundle, workspace string) (Extensions, error) {
	if err := checkWorkspaceSources(c.Path, root.Path, bundles, workspace); err != nil {
		return Extensions{}, err
	}
	h, s, problem := deployment(c)
	if len(problem.Parts) != 0 {
		return Extensions{}, problem
	}
	ext := Extensions{Hooks: h, MCPServers: s}
	available, err := indexBundleNames(bundles)
	if err != nil {
		return Extensions{}, err
	}
	for _, b := range bundles {
		if !selectsBundle(root, b.Name) {
			continue
		}
		ext.Hooks = append(ext.Hooks, b.Hooks...)
		ext.MCPServers = append(ext.MCPServers, b.MCPServers...)
		ext.Skills = append(ext.Skills, b.Skills...)
		ext.Agents = append(ext.Agents, b.Agents...)
	}
	problem = &LoadError{Path: definitionSource(root)}
	if !clientSupplied {
		checkSelectedBundles(root, available, problem)
	}
	dh, ds := definitionParts(root, clientSupplied, problem)
	ext.Hooks = append(ext.Hooks, dh...)
	ext.MCPServers = append(ext.MCPServers, ds...)
	if len(problem.Parts) != 0 {
		return Extensions{}, problem
	}
	if err := checkServerNames(ext.MCPServers); err != nil {
		return Extensions{}, err
	}
	encoded, err := json.Marshal(ext)
	if err != nil {
		return Extensions{}, fmt.Errorf("encode extensions for digest: %w", err)
	}
	sum := sha256.Sum256(encoded)
	ext.Digest = hex.EncodeToString(sum[:])
	return ext, nil
}

func selectsBundle(def agentdef.Definition, name string) bool {
	return def.Bundles == nil || slices.Contains(def.Bundles, name)
}

func checkSelectedBundles(def agentdef.Definition, available map[string]bool, problem *LoadError) {
	for _, name := range def.Bundles {
		if !available[name] {
			problem.add("bundles", fmt.Sprintf("bundle %q is not installed", name))
		}
	}
}

func checkWorkspaceSources(configPath, defPath string, bundles []Bundle, workspace string) error {
	if workspace == "" {
		return nil
	}
	realWorkspace, err := workspacePath(workspace)
	if err != nil {
		return fmt.Errorf("workspace %s: %w", workspace, err)
	}
	paths := []string{configPath, defPath}
	for _, b := range bundles {
		paths = append(paths, b.Root)
	}
	for _, path := range paths {
		if path != "" {
			if err := outsideWorkspace(path, realWorkspace); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidateClientDefinition checks a definition before the gateway stores it. Clients
// cannot supply hooks, select bundles, or use server credentials from the deployment.
func ValidateClientDefinition(def agentdef.Definition) error {
	problem := &LoadError{Path: definitionSource(def)}
	definitionParts(def, true, problem)
	if len(problem.Parts) != 0 {
		return problem
	}
	return nil
}

func definitionSource(def agentdef.Definition) string {
	if def.Path != "" {
		return def.Path
	}
	if def.Name != "" {
		return "definition " + def.Name
	}
	return "definition"
}

func definitionParts(def agentdef.Definition, clientSupplied bool, problem *LoadError) ([]hooks.Spec, []mcpclient.ServerSpec) {
	src := hooks.Source{Kind: hooks.SourceDefinition, Name: def.Name}
	if clientSupplied {
		src.Kind = mcpclient.SourceClient
	}
	var h []hooks.Spec
	if clientSupplied && def.Bundles != nil {
		problem.add("bundles", "not allowed in a client definition")
	}
	if clientSupplied && def.Hooks != nil {
		problem.add("hooks", "not allowed in a client definition")
	} else {
		h = parseHooks(src, "hooks", jsonObject(def.Hooks, "hooks", problem), problem)
	}
	s := parseServers(src, "mcpServers", jsonObject(def.MCPServers, "mcpServers", problem), clientSupplied, problem)
	return h, s
}

func indexBundleNames(bundles []Bundle) (map[string]bool, error) {
	available := make(map[string]bool, len(bundles))
	for _, b := range bundles {
		if available[b.Name] {
			return nil, fmt.Errorf("duplicate bundle %q", b.Name)
		}
		available[b.Name] = true
	}
	return available, nil
}

func checkServerNames(specs []mcpclient.ServerSpec) error {
	seen := make(map[string]hooks.Source, len(specs))
	for _, s := range specs {
		if other, ok := seen[s.Name]; ok {
			return fmt.Errorf("MCP server %q is in both %s %s and %s %s", s.Name, other.Kind, other.Name, s.Source.Kind, s.Source.Name)
		}
		seen[s.Name] = s.Source
	}
	return nil
}

// CheckSource returns the source's real path, refusing a source inside the workspace. Call it
// before reading a source when the workspace is already known, not just after loading it.
func CheckSource(path, workspace string) (string, error) {
	source, err := realPath(path)
	if err != nil || workspace == "" {
		return source, err
	}
	realWorkspace, err := workspacePath(workspace)
	if err != nil {
		return "", fmt.Errorf("workspace %s: %w", workspace, err)
	}
	if err := outsideWorkspace(source, realWorkspace); err != nil {
		return "", err
	}
	return source, nil
}

// Loaded sources may have been replaced by the time a session starts. Compare the
// recorded real path rather than looking up the file as it exists now.
func outsideWorkspace(source, realWorkspace string) error {
	rel, err := filepath.Rel(realWorkspace, source)
	if err != nil {
		return err
	}
	if filepath.IsLocal(rel) {
		return fmt.Errorf("extension source %s is inside workspace %s", source, realWorkspace)
	}
	return nil
}

func realPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

func workspacePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if errors.Is(err, fs.ErrNotExist) {
		// A split driver's workspace may exist only on the executor host. There is no
		// local workspace tree to read, but still check the path the executor named.
		return abs, nil
	}
	return resolved, err
}

// CheckBundleSet rejects names that cannot coexist with all the bundles selected.
func CheckBundleSet(bundles []Bundle) error {
	if _, err := indexBundleNames(bundles); err != nil {
		return err
	}
	var servers []mcpclient.ServerSpec
	for _, b := range bundles {
		servers = append(servers, b.MCPServers...)
	}
	return checkServerNames(servers)
}
