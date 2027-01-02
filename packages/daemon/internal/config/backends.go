package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	codexIssuesKey = "codex_issues"
	keptPodsKey    = "kept_pods"
)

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
	case c.Runtime.Kubernetes != nil:
		block := c.Runtime.Kubernetes
		env = block.Pod.Env
		sandbox := block.Sandbox
		if !scoped && !launched && (!sandbox.AnyMicroVM() || sandbox.MicroVM == nil || !sandbox.MicroVM.KeepVolume) {
			return fmt.Errorf("%s: Kubernetes Codex needs a microVM with runtime.kubernetes.sandbox.microvm.keep_volume: true", field)
		}
		if !scoped && !launched && sandbox.MicroVM.KeepVolumeLimit != nil {
			return fmt.Errorf("%s: Kubernetes Codex needs a kept volume for every issue, and runtime.kubernetes.sandbox.microvm.keep_volume_limit would make some issue Sandboxes without one", field)
		}
		if err := c.CheckKubernetesCodexIdentity(); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		projected := codexGatewayProjection(block.Pod)
		switch {
		case launched && !projected && c.ModelKeyCommand == "":
			return fmt.Errorf("%s: Codex has no key for its model gateway: set model_key_command to a command that prints one, or project a rotating service account token at %s", field, runtime.CodexPodTokenFile)
		case !launched && !projected:
			return fmt.Errorf("%s: Kubernetes Codex needs a rotating service account token projected at %s", field, runtime.CodexPodTokenFile)
		case launched && env["NATS_AUTH"] != "broker":
			return fmt.Errorf("%s: only Envoy's own program brings this Codex its messages, and it needs runtime.kubernetes.pod.env.NATS_AUTH: broker", field)
		}
	case c.Runtime.Tmux != nil:
		env = c.Runtime.Tmux.PaneEnv
		if path := env[runtime.CodexTokenFileVariable]; !filepath.IsAbs(path) || path != filepath.Clean(path) {
			return fmt.Errorf("%s: runtime.tmux.pane_env.%s must name the gateway token file by a clean absolute path", field, runtime.CodexTokenFileVariable)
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

func (c Config) checkScopedCodex() error {
	if c.BackendFor(claim.RoleImplementer) != runtime.BackendOmp {
		return fmt.Errorf("%s requires worker_backends.implementer to be omp", codexIssuesKey)
	}
	for _, role := range claim.RolesByCommand {
		if c.BackendFor(role) == runtime.BackendCodex {
			return fmt.Errorf("%s runs Codex in a way of its own, and worker_backends.%s is %s: take one of the two settings out", codexIssuesKey, role, runtime.BackendCodex)
		}
	}
	if c.Runtime.Kubernetes == nil {
		return fmt.Errorf("%s requires Kubernetes to retain the selected issue's workspace", codexIssuesKey)
	}
	sandbox := c.Runtime.Kubernetes.Sandbox
	for index, issue := range c.CodexIssues {
		entry := index + 1
		switch {
		case claim.ProjectOfKey(issue) != c.Project:
			return fmt.Errorf("%s entry %d must belong to project %s", codexIssuesKey, entry, c.Project)
		case sandbox.MicroVM == nil || !sandbox.runsInMicroVM(issue):
			return fmt.Errorf("%s entry %d needs a microVM. Check %s.type and %s.canary_issues", codexIssuesKey, entry, sandboxKey, sandboxKey)
		case sandbox.VirtualWorkspace(issue, ""):
			return fmt.Errorf("%s entry %d needs a retained disk workspace and is named in %s.issues", codexIssuesKey, entry, virtualKey)
		}
	}
	return nil
}

// CheckKubernetesCodexIdentity checks the broker settings required by a Codex role pod.
func (c Config) CheckKubernetesCodexIdentity() error {
	if !c.DispatchTokenBroker {
		return errors.New("Kubernetes Codex requires dispatch_token_broker: true for its role's own Dispatch credential")
	}
	k := c.Runtime.Kubernetes
	if k == nil || k.AgentSecrets == nil || k.AgentSecrets.ExchangeAudience == "" {
		return errors.New("Kubernetes Codex requires runtime.kubernetes.agent_secrets.exchange_audience for its role pod's projected broker identity")
	}
	return nil
}

func codexGatewayProjection(pod PodConfig) bool {
	for _, mount := range pod.VolumeMounts {
		if mount.MountPath != filepath.Dir(runtime.CodexPodTokenFile) || mount.SubPath != "" || mount.SubPathExpr != "" {
			continue
		}
		for _, volume := range pod.Volumes {
			if volume.Name != mount.Name || volume.Projected == nil {
				continue
			}
			for _, source := range volume.Projected.Sources {
				if token := source.ServiceAccountToken; token != nil &&
					token.Path == filepath.Base(runtime.CodexPodTokenFile) {
					return true
				}
			}
		}
	}
	return false
}

func (c Config) checkKeptPods() error {
	if len(c.KeptPods) != 0 && c.Runtime.Kubernetes == nil {
		return fmt.Errorf("%s needs the Kubernetes runtime, which alone runs an issue in a pod", keptPodsKey)
	}
	for index, issue := range c.KeptPods {
		if claim.ProjectOfKey(issue) != c.Project {
			return fmt.Errorf("%s entry %d must belong to project %s", keptPodsKey, index+1, c.Project)
		}
	}
	return nil
}

func readCodexIssues(value *yaml.Node, key string, file *fileConfig) error {
	return readProjectIssues(value, key, &file.CodexIssues)
}

func readKeptPods(value *yaml.Node, key string, file *fileConfig) error {
	return readProjectIssues(value, key, &file.KeptPods)
}

func readProjectIssues(value *yaml.Node, key string, into *[]string) error {
	if *into != nil {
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
	*into = append([]string{}, issues...)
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
