package config

import (
	"errors"
	"fmt"
	"maps"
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

// ConfiguredRoles names Legion's own roles and every other role worker_backends names.
func (c Config) ConfiguredRoles() []claim.Role {
	roles := append(slices.Clone(claim.Roles), claim.RoleController)
	for _, role := range slices.Sorted(maps.Keys(c.WorkerBackends)) {
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	return roles
}

// RolesOn names the roles the deployment runs on the backend.
func (c Config) RolesOn(backend runtime.Backend) []claim.Role {
	var on []claim.Role
	for _, role := range c.ConfiguredRoles() {
		if c.BackendFor(role) == backend {
			on = append(on, role)
		}
	}
	return on
}

func (c Config) Backends() []runtime.Backend {
	var backends []runtime.Backend
	for _, role := range c.ConfiguredRoles() {
		if role == claim.RoleController && c.ControllerLaunch != ControllerLaunchDaemon {
			continue
		}
		if backend := c.BackendFor(role); !slices.Contains(backends, backend) {
			backends = append(backends, backend)
		}
	}
	return backends
}

const codexNoCredential = "%s: Codex has no credential: set model_key_command to the command that prints one, or %s"

// CheckCodex refuses a deployment that puts a role on Codex and leaves out what Codex needs, its gateway credential included.
func (c Config) CheckCodex() error {
	roles := c.RolesOn(runtime.BackendCodex)
	if len(roles) == 0 {
		return nil
	}
	where := workerBackendKeys(roles)
	var env map[string]string
	switch {
	case c.Runtime.Kubernetes != nil:
		block := c.Runtime.Kubernetes
		env = block.Pod.Env
		sandbox := block.Sandbox
		if !sandbox.AnyMicroVM() || sandbox.MicroVM == nil || !sandbox.MicroVM.KeepVolume {
			return fmt.Errorf("%s: Kubernetes Codex needs a microVM with runtime.kubernetes.sandbox.microvm.keep_volume: true", where)
		}
		if err := c.CheckKubernetesCodexIdentity(); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if c.ModelKeyCommand == "" && !codexGatewayProjection(block.Pod) {
			return fmt.Errorf(codexNoCredential, where, "have a rotating service account token projected at "+runtime.CodexPodTokenFile)
		}
	case c.Runtime.Tmux != nil:
		env = c.Runtime.Tmux.PaneEnv
		path := env[runtime.CodexTokenFileVariable]
		if c.ModelKeyCommand == "" && path == "" {
			return fmt.Errorf(codexNoCredential, where, "name the file that holds one in runtime.tmux.pane_env."+runtime.CodexTokenFileVariable)
		}
		if path != "" && (!filepath.IsAbs(path) || path != filepath.Clean(path)) {
			return fmt.Errorf("%s: runtime.tmux.pane_env.%s must name the gateway token file by a clean absolute path", where, runtime.CodexTokenFileVariable)
		}
	}
	for _, key := range c.ProviderKeys {
		if runtime.ReplacedByCodex(key.Env) {
			return fmt.Errorf("%s: provider_keys.%s would replace the Codex launch's own session environment", where, key.Env)
		}
	}
	if _, err := runtime.ResolveCodexModel(env[runtime.CodexURLVariable], env[runtime.CodexModelVariable]); err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return nil
}

func workerBackendKeys(roles []claim.Role) string {
	keys := make([]string, len(roles))
	for i, role := range roles {
		keys[i] = workerBackendsKey + "." + string(role)
	}
	return strings.Join(keys, ", ")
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
		return nil, fmt.Errorf("%s must be a mapping of a role to its backend (%s), e.g. {implementer: claude}", key, names)
	}
	backends := map[claim.Role]runtime.Backend{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		roleNode, backendNode := value.Content[i], value.Content[i+1]
		role := claim.Role(roleNode.Value)
		if !nameShape(roleNode.Value) {
			return nil, fmt.Errorf("%s: %s", unknownKeyAt(roleNode, key), workerBackendRoleWords)
		}
		if _, seen := backends[role]; seen {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		var name string
		if backendNode.Kind != yaml.ScalarNode || backendNode.Decode(&name) != nil {
			return nil, fmt.Errorf("%s.%s must be one of %s", key, role, names)
		}
		backend := runtime.Backend(name)
		switch _, ok := runtime.Backends[backend]; {
		case !ok && !keyShape(name):
			return nil, shapelessWord(lineOf(key+"."+string(role), backendNode), "one of "+names)
		case !ok:
			return nil, fmt.Errorf("%s.%s must be one of %s (got %q)", key, role, names, name)
		}
		backends[role] = backend
	}
	return backends, nil
}
