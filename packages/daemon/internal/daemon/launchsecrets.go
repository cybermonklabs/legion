package daemon

import (
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type launchSecret struct {
	name string
	read func() (string, error)
}

func launchSecrets(cfg config.Config, lookup func(string) (string, bool)) []launchSecret {
	var secrets []launchSecret
	if cfg.EnvoyTokenFile != "" {
		secrets = append(secrets, launchSecret{"ENVOY_TOKEN", func() (string, error) {
			return config.ReadSecretPointer("envoy_token_file", cfg.EnvoyTokenFile)
		}})
	}
	if cfg.GitOrigin.CAFile != "" {
		secrets = append(secrets, launchSecret{workspace.GitOriginCASecret, func() (string, error) {
			return readGitOriginCA(cfg.GitOrigin.CAFile)
		}})
	}
	if natsauth.Configured(cfg.NatsNkeySeedFile, lookup) {
		secrets = append(secrets, launchSecret{natsauth.SeedVariable, func() (string, error) {
			return natsauth.Seed(cfg.NatsNkeySeedFile, lookup)
		}})
	}
	return secrets
}

func readLaunchSecrets(cfg config.Config, lookup func(string) (string, bool)) (map[string]string, error) {
	secrets := map[string]string{}
	for _, secret := range launchSecrets(cfg, lookup) {
		value, err := secret.read()
		if err != nil {
			return nil, err
		}
		secrets[secret.name] = value
	}
	return secrets, nil
}

func launchSecretNames(cfg config.Config, lookup func(string) (string, bool)) []string {
	var names []string
	for _, secret := range launchSecrets(cfg, lookup) {
		names = append(names, secret.name)
	}
	if cfg.ModelKeyCommand != "" {
		names = append(names, runtime.ClaudeModelKeyCommandSecret)
	}
	return names
}

func checkOperatorConfig(cfg config.Config, lookup func(string) (string, bool)) ([]string, error) {
	names := launchSecretNames(cfg, lookup)
	for _, key := range cfg.ProviderKeys {
		if slices.Contains(names, key.Env) {
			return nil, fmt.Errorf("provider_keys names %s, the launch secret every launch carries behind its %s_FILE pointer: a provider key may not name a launch secret", key.Env, key.Env)
		}
	}
	if cfg.Runtime.Kubernetes == nil {
		return nil, nil
	}
	audience := ""
	if broker := cfg.Runtime.Kubernetes.AgentSecrets; broker != nil {
		audience = broker.ExchangeAudience
	}
	exchange := sandbox.ExchangeOf(audience, cfg.DispatchTokenBroker)
	if err := checkProgramFiles(cfg, names, exchange); err != nil {
		return nil, err
	}
	pod := sandbox.Pod(cfg.Runtime.Kubernetes.Pod)
	roles := slices.Clone(claim.Roles)
	microVM := cfg.Runtime.Kubernetes.Sandbox.MicroVM
	blockWork := microVM != nil && microVM.BlockWork != nil
	if err := sandbox.CheckPod(pod, roles, providerSecretKeys(cfg.ProviderKeys), workerImageTools, names, providersSecrets(cfg, lookup),
		cfg.Runtime.Kubernetes.SessionStore, exchange, blockWork); err != nil {
		return nil, err
	}
	return sandbox.PodVolumeWarnings(pod, roles), nil
}

func checkProgramFiles(cfg config.Config, launchSecrets []string, exchange sandbox.PodExchange) error {
	for _, name := range slices.Sorted(maps.Keys(cfg.AgentPrograms)) {
		program := cfg.AgentPrograms[name]
		if err := sandbox.CheckProgramFile(program.Launch, sandbox.Pod(cfg.Runtime.Kubernetes.Pod), providerSecretKeys(cfg.ProviderKeys), launchSecrets, exchange); err != nil {
			return fmt.Errorf("agent_programs.%s: the file %s %w", name, program.File, err)
		}
	}
	return nil
}

func environLookup(environ []string) func(string) (string, bool) {
	return func(name string) (string, bool) { return envValue(environ, name) }
}

func (o overrides) environment() []string {
	if o.environ == nil {
		return os.Environ()
	}
	return o.environ
}
