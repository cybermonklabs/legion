package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// codexBinary is Codex in the worker image.
const codexBinary = "/opt/legion/codex/bin/codex"

type codexInputs struct {
	base        string
	commandFile string
	model       runtime.CodexModel
}

func (l launch) runsCodex() bool { return runtime.Of(l.spec.Backend) == runtime.BackendCodex }

var errCodexMessages = errors.New("only Envoy's own program brings Codex its messages, and it cannot run here: it needs " +
	"/opt/legion/bin/envoy-agent in the worker image, the role's own login at Envoy (NATS_AUTH=broker) and no ENVOY_NATIVE_NATS_URL")

func (r *Runtime) codexInputs(l launch) (codexInputs, error) {
	if !l.brokersDispatch(r) {
		return codexInputs{}, errors.New("Codex requires a brokered Dispatch credential backed by its role pod's projected exchange identity")
	}
	base := r.pod.Env[runtime.CodexURLVariable]
	model, err := runtime.ResolveCodexModel(base, cmp.Or(l.spec.Model, r.pod.Env[runtime.CodexModelVariable]))
	if err != nil {
		return codexInputs{}, err
	}
	inputs := codexInputs{base: base, model: model}
	if _, set := l.spec.Secrets[runtime.ClaudeModelKeyCommandSecret]; set {
		inputs.commandFile = generationDir(l.spec.Generation) + "/" + runtime.ClaudeModelKeyCommandSecret
		return inputs, nil
	}
	if _, token := codexProjectionAt(r.pod.VolumeMounts, r.pod.Volumes, runtime.CodexPodTokenFile); token == nil {
		return codexInputs{}, fmt.Errorf("Codex requires a projected model gateway token at %s", runtime.CodexPodTokenFile)
	}
	return inputs, nil
}

func (r *Runtime) checkCodexPodIdentity(l launch, pod *corev1.Pod) error {
	if !l.runsCodex() {
		return nil
	}
	mounts, _ := roleMounts(pod.Spec, l.spec.Role)
	_, accountChanged := accountDrift(pod, l.kind.serviceAccount(r))
	_, wantGateway := codexProjectionAt(r.pod.VolumeMounts, r.pod.Volumes, runtime.CodexPodTokenFile)
	_, gateway := codexProjectionAt(mounts, pod.Spec.Volumes, runtime.CodexPodTokenFile)
	var reason string
	switch {
	case accountChanged:
		reason = "uses a different ServiceAccount for the Codex role's projected identity"
	case !r.podCarriesCodexBroker(l, pod.Spec, mounts):
		reason = "lacks the configured projected Codex broker identity"
	case l.codex.commandFile == "" && (wantGateway == nil || gateway == nil || gateway.Audience != wantGateway.Audience):
		reason = "lacks the configured projected Codex model gateway token"
	default:
		return nil
	}
	return fmt.Errorf("launch %s: %w", l.spec.Claim, &runtime.AwaitingPodRound{
		Pod:    r.locatorFor(l.spec.Claim, l.spec.Role, pod.UID, l.spec.Generation),
		Reason: fmt.Sprintf("pod %s %s; replace the pod before starting Codex", pod.Name, reason),
	})
}

func (r *Runtime) podCarriesCodexBroker(l launch, pod corev1.PodSpec, mounts []corev1.VolumeMount) bool {
	if !l.brokersDispatch(r) || !r.tradesIn(&pod, launcherOf(l.slot())) {
		return false
	}
	for _, want := range []struct{ name, file, audience string }{
		{agentSecretsTokenVolume, AgentSecretsTokenDir + "/" + AgentSecretsTokenFile, r.agentSecrets.Audience},
		{agentSecretsExchangeVolume, AgentSecretsExchangeDir + "/" + AgentSecretsExchangeFile, r.agentSecrets.ExchangeAudience},
	} {
		if name, token := codexProjectionAt(mounts, pod.Volumes, want.file); name != want.name || token == nil || token.Audience != want.audience {
			return false
		}
	}
	keysDir := filepath.Join(RolesDir, launcher.RoleBrokerKeysDir)
	keys := holderMount(mounts, keysDir)
	return keys != nil && keys.Name == roleBrokerKeysVolume && keys.MountPath == keysDir &&
		keys.SubPath == "" && keys.SubPathExpr == "" && !keys.ReadOnly
}

func codexProjectionAt(mounts []corev1.VolumeMount, volumes []corev1.Volume, file string) (string, *corev1.ServiceAccountTokenProjection) {
	mount := holderMount(mounts, file)
	if mount == nil || mount.SubPath != "" || mount.SubPathExpr != "" {
		return "", nil
	}
	if file == runtime.CodexPodTokenFile && mount.MountPath != filepath.Dir(file) {
		return "", nil
	}
	for _, volume := range volumes {
		if volume.Name != mount.Name || volume.Projected == nil {
			continue
		}
		for _, source := range volume.Projected.Sources {
			if token := source.ServiceAccountToken; token != nil && filepath.Join(mount.MountPath, token.Path) == file {
				return volume.Name, token
			}
		}
	}
	return "", nil
}
