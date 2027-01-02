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

const keptPodsKey = "kept_pods"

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

// CheckCodex checks the settings of each role on Codex.
func (c Config) CheckCodex() error {
	for _, role := range claim.LegionRoles {
		if c.BackendFor(role) != runtime.BackendCodex {
			continue
		}
		if err := c.checkCodexRole("worker_backends." + string(role)); err != nil {
			return err
		}
	}
	return nil
}

// checkAgents checks what an agent needs that is a program of the launcher and reads its task from Dispatch.
func checkAgents(cfg Config) error {
	if cfg.ControllerLaunch != ControllerLaunchDaemon && cfg.BackendFor(claim.RoleController) != runtime.BackendOmp {
		return fmt.Errorf("worker_backends.%s is %s, which needs controller: daemon: a controller that a person starts runs in that person's own Oh My Pi",
			claim.RoleController, cfg.BackendFor(claim.RoleController))
	}
	k := cfg.Runtime.Kubernetes
	switch {
	case k == nil && cfg.DispatchURL != "" && cfg.DispatchTokenFile == "":
		return fmt.Errorf("dispatch_url needs dispatch_token_file under runtime %s: the file holds the token that each agent and its launcher present to Dispatch", cfg.Runtime.Name)
	case k == nil:
		return nil
	case !k.AgentSecrets.RegistersPodSessions():
		return fmt.Errorf("runtime kubernetes needs %s.exchange_audience: the daemon registers the key of each pod's agent, with which the agent reads its task and the architect registers its plan",
			agentSecretsKey)
	case k.Sandbox.selectsVirtual():
		return fmt.Errorf("%s selects issues or repositories, and the launcher runs no agent program in a virtual workspace so far: empty the selection", virtualKey)
	}
	return nil
}

func (c Config) checkCodexRole(field string) error {
	var env map[string]string
	switch {
	case c.Runtime.Kubernetes != nil:
		block := c.Runtime.Kubernetes
		env = block.Pod.Env
		if err := c.CheckKubernetesCodexIdentity(); err != nil {
			return fmt.Errorf("%s: %w", field, err)
		}
		switch {
		case !codexGatewayProjection(block.Pod) && c.ModelKeyCommand == "":
			return fmt.Errorf("%s: Codex has no key for its model gateway: set model_key_command to a command that prints one, or project a rotating service account token at %s", field, runtime.CodexPodTokenFile)
		case env["NATS_AUTH"] != "broker":
			return fmt.Errorf("%s: only Envoy's own program brings Codex its messages, and it needs runtime.kubernetes.pod.env.NATS_AUTH: broker", field)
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

func readKeptPods(value *yaml.Node, key string, file *fileConfig) error {
	if file.KeptPods != nil {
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
	file.KeptPods = append([]string{}, issues...)
	return nil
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
			return nil, fmt.Errorf("%s: it must be a Legion role (%s)", unknownKeyAt(roleNode, key), runtime.JoinRoles(claim.LegionRoles))
		}
		if _, seen := backends[role]; seen {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		var name string
		if backendNode.Kind != yaml.ScalarNode || backendNode.Decode(&name) != nil {
			return nil, fmt.Errorf("%s.%s must be one of %s", key, role, names)
		}
		backend := runtime.Backend(name)
		_, ok := runtime.Backends[backend]
		switch {
		case !ok && !keyShape(name):
			return nil, shapelessWord(lineOf(key+"."+string(role), backendNode), "one of "+names)
		case !ok:
			return nil, fmt.Errorf("%s.%s must be one of %s (got %q)", key, role, names, name)
		}
		backends[role] = backend
	}
	return backends, nil
}
