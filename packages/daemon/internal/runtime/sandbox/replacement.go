package sandbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type replacementDecision struct {
	live, replace, covered bool
	disk                   sandboxReplacement
	why                    string
	lacks                  runtime.PodLack
}

func (r *Runtime) replacement(ctx context.Context, s *sandbox, pod *corev1.Pod, l *launch) (replacementDecision, error) {
	liveness := r.podLiveness(pod, s.UID, s.mode() == modeSuspended, ownsKeptVolume(s))
	d := replacementDecision{live: liveness.live && !liveness.stuck, covered: roundCovers(l.kind)}
	if liveness.live && liveness.stuck {
		r.log.Warn("sandbox runtime: replacing a pod older than its start bound that its node has not made ready to start its containers",
			"pod", pod.Name, "uid", pod.UID, "node", pod.Spec.NodeName, "notStartedFor", liveness.unstarted.Round(time.Second),
			"scheduledFor", liveness.scheduledFor.Round(time.Second), "startBound", liveness.bound, "claim", l.spec.Claim)
	}
	d.disk = r.supersededDisk(s, *l)
	if d.disk == "" {
		d.disk = volumeReset(s, pod)
	}
	drifted := len(r.shapeDrift(s, l.shapeKey())) > 0
	moved := d.live && slices.ContainsFunc(l.roles, func(role claim.Role) bool { return len(r.movedInPod(pod, role)) > 0 })
	switch {
	case !d.live:
		d.why = "the pod was not live"
	case d.disk != "" && !drifted:
		d.why = "the issue's Sandbox has a disk shape that this launch does not render (" + string(d.disk) + ")"
	case moved:
		d.why = "a facet of the pod that is fixed for its life moved, so the launching role cannot start in that pod"
	}
	_, accountDrifted := accountDrift(pod, l.kind.serviceAccount(r))
	installing := l.spec.Plugins != nil
	d.replace = d.why != "" || (!d.covered && (accountDrifted ||
		(!installing && (drifted || len(r.leakCheckDrift(recordedLeakChecker(s.Spec.PodTemplate.Metadata.Annotations, s.Annotations, string(pod.UID)))) > 0)) ||
		(installing && podImageDrift(s, r.podShapes[l.shapeKey()]))))
	if !d.replace {
		slot, _ := l.spec.Claim.Slot()
		judged := runtime.JudgedRole(l.spec.PlanRole, slot, l.spec.Role)
		d.lacks = runtime.JudgedLack(podLack(pod, slot, judged), judged, l.spec.Role)
	}
	if !d.replace && !d.lacks.Any() {
		unbound, err := r.launcherBound(ctx, s, pod, l)
		if err != nil {
			return replacementDecision{}, fmt.Errorf("read its pod's launcher bindings: %w", err)
		}
		d.replace = unbound != ""
		if d.covered && d.replace {
			d.why = unbound
		}
	}
	return d, nil
}
