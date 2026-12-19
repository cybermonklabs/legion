package sandbox

import (
	"errors"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// LauncherHeartbeatFile is where an issue pod's launcher keeps its liveness heartbeat, as the
// roles container sees it: launcher.HeartbeatFile directly under the role homes volume, which
// role-init's cover over RolesDir keeps out of every role's namespace, so only the launcher writes
// it (internal/launcher's heartbeat).
const LauncherHeartbeatFile = RoleHomesDir + "/" + launcher.HeartbeatFile

// The roles container's liveness probe (livenessProbe). The launcher beats every ten seconds while
// it can serve its roles (internal/launcher's heartbeatInterval), so a heartbeat a minute old
// (livenessMaxAge) is six beats missed, which a slow disk or a busy node does not cause. The
// kubelet asks every thirty seconds (livenessPeriod) and restarts the container after three
// failures in a row (livenessFailures), so a launcher that stopped is restarted about two and a
// half minutes after its last beat, and one late beat never restarts a container. An exec in a
// container that answers returns in under a second; ten seconds (livenessTimeout) is that with
// room for a loaded node, and an exec that takes longer, as one does in a container whose
// processes no longer run, counts as a failure, as the kubelet enforces an exec probe's timeout.
const (
	livenessMaxAge   = time.Minute
	livenessPeriod   = 30
	livenessTimeout  = 10
	livenessFailures = 3
)

// livenessProbe is the issue pod's roles container's liveness probe: `legion launcher alive`, run
// in the container, which fails where the launcher's heartbeat (LauncherHeartbeatFile) is missing
// or older than livenessMaxAge. The launcher is PID 1 of the container and serves every role of
// the pod over its own connections, and a container whose every process stopped writing stays
// Ready with its restart policy, Always, never reached. With the probe, the kubelet restarts that
// container alone: the pod, its volumes and its disk stay, the restarted launcher connects for
// every role again, and the daemon reads the stopped one as runtime.ErrLauncherUnanswered rather
// than waiting on it again (unanswered).
//
// A probe is no part of a pod's shape (podShapeRecord) nor of any facet a launch or a round reads
// off the pod, so its arrival opens no update round over a running pod: a pod built before it runs
// without one until its own replacement, and every pod built after carries it.
func (r *Runtime) livenessProbe() *corev1.Probe {
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
			Command: []string{r.tools.Legion, "launcher", "alive", "--heartbeat", LauncherHeartbeatFile, "--max-age", livenessMaxAge.String()},
		}},
		PeriodSeconds: livenessPeriod, TimeoutSeconds: livenessTimeout, FailureThreshold: livenessFailures,
	}
}

// livenessRestarts is the restart count pod's status shows for its roles container, and whether
// that container carries a liveness probe (livenessProbe), which restarts a container whose
// launcher stopped: false for a nil pod, for the controller's pod and for an issue pod an earlier
// release built, which nothing restarts.
func livenessRestarts(pod *corev1.Pod) (int32, bool) {
	if pod == nil {
		return 0, false
	}
	probed := slices.ContainsFunc(pod.Spec.Containers, func(c corev1.Container) bool {
		return c.Name == runtime.IssuePodContainer && c.LivenessProbe != nil
	})
	if !probed {
		return 0, false
	}
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == runtime.IssuePodContainer {
			return status.RestartCount, true
		}
	}
	return 0, true
}

// unanswered is err as a *runtime.LauncherUnanswered where it is a launcher's silence
// (launcherSilent: its connection open, and nothing it owed sent within the wait) and the pod
// podUID, which the pod store holds under the Sandbox named name, carries the liveness probe on its
// roles container (livenessRestarts): that probe restarts the container whose launcher stopped,
// which ends every process of it, so the daemon need wait on that launcher no longer. The error
// names the container's restart count as the pod's status shows it now. Any other err, and the
// silence of a launcher in a pod built without the probe, which nothing restarts, is returned as
// it is.
func (r *Runtime) unanswered(name, podUID string, err error) error {
	var silent launcherSilent
	if !errors.As(err, &silent) {
		return err
	}
	pod := r.storedPod(name)
	if pod == nil || string(pod.UID) != podUID {
		return err
	}
	restarts, probed := livenessRestarts(pod)
	if !probed {
		return err
	}
	return &runtime.LauncherUnanswered{Pod: podUID, Container: runtime.IssuePodContainer, Restarts: restarts, Waited: silent.waited, Err: silent.err}
}
