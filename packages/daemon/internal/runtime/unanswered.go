package runtime

import (
	"errors"
	"fmt"
)

// ErrLauncherUnanswered is a pod's launcher that stayed connected to the daemon and did not answer
// within the wait the daemon gave it: the answer to a stop or a start it was sent, or its first
// state after its hello. That is what a roles container whose processes stopped writing looks like
// from the daemon: the launcher is the container's PID 1, its connections stay open, and it
// answers nothing. The Sandbox runtime answers it only for a pod whose roles container carries the
// launcher's liveness probe (internal/runtime/sandbox's livenessProbe), which restarts that
// container, so the process the claim records ends with the restart; a pod built without the probe
// answers the wait's own error, as before. A Suspend or a Release that answers it has let the
// claim's process go: the runtime watches it no more. A launch that answers it started nothing of
// its generation. The error is always a *LauncherUnanswered (errors.As), which names the container.
var ErrLauncherUnanswered = errors.New("the pod's launcher stayed connected and did not answer")

// LauncherUnanswered is ErrLauncherUnanswered for the container it is about. Pod is the pod's uid
// and Container its container's name; Restarts is the restart count the pod's status showed for
// that container when the wait gave up, which with the pod names the container's incarnation
// (Incarnation), since the kubelet counts each restart its liveness probe makes. Waited is what the
// launcher did not answer, and Err the wait's own error, a deadline's.
type LauncherUnanswered struct {
	Pod, Container string
	Restarts       int32
	Waited         string
	Err            error
}

func (e *LauncherUnanswered) Error() string {
	return fmt.Sprintf("%s: the launcher of pod %s's %s container (restarted %d times) did not send %s within its wait: %v; the container's liveness probe restarts it",
		ErrLauncherUnanswered, e.Pod, e.Container, e.Restarts, e.Waited, e.Err)
}

// Unwrap is ErrLauncherUnanswered and the wait's own error, so a caller that tells a deadline
// apart (errors.Is with context.DeadlineExceeded) reads the wait's as it did.
func (e *LauncherUnanswered) Unwrap() []error { return []error{ErrLauncherUnanswered, e.Err} }

// Incarnation names the container the launcher runs in as one run of it: its pod, its name and
// its restart count, which a restart of the container moves.
func (e *LauncherUnanswered) Incarnation() string {
	return fmt.Sprintf("%s/%s/%d", e.Pod, e.Container, e.Restarts)
}
