package daemon

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// launchRounds is the seam between the Kubernetes runtime, which openSupervision builds before the
// supervision exists, and four hooks of the supervision's that a launch calls under the pod's
// launch turn: the reading of the update round over a pod a launch would keep
// (supervision.roundPodEndsAtLaunch), the record of what a launch's own
// replacement of an issue pod is about to take (supervision.recordLaunchTakes), the telling of
// what it took (supervision.tellLaunchTook, R7 of #5285), and the reading of whether a stop of a
// project's pause covers a pod of the issue that a launch would end for a reason of its own, live
// or not (supervision.pauseStopCovers, R7 of dispatch://INFRA-6576). prepareSandbox makes one
// and hands its ends, its takes, its took and its stopCovers to the runtime
// (sandbox.Options.RoundPodEnds, LaunchTakes, LaunchTook, PauseStopCovers), and the boot fills it
// the moment the supervision is open (plan.launchRounds, daemon.run).
//
// It is filled once, in the boot's own goroutine, before any claim's machine exists and so before
// any launch can ask: there is nothing to lock, and nothing ever replaces what was filled.
type launchRounds struct {
	read   runtime.RoundPodEnds
	record runtime.LaunchTakes
	tell   runtime.LaunchTook
	covers runtime.PauseStopCovers
}

// bind gives the holder the supervision's reading of the round, its record of what a launch is
// about to take, its telling of what a launch took, and its reading of whether a stop of a
// project's pause covers a pod.
func (l *launchRounds) bind(read runtime.RoundPodEnds, record runtime.LaunchTakes, tell runtime.LaunchTook, covers runtime.PauseStopCovers) {
	l.read, l.record, l.tell, l.covers = read, record, tell, covers
}

// ends is the runtime's RoundPodEnds: the supervision's reading of the round over podUID. A holder
// nothing filled keeps the pod, as a runtime handed no reading keeps it; only a boot that skipped
// plan.launchRounds.bind leaves it so, and the pod's round then replaces the pod as it did before
// the reading existed.
func (l *launchRounds) ends(ctx context.Context, token claim.Token, podUID string) (bool, error) {
	if l.read == nil {
		return false, nil
	}
	return l.read(ctx, token, podUID)
}

// takes is the runtime's LaunchTakes: the supervision's record of what a launch's own replacement
// is about to take. A holder nothing filled records nothing and refuses nothing.
func (l *launchRounds) takes(ctx context.Context, taken runtime.TakenPod) error {
	if l.record == nil {
		return nil
	}
	return l.record(ctx, taken)
}

// took is the runtime's LaunchTook: the supervision's telling of what a launch's own replacement
// took. A holder nothing filled tells nobody, as a runtime handed no LaunchTook tells nobody.
func (l *launchRounds) took(ctx context.Context, taken runtime.TakenPod) {
	if l.tell != nil {
		l.tell(ctx, taken)
	}
}

// stopCovers is the runtime's PauseStopCovers: the supervision's reading of whether a stop of a
// project's pause that stopped a role of issue covers podUID. A holder nothing filled covers no
// pod, as a runtime handed no reading reads none as covered; only a boot that skipped
// plan.launchRounds.bind leaves it so, and the pod's update round then reads every head of its
// disk before it replaces it.
func (l *launchRounds) stopCovers(ctx context.Context, issue, podUID string) (bool, error) {
	if l.covers == nil {
		return false, nil
	}
	return l.covers(ctx, issue, podUID)
}
