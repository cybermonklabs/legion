package sandbox

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var codexInstall = runtime.CodexInstall{
	Binary: "/opt/legion/codex/bin/codex", Bun: "/usr/local/bin/bun", Plugin: "/opt/legion/codex-envoy",
	RoleEntry: "/opt/legion/claude-envoy/" + runtime.CodexRoleEntry,
	Adapter:   "/opt/legion/codex-acp/node_modules/@agentclientprotocol/codex-acp/dist/index.js",
}

type codexInputs struct {
	home, work, base, legion string
	model                    runtime.CodexModel
	credential               runtime.CodexCredential
	writableRoots            []string
}

func (l launch) runsCodex() bool { return runtime.Of(l.spec.Backend) == runtime.BackendCodex }

var errCodexVolume = errors.New("Codex requires a kept issue volume (a non-virtual microVM with runtime.kubernetes.sandbox.microvm.keep_volume: true)")

var errCodexControllerMicroVM = errors.New("Codex requires the controller's pod to run in a microVM (runtime.kubernetes.sandbox.type: microvm)")

var errCodexControllerVolume = errors.New("Codex requires a disk that outlives its pod, and the controller's Sandbox claims no volume of its own")

func (l launch) checkCodexVirtualVolume(existing *sandbox) error {
	if l.runsCodex() && l.virtual != nil && (existing == nil || !ownsKeptVolume(existing)) {
		return errCodexVolume
	}
	return nil
}

func codexDiskOwned(kind podKind, s *sandbox) bool {
	if _, controller := kind.(controllerPod); controller {
		return ownsTreeDisk(s)
	}
	return ownsKeptVolume(s)
}

func (k issuePod) checkCodexDisk(_ *Runtime, l launch) error {
	if !keptVolume(k, l.microVM, false) {
		return errCodexVolume
	}
	return nil
}

func (issuePod) codexRoots(l launch, work string) ([]string, error) {
	located, err := workspace.Location(TreeRoot, l.spec.Repository, l.spec.Issue)
	if err != nil {
		return nil, err
	}
	return []string{filepath.Join(located.Clone, ".git"), filepath.Join(located.Clone, ".jj"), filepath.Dir(located.Dir), work}, nil
}

func (issuePod) brokerKeys(*Runtime, claim.Role) (string, string) {
	return RolesDir + "/" + launcher.RoleBrokerKeysDir, roleBrokerKeysVolume
}

func (controllerPod) checkCodexDisk(r *Runtime, l launch) error {
	if l.microVM == nil {
		return errCodexControllerMicroVM
	}
	if templates, source := l.kind.disk(r, l); source.PersistentVolumeClaim == nil || !holdsTreeDisk(templates) {
		return errCodexControllerVolume
	}
	return nil
}

func (controllerPod) codexRoots(_ launch, work string) ([]string, error) {
	return []string{TreeRoot, work}, nil
}

func (controllerPod) brokerKeys(r *Runtime, role claim.Role) (string, string) {
	dir := AgentSecretsKeyDir
	if r.sessionWriterAudience() != "" {
		dir = roleDir(role) + "/" + launcher.RoleAgentSecretsDir
	}
	return dir, roleVolume(claim.SlotVolumeAgentSecretsKey, role)
}

func (r *Runtime) codexInputs(l launch) (codexInputs, error) {
	if err := l.kind.checkCodexDisk(r, l); err != nil {
		return codexInputs{}, err
	}
	if !l.brokersDispatch(r) {
		return codexInputs{}, errors.New("Codex requires a brokered Dispatch credential backed by its role pod's projected exchange identity")
	}
	base := r.pod.Env[runtime.CodexURLVariable]
	model, err := runtime.ResolveCodexModel(base, cmp.Or(l.spec.Model, r.pod.Env[runtime.CodexModelVariable]))
	if err != nil {
		return codexInputs{}, err
	}
	credential := runtime.CodexCredential{Command: r.modelKeyCommand}
	if _, token := codexProjectionAt(r.pod.VolumeMounts, r.pod.Volumes, runtime.CodexPodTokenFile); token != nil {
		credential.TokenFile = runtime.CodexPodTokenFile
	}
	if credential == (runtime.CodexCredential{}) {
		return codexInputs{}, fmt.Errorf("Codex has no credential: set model_key_command to the command that prints one, or have a rotating service account token projected at %s", runtime.CodexPodTokenFile)
	}
	root := filepath.Join(roleStateHome(l.slot()), "codex", string(l.spec.Claim))
	home, err := runtime.CodexHome(root, l.spec)
	if err != nil {
		return codexInputs{}, err
	}
	work := filepath.Join(root, "work")
	writableRoots, err := l.kind.codexRoots(l, work)
	if err != nil {
		return codexInputs{}, err
	}
	return codexInputs{home: home, work: work, base: base, model: model, credential: credential, legion: r.tools.Legion, writableRoots: writableRoots}, nil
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
	case wantGateway == nil && gateway != nil:
		reason = "carries a projected Codex model gateway token its deployment no longer configures"
	case wantGateway != nil && (gateway == nil || gateway.Audience != wantGateway.Audience):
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
	keysDir, keysVolume := l.kind.brokerKeys(r, launcherOf(l.slot()))
	keys := holderMount(mounts, keysDir)
	return keys != nil && keys.Name == keysVolume && keys.MountPath == keysDir &&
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
