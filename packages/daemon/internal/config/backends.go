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

func (c Config) BackendFor(role claim.Role) runtime.Backend {
	if backend, ok := c.WorkerBackends[role]; ok {
		return backend
	}
	return runtime.BackendOmp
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
	return backends
}

func (c Config) CheckCodex() error {
	if c.BackendFor(claim.RoleImplementer) != runtime.BackendCodex {
		return nil
	}
	var env map[string]string
	switch {
	case c.Runtime.Kubernetes != nil:
		block := c.Runtime.Kubernetes
		env = block.Pod.Env
		sandbox := block.Sandbox
		if !sandbox.AnyMicroVM() || sandbox.MicroVM == nil || !sandbox.MicroVM.KeepVolume {
			return fmt.Errorf("worker_backends.implementer: Kubernetes Codex needs a microVM with runtime.kubernetes.sandbox.microvm.keep_volume: true")
		}
		if err := c.CheckKubernetesCodexIdentity(); err != nil {
			return fmt.Errorf("worker_backends.implementer: %w", err)
		}
		if !codexGatewayProjection(block.Pod) {
			return fmt.Errorf("worker_backends.implementer: Kubernetes Codex needs a rotating service account token projected at %s", runtime.CodexPodTokenFile)
		}
	case c.Runtime.Tmux != nil:
		env = c.Runtime.Tmux.PaneEnv
		if path := env[runtime.CodexTokenFileVariable]; !filepath.IsAbs(path) || path != filepath.Clean(path) {
			return fmt.Errorf("worker_backends.implementer: runtime.tmux.pane_env.%s must name the gateway token file by a clean absolute path", runtime.CodexTokenFileVariable)
		}
	}
	for _, key := range c.ProviderKeys {
		if runtime.ReplacedByCodex(key.Env) {
			return fmt.Errorf("worker_backends.implementer: provider_keys.%s would replace the Codex launch's own session environment", key.Env)
		}
	}
	if _, err := runtime.ResolveCodexModel(env[runtime.CodexURLVariable], env[runtime.CodexModelVariable]); err != nil {
		return fmt.Errorf("worker_backends.implementer: %w", err)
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

func readWorkerBackends(value *yaml.Node, key string) (map[claim.Role]runtime.Backend, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	names := strings.Join(runtime.BackendNames(), ", ")
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of an issue role to its backend (%s), e.g. {implementer: claude}", key, names)
	}
	backends := map[claim.Role]runtime.Backend{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		roleNode, backendNode := value.Content[i], value.Content[i+1]
		role := claim.Role(roleNode.Value)
		if !nameShape(roleNode.Value) {
			return nil, fmt.Errorf("%s: it must be an issue role (%s)", unknownKeyAt(roleNode, key), runtime.JoinRoles(claim.Roles))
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
		case claim.IsRole(role) && !info.Runs(role):
			return nil, fmt.Errorf("%s.%s is %s (%s), which runs only %s: %s", key, role, backend, info.Name, info.RunsWhat(), info.Why)
		}
		backends[role] = backend
	}
	return backends, nil
}
