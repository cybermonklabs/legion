package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// podRefused applies the fact that a claim's launch was refused because its issue pod cannot run
// it until that pod's update round or its release replaces it (supervise's Deps.PodRefused): the
// workflow tells the issue and the controller, and queues a start of the claim wherever its outbox
// holds none that brings the claim back, so whatever replaces the pod resumes it (workflow's
// podRefusedLaunch). The machine decides how often this is called — at the first refusal, then
// hourly — so each call is a report, and the event id names the moment.
//
// The fact is the one thing that queues that start, so it is never only logged: it is applied on
// a goroutine of its own, since the machine calls this inside its own decision, each try with no
// deadline, so a queue of facts ahead of it on the serializer is waited out rather than lost, and
// a try that fails is logged at ERROR and tried again on a backoff until it is applied, the
// claim's machine no longer reports pod's refusal, or the daemon stops (applyRefusalFact,
// untilStop), as the end of a start row of a refused claim is (outbox's startRowEnded). While a try
// fails the claim shows the fact as not recorded. The event id is kept across the tries, so a try
// after a commit whose answer was lost is a duplicate. It does not stop the daemon, as a terminal
// fact does (failed): the restart would recover nothing a try does not, since the boot's resume by
// rule brings back only a claim that owns its issue's step, launches it into the same pod and is
// refused and reported again, while every other claim of the deployment would be stopped and
// started for it; and an hourly report, which finds the start the first one queued, would restart
// the daemon for a fact that queues nothing.
//
// While a report of pod's refusal is still being tried, the machine's next report of it, the
// hourly one, starts no tries of its own (supervise.Machine.BeginRefusalReport): the first is the
// same fact in substance, and each that the store took would tell the issue and the controller
// again. The fact carries the claim's generation at the refusal, which its apply judges the stored
// claim by (workflow's refusalStands).
func (w *workflowRuntime) podRefused(m *supervise.Machine, c supervise.Claim, pod, detail string) {
	if c.Issue == "" || c.Role == claim.RoleController {
		return
	}
	if !m.BeginRefusalReport(pod) {
		w.log.Info("a report of a refused launch is not started: an earlier report of that refusal is still being tried", "claim", c.Token, "pod", pod)
		return
	}
	id := fmt.Sprintf("pod-refused:%s:%d", c.Token, time.Now().UnixNano())
	fact := intake.PodRefusedLaunch{Issue: c.Issue, Role: c.Role, Claim: c.Token, Pod: pod, Detail: detail, Generation: c.Generation}
	go func() {
		defer m.EndRefusalReport(pod)
		// This goroutine runs beside the machine that started it and every other, so it takes a
		// hold mark of its own (store.ForConcurrentWorker).
		ctx := store.ForConcurrentWorker(w.untilStop())
		log := w.log.With("claim", c.Token, "issue", c.Issue, "role", c.Role)
		applyRefusalFact(ctx, log, m, id, pod, "apply a launch its issue's pod refused", func(ctx context.Context) error {
			_, err := intake.ApplyFact(ctx, w.pool, "supervise", id, fact, w.handlers...)
			return err
		})
	}()
}

// untilStop is the context the runtime's retries of a fact run on, which ends at the daemon's
// stop (stopped), or one that never ends for a runtime a test builds by hand without it.
func (w *workflowRuntime) untilStop() context.Context {
	if w.stopped == nil {
		return context.Background()
	}
	return w.stopped
}

// Each retry of a fact about a launch its issue's pod refused — the refusal's report
// (workflowRuntime.podRefused) and the end of a start row of a refused claim (outbox's
// startRowEnded) — waits twice the last, from refusalRetryFirst to at most refusalRetryMost
// (applyRefusalFact), so a fact the store keeps refusing is logged at ERROR at least hourly for as
// long as it fails, and the claim's machine shows it as not recorded meanwhile.
const (
	refusalRetryFirst = time.Second
	refusalRetryMost  = time.Hour
)

// applyRefusalFact applies the fact id about a launch of machine's claim that the issue pod pod
// refused — the refusal's report (workflowRuntime.podRefused) or its re-check at the end of a start
// row (outbox's startRowEnded) — by apply, trying it again on a backoff (retryUntilApplied, from
// refusalRetryFirst doubling to refusalRetryMost) until it is applied, the machine no longer
// reports the refusal, or ctx ends. line is the ERROR line each failed try logs; log carries the
// fact's own attributes (slog.Logger.With), which each line here writes first.
//
// Each try first reads the claim's machine (supervise.Machine.RefusedPod). A fact applied after the
// claim launched on the pod that replaced pod would tell the issue and the controller that it
// cannot be started, which is no longer true, and its owed entry, resent, would hand a running
// worker its task twice; so where the machine no longer reports pod's refusal the fact is not
// applied, and a line at INFO says so. A refusal of another pod since has a report of its own.
//
// The tries go on, at least one an hour, for as long as the store refuses the fact, since the fact
// is what queues the claim's start, and a cap would leave nothing to bring the claim back but a
// restart, which recovers nothing a try does not. So while a try fails, the machine carries the
// fact, by id, as not recorded (supervise.Machine.RefusalNotRecorded), which the operator's listing
// shows (`legion claims list` prints `refusal-unrecorded`); a try of it taken, or the fact dropped,
// clears that fact's mark, and the machine drops every mark of a refusal it drops or replaces.
func applyRefusalFact(ctx context.Context, log *slog.Logger, machine *supervise.Machine, id, pod, line string, apply func(context.Context) error) {
	retryUntilApplied(ctx, log, line, refusalRetryFirst, refusalRetryMost, func(ctx context.Context) error {
		if refused := machine.RefusedPod(); refused != pod {
			log.Info("a fact of a refused launch is not applied: the claim's machine no longer reports that refusal",
				"pod", pod, "refusedPod", refused)
			machine.RefusalRecorded(id)
			return nil
		}
		if err := apply(ctx); err != nil {
			machine.RefusalNotRecorded(id, pod, err)
			return err
		}
		machine.RefusalRecorded(id)
		return nil
	})
}

// refusingPod is the uid of the pod that a refusal of a launch by its issue's pod names
// (runtime.ErrAwaitsPodUpdate): a wait for the pod's round names it by the locator the launch's
// process in it would have had (runtime.AwaitingPodRound, which runtime.AwaitsPodUpdate is), and a
// refusal with no such wait by its uid (runtime.PodRefusal); "" for neither.
func refusingPod(err error) string {
	var round *runtime.AwaitingPodRound
	if errors.As(err, &round) {
		return podOf(&round.Pod)
	}
	var refusal runtime.PodRefusal
	if errors.As(err, &refusal) {
		return refusal.Pod
	}
	return ""
}
