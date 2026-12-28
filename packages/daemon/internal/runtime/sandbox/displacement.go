package sandbox

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func (r *Runtime) askDisplacement(ctx context.Context, l launch, s *sandbox, pod *corev1.Pod, live bool, kind replacementKind,
	taken *runtime.TakenPod) error {
	if r.displacementHolds == nil {
		return nil
	}
	decided := podIdentity(s, pod)
	d := runtime.Displacement{
		Claim: l.spec.Claim, Issue: l.spec.Issue, Generation: l.spec.Generation, Start: l.spec.Start, PodUID: decided.pod,
		Live: live, Round: kind == roundReplacement, Taken: taken,
		Read: func(ctx context.Context, act runtime.RecordedAct) (runtime.ActState, error) {
			return r.actState(ctx, s.Name, act)
		},
		Stands: func(ctx context.Context) error {
			return r.identityStands(ctx, s.Name, decided)
		},
	}
	if err := r.displacementHolds(ctx, d); err != nil {
		return err
	}
	return r.releaseHolds("launch " + string(l.spec.Claim) + ": displace its issue's Sandbox")
}

type sandboxIdentity struct {
	sandbox string
	pod     string
}

func podIdentity(s *sandbox, pod *corev1.Pod) sandboxIdentity {
	id := sandboxIdentity{sandbox: string(s.UID)}
	if ownedBy(pod, s.UID) {
		id.pod = string(pod.UID)
	}
	return id
}

func (r *Runtime) identityStands(ctx context.Context, name string, decided sandboxIdentity) error {
	s, err := r.readSandbox(ctx, name)
	if err != nil {
		return fmt.Errorf("read sandbox %s: %w", name, err)
	}
	if s == nil {
		return fmt.Errorf("sandbox %s (uid %s) is gone", name, decided.sandbox)
	}
	if string(s.UID) != decided.sandbox {
		return fmt.Errorf("sandbox %s is now uid %s, not the uid %s the launch decided over", name, s.UID, decided.sandbox)
	}
	pod, err := r.apiPod(ctx, name)
	if err != nil {
		return err
	}
	if now := podIdentity(s, pod).pod; now != decided.pod {
		return fmt.Errorf("sandbox %s runs pod %q, not the pod %q the launch decided over", name, now, decided.pod)
	}
	return nil
}
