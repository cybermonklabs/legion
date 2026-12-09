package sandbox

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.LaunchOverlayReader = (*Runtime)(nil)

// LaunchOverlays reads the complete PI_CONFIG_FILES list that a launch under token gives role.
// Where token's Sandbox runs a live pod, the list is the one a launch that keeps that pod tells.
// It uses the launcher's retained-pod filtering (keptOverlays) without preparing or changing a launch.
// It does not decide whether a launch keeps that pod: a launch can still replace it.
// Where no live pod stands, the list is the configured operator, role and variant overlays.
// A stopped claim needs no locator: its token names the Sandbox that can still hold its pod.
func (r *Runtime) LaunchOverlays(_ context.Context, token claim.Token, role claim.Role, variants []runtime.Variant) ([]string, error) {
	v, err := r.view(SandboxName(token))
	if err != nil {
		return nil, err
	}
	if v.sandbox != nil && r.livePod(v.sandbox, v.pod) {
		seen, readable := roleMounts(v.sandbox.Spec.PodTemplate.Spec, role)
		if !readable {
			return nil, fmt.Errorf("sandbox %s has no readable pod template for role %s", v.sandbox.Name, role)
		}
		l := launch{spec: runtime.SpawnSpec{Claim: token, Role: role, Variants: variants}}
		var kept keptPod
		r.keptOverlays(&kept, v.sandbox, string(v.pod.UID), seen, l)
		return kept.told, nil
	}
	return slices.Concat(r.operatorOverlays(), r.roleConfigFiles[role], runtime.VariantOverlays(variants)), nil
}
