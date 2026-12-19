package supervise

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// launcherUnansweredLine is the line a stop or a suspension writes where the runtime's stop of the
// claim's process met runtime.ErrLauncherUnanswered (unansweredStop): its error follows, naming the
// pod, the container and that container's restart count.
const launcherUnansweredLine = "supervise: the claim's process is let go unanswered: its pod's launcher stayed connected and did not answer the stop, and its container's liveness probe restarts that container, which ends the process"

// launcherUnansweredRetryLine is the line a launch writes where it charges nothing for a refusal
// of a container run it already charged (launchTries, chargesUnanswered).
const launcherUnansweredRetryLine = "supervise: the launch met the same silent launcher again while its container's liveness probe restarts it; trying it again at the probe interval, charging nothing"

// unansweredStop is nil where err, the runtime's answer to a stop or a release of the claim's
// process, is runtime.ErrLauncherUnanswered, and err itself otherwise. The runtime answers that
// error for a pod whose launcher stayed connected and answered nothing, a roles container whose
// processes stopped writing, and only where that container carries the liveness probe that restarts
// it; it has let the process go by then. Waiting on that launcher again would only fail the stop
// again after the same wait, with the claim held behind it, so the stop is taken as made: the
// decision goes on to let the process go and to write its record, the process is held as one the
// runtime may have left running until the restart ends it (stopUnconfirmed), and the cause is
// written in one line, launcherUnansweredLine with the runtime's error, which names the pod, its
// container and the container's restart count. what names the stop (a release or a suspension).
// Every other refusal stays the decision's, which changes nothing, so the stop can be asked again.
func (m *Machine) unansweredStop(ctx context.Context, what string, err error) error {
	if !errors.Is(err, runtime.ErrLauncherUnanswered) {
		return err
	}
	m.stopUnconfirmed = true
	m.logFarSideError(ctx, slog.LevelWarn, launcherUnansweredLine, err, "stop", what, "state", string(m.claim.State), "generation", m.claim.Generation)
	return nil
}

// chargesUnanswered is whether a launch that err refused is charged: false only where err is
// runtime.ErrLauncherUnanswered of a container run (runtime.LauncherUnanswered.Incarnation) that
// an earlier refusal of this machine already charged. The first refusal of each run is charged as
// any refused launch is, and recorded here: while the container's liveness probe restarts that run,
// every try that meets it fails the same way, after the same wait, and charging each would run the
// claim out of launches for a fault the restart clears. A run the restart left as silent is a new
// one, whose first refusal is charged, so a container that stops after every restart still spends
// the claim's budget. The record is the machine's memory alone: a daemon restart forgets it, which
// can charge one refusal of a run twice, never one less.
func (m *Machine) chargesUnanswered(err error) bool {
	var unanswered *runtime.LauncherUnanswered
	if !errors.As(err, &unanswered) {
		return true
	}
	if unanswered.Incarnation() == m.unansweredCharged {
		return false
	}
	m.unansweredCharged = unanswered.Incarnation()
	return true
}
