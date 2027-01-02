package config

import (
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const codexIssuesKey = "codex_issues"

func (c Config) BackendFor(role claim.Role) runtime.Backend {
	if backend, ok := c.WorkerBackends[role]; ok {
		return backend
	}
	return runtime.BackendOmp
}

// CodexIssue reports exact membership in the operator's list.
func (c Config) CodexIssue(issue string) bool {
	return slices.Contains(c.CodexIssues, issue)
}

// BackendForIssue returns the candidate backend before admission and claim checks.
func (c Config) BackendForIssue(issue string, role claim.Role) runtime.Backend {
	if role == claim.RoleImplementer && c.CodexIssue(issue) {
		return runtime.BackendCodex
	}
	return c.BackendFor(role)
}

func (c Config) Backends() []runtime.Backend {
	roles := slices.Clone(claim.Roles)
	if c.ControllerLaunch == ControllerLaunchDaemon {
		roles = append(roles, claim.RoleController)
	}
	var backends []runtime.Backend
	for _, role := range roles {
		if backend := c.BackendFor(role); !slices.Contains(backends, backend) {
			backends = append(backends, backend)
		}
	}
	if len(c.CodexIssues) != 0 && !slices.Contains(backends, runtime.BackendCodex) {
		backends = append(backends, runtime.BackendCodex)
	}
	return backends
}

// CheckCodex checks the settings of each role on Codex. The launcher runs Codex for a role in acp_roles, and the
// daemon's own bridge runs it for the implementer alone.
func (c Config) CheckCodex() error {
	if len(c.CodexIssues) != 0 {
		if err := c.checkScopedCodex(); err != nil {
			return err
		}
		return c.checkCodexRole(codexIssuesKey, true, false)
	}
	for _, role := range claim.RolesByCommand {
		if c.BackendFor(role) != runtime.BackendCodex {
			continue
		}
		field := "worker_backends." + string(role)
		if err := c.checkCodexRole(field, false, c.ACPRole(role)); err != nil {
			return err
		}
	}
	return nil
}

func (c Config) checkCodexRole(field string, scoped, launched bool) error {
	var env map[string]string
	switch {
	case c.Runtime.Tmux != nil:
		env = c.Runtime.Tmux.PaneEnv
		if path := env[runtime.CodexTokenFileVariable]; !filepath.IsAbs(path) || path != filepath.Clean(path) {
			return fmt.Errorf("%s: runtime.tmux.pane_env.%s must name the gateway token file by a clean absolute path", field, runtime.CodexTokenFileVariable)
		}
	case c.Runtime.Actors != nil:
		env = c.Runtime.Actors.Env
		if u, err := url.Parse(env[runtime.CodexURLVariable]); err != nil || u.Scheme != "https" {
			return fmt.Errorf("%s: runtime.actors.env.%s must name the Responses gateway by an https URL: each actor's model token goes to it",
				field, runtime.CodexURLVariable)
		}
	}
	for _, key := range c.ProviderKeys {
		if runtime.ReplacedByCodex(key.Env) {
			return fmt.Errorf("%s: provider_keys.%s would replace the Codex launch's own session environment", field, key.Env)
		}
	}
	if _, err := runtime.ResolveCodexModel(env[runtime.CodexURLVariable], env[runtime.CodexModelVariable]); err != nil {
		return fmt.Errorf("%s: %w", field, err)
	}
	return nil
}

// checkScopedCodex checks that each listed issue can keep its implementer's Codex thread, which
// lives on the issue's volume beside its workspace, for the issue's whole life. Under actors each
// issue's actor keeps its volume, and the workspace on it, from the actor's create until the issue's
// cleanup or an operator's rescue, and no launch deletes it, so only the project of each entry is
// checked. A Kubernetes issue Sandbox keeps its volume only on a microVM with a disk workspace. A tmux
// pane runs on the daemon's host and has no volume of the issue to keep.
func (c Config) checkScopedCodex() error {
	if c.BackendFor(claim.RoleImplementer) != runtime.BackendOmp {
		return fmt.Errorf("%s requires worker_backends.implementer to be omp", codexIssuesKey)
	}
	for _, role := range claim.RolesByCommand {
		if c.BackendFor(role) == runtime.BackendCodex {
			return fmt.Errorf("%s runs Codex in a way of its own, and worker_backends.%s is %s: take one of the two settings out", codexIssuesKey, role, runtime.BackendCodex)
		}
	}
	if c.Runtime.Actors == nil {
		return fmt.Errorf("%s requires actors, whose issue actor keeps the selected issue's workspace", codexIssuesKey)
	}
	for index, issue := range c.CodexIssues {
		if claim.ProjectOfKey(issue) != c.Project {
			return fmt.Errorf("%s entry %d must belong to project %s", codexIssuesKey, index+1, c.Project)
		}
	}
	return nil
}

func readCodexIssues(value *yaml.Node, key string, file *fileConfig) error {
	if file.CodexIssues != nil {
		return fmt.Errorf("%s is set twice", key)
	}
	if value.Kind != yaml.SequenceNode || value.Tag != "!!seq" {
		return fmt.Errorf("%s must be a list of exact issue keys from project, such as [DEMO-123]", key)
	}
	for index, node := range value.Content {
		if node.Kind != yaml.ScalarNode || node.Tag != "!!str" {
			return fmt.Errorf("%s entry %d must be a string", key, index+1)
		}
		issue := node.Value
		project, number, _ := strings.Cut(issue, "-")
		if !claim.IsProjectKey(project) || !claim.IsIssueKey(issue) || strings.HasPrefix(number, "0") {
			return fmt.Errorf("%s entry %d must be an exact issue key, such as DEMO-123", key, index+1)
		}
	}
	issues, err := readIssueKeys(value, key)
	if err != nil {
		return err
	}
	file.CodexIssues = append([]string{}, issues...)
	return nil
}

func roleNotRun(key string, role claim.Role, backend runtime.Backend, info runtime.BackendInfo) error {
	return fmt.Errorf("%s.%s is %s (%s), which runs only %s: %s", key, role, backend, info.Name, info.RunsWhat(), info.Why)
}

func readWorkerBackends(value *yaml.Node, key string) (map[claim.Role]runtime.Backend, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	names := strings.Join(runtime.BackendNames(), ", ")
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of a Legion role to its backend (%s), e.g. {implementer: claude}", key, names)
	}
	backends := map[claim.Role]runtime.Backend{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		roleNode, backendNode := value.Content[i], value.Content[i+1]
		role := claim.Role(roleNode.Value)
		if !nameShape(roleNode.Value) {
			return nil, fmt.Errorf("%s: it must be a Legion role (%s)", unknownKeyAt(roleNode, key), runtime.JoinRoles(claim.RolesByCommand))
		}
		if _, seen := backends[role]; seen {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		var name string
		if backendNode.Kind != yaml.ScalarNode || backendNode.Decode(&name) != nil {
			return nil, fmt.Errorf("%s.%s must be one of %s", key, role, names)
		}
		backend := runtime.Backend(name)
		info, ok := runtime.Backends[backend]
		switch {
		case !ok && !keyShape(name):
			return nil, shapelessWord(lineOf(key+"."+string(role), backendNode), "one of "+names)
		case !ok:
			return nil, fmt.Errorf("%s.%s must be one of %s (got %q)", key, role, names, name)
		case (claim.IsRole(role) || claim.ByCommand(role)) && !info.RunsOrdered(role):
			return nil, roleNotRun(key, role, backend, info)
		}
		backends[role] = backend
	}
	return backends, nil
}

func readIssueKeys(value *yaml.Node, key string) ([]string, error) {
	named, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	var issues []string
	for index, issue := range named {
		earlier := slices.Index(issues, issue)
		switch {
		case !claim.IsIssueKey(issue):
			return nil, fmt.Errorf("%s is not an issue key, such as LEGION-208", entryNamed(key, index, issue))
		case earlier >= 0 && tokenShaped(issue):
			return nil, fmt.Errorf("%s entry %d names the issue entry %d names: an issue is named once", key, index+1, earlier+1)
		case earlier >= 0:
			return nil, fmt.Errorf("%s names %s twice", key, issue)
		}
		issues = append(issues, issue)
	}
	return issues, nil
}
