package actors

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// DrainBudget is the drain budget of an Agent Substrate worker that goes: its calls in flight and its
// actors' SIGTERM share 30 minutes from the worker's own SIGTERM (workloadGracePeriod in Agent
// Substrate's cmd/ateworker-microvm/shutdown.go), and each actor left at its end is killed and
// CRASHED. The owner's suspend of a draining actor ends by the end of that budget, which it reads
// from the worker pod's deletion (StopProof.DrainEnds). When it cannot, it counts the budget less
// DrainMargin from when PID 1 got its SIGTERM, as the notice says (shimwire.LauncherDrain.Signaled),
// or from the notice's receipt when that is earlier or the notice says nothing.
const DrainBudget = 30 * time.Minute

// DrainMargin is what the owner takes off the drain budget when the worker pod gives no deadline.
// The worker starts its budget at its own SIGTERM, then waits for its calls in flight to end before
// it sends each actor SIGTERM (gracefulShutdown in Agent Substrate's
// cmd/ateworker-microvm/shutdown.go:71-90), so PID 1's SIGTERM comes that late in the budget. The
// margin is Agent Substrate's bound on one API call (maxRPCDeadline,
// cmd/ateapi/internal/server/server.go:56), which bounds the calls that start a worker's boots,
// restores and checkpoints.
const DrainMargin = 10 * time.Minute

const drainReadBound = 5 * time.Second

// CauseDrain is the cause of a drain's transition: PID 1 got SIGTERM from a worker that goes.
const CauseDrain RestartCause = "drain"

func (r *Runtime) drain(link *launcherconn.Link, drain shimwire.LauncherDrain) error {
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	owner, ok, err := r.owners.ByUID(ctx, link.PodUID)
	switch {
	case err != nil:
		return fmt.Errorf("read the record of the draining actor %s: %w", link.PodUID, err)
	case !ok || owner.Deleting():
		r.log.Warn("actor runtime: a launcher reports a drain of an actor that no live record names", "actor", link.PodUID, "drain", drain.ID)
		return nil
	}
	if _, ok := r.recoveryRecords(); !ok {
		r.alert(ctx, "actor-drain", owner.Key, "actor-drain/"+link.PodUID+"/"+drain.ID,
			fmt.Sprintf("The launcher of actor %s reports a drain (%s) with %d turns running, and the owner store records no drain: the actor is not saved.",
				owner.Name, drain.Reason, drain.ActiveTurns))
		return nil
	}
	recorded := make(chan error, 1)
	go r.drainActor(owner, drain, recorded)
	select {
	case err := <-recorded:
		return err
	case <-ctx.Done():
		return fmt.Errorf("the drain %s of actor %s was not recorded within %s; the launcher keeps the notice", drain.ID, owner.Name, helloBound)
	}
}

func (r *Runtime) drainActor(owner Owner, drain shimwire.LauncherDrain, recorded chan<- error) {
	noticed := r.now()
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	records, _ := r.recoveryRecords()
	defer r.lock(owner.Key)()
	owner, sleep, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		recorded <- fmt.Errorf("read the record of the draining actor %s: %w", owner.Name, err)
		return
	}
	switch {
	case drain.ActivationUID != "" && rec.Worker.Activation != "" && drain.ActivationUID != rec.Worker.Activation:
		r.log.Info("actor runtime: a launcher reports the drain of an earlier activation; the actor runs on", "actor", owner.Name,
			"drain", drain.ID, "activation", drain.ActivationUID, "recorded", rec.Worker.Activation)
		recorded <- nil
		return
	case sleep.Phase == PhaseDrainSuspending:
		recorded <- nil
		return
	case sleep.Suspended || sleep.Transition != "":
		r.log.Info("actor runtime: a launcher reports a drain while its actor is recorded suspended or in a transition; the drain changes nothing",
			"actor", owner.Name, "drain", drain.ID, "transition", sleep.Transition, "phase", sleep.Phase)
		recorded <- nil
		return
	}
	rec.Worker.DrainBy = r.drainEnds(ctx, owner, rec.Worker, noticed, drain.Signaled)
	sleep = Sleep{Transition: newTransition("drain", CauseDrain, owner.UID, r.now()), Phase: PhaseDrainSuspending}
	if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
		recorded <- err
		return
	}
	recorded <- nil
	// The record names the activation that the drain stops, when PID 1 got its SIGTERM (signaled, by the launcher's clock,
	// zero when the notice names none) and when the owner took the notice (received), so a reader can order the SIGTERM,
	// the receipt, the save and the resume of one drain.
	r.log.Warn(DrainSuspendRecord, "actor", owner.Name, "uid", owner.UID, "drain", drain.ID,
		"reason", drain.Reason, "activeTurns", drain.ActiveTurns, "transition", sleep.Transition, "drainBy", rec.Worker.DrainBy,
		"activation", rec.Worker.Activation, "signaled", drain.Signaled, "received", noticed)
	owner, sleep, err = r.finishDrain(records, owner, sleep, rec)
	if err != nil || !asleep(sleep) {
		return
	}
	resuming, cancelResume := context.WithTimeout(context.Background(), r.provisionBound)
	defer cancelResume()
	if _, err := r.drainResume(resuming, records, owner, sleep, rec.Worker.Activation); err != nil {
		r.log.Warn("actor runtime: an actor saved at a drain did not resume; its record owes the resume, so the next settle or the daemon's next start resumes it",
			"actor", owner.Name, "error", err)
	}
}

// Records of a drain, in order: the owner takes the notice and starts the suspend, the suspend ends with the actor saved,
// and the actor is resumed.
const (
	DrainSuspendRecord   = "actor runtime: an actor's worker drains; the owner suspends it with its memory"
	DrainSuspendedRecord = "actor runtime: a draining actor is suspended"
	DrainResumedRecord   = "actor runtime: an actor saved at a drain is resumed"
)

// drainResume resumes an actor that a drain saved, and records the resume under the drain's transition: the activation
// that the drain stopped (before), the one that the resume started (activation: the activation UID that Agent Substrate
// answered, which a reader matches to the actor's status.workerAssignment.actorActivationUid), and whether the owner
// started the actor cold (cold: its save could not be restored, so it boots its template, plainResumeIsSafe).
func (r *Runtime) drainResume(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, before string) (Owner, error) {
	_, _, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		return owner, fmt.Errorf("read the record of actor %s before its resume: %w", owner.Name, err)
	}
	cold := sleep.Suspended && !plainResumeIsSafe(rec)
	_, resumed, err := r.resume(ctx, records, owner, sleep)
	if err != nil {
		return resumed, err
	}
	r.log.Info(DrainResumedRecord, "actor", owner.Name, "uid", owner.UID, "transition", sleep.Transition, "before", before,
		"activation", resumed.Activation, "cold", cold)
	return resumed, nil
}

func (r *Runtime) drainEnds(ctx context.Context, owner Owner, worker Worker, noticed, signaled time.Time) time.Time {
	from := noticed
	if !signaled.IsZero() && signaled.Before(from) {
		from = signaled
	}
	latest, ends := from.Add(DrainBudget), from.Add(DrainBudget-DrainMargin)
	if r.stopProof == nil {
		return ends
	}
	reading, cancel := context.WithTimeout(ctx, drainReadBound)
	defer cancel()
	read, err := r.stopProof.DrainEnds(reading, worker)
	switch {
	case err != nil:
		r.log.Warn("actor runtime: the deletion of a draining actor's worker pod could not be read; the owner counts the drain from PID 1's SIGTERM, less its margin",
			"actor", owner.Name, "pod", worker.Pod, "ends", ends, "error", err)
	case read.IsZero():
		r.log.Info("actor runtime: the worker pod of a draining actor shows no deletion; the owner counts the drain from PID 1's SIGTERM, less its margin",
			"actor", owner.Name, "pod", worker.Pod, "ends", ends)
	case read.Before(latest):
		return read
	default:
		return latest
	}
	return ends
}

func (r *Runtime) finishDrain(records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery) (Owner, Sleep, error) {
	drainBy := rec.Worker.DrainBy
	err := fmt.Errorf("the drain of its worker ended at %s", drainBy.UTC().Format(time.RFC3339Nano))
	if r.now().Before(drainBy) {
		draining, cancel := context.WithDeadline(substrate.Until(context.Background(), drainBy), drainBy)
		suspended, asleep, suspendErr := r.drainSuspend(draining, records, owner, sleep)
		cancel()
		if suspendErr == nil {
			return suspended, asleep, nil
		}
		err = suspendErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), r.provisionBound)
	defer cancel()
	r.alert(ctx, "actor-drain-unsaved", owner.Key, "actor-drain-unsaved/"+sleep.Transition,
		fmt.Sprintf("The worker of actor %s drains, and the owner did not suspend it by the end of the drain at %s: %v. The owner recovers the actor once its old worker is confirmed stopped.",
			owner.Name, drainBy.UTC().Format(time.RFC3339), err))
	current, currentSleep, currentRec, recordErr := records.Recovery(ctx, owner.UID)
	if recordErr == nil {
		recordErr = r.recordLoss(ctx, records, current, currentSleep, currentRec, CauseDrain)
	}
	return owner, sleep, errors.Join(err, recordErr)
}

func (r *Runtime) drainSuspend(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep) (Owner, Sleep, error) {
	activation := owner.Activation
	answered, err := r.call(ctx, owner, "SuspendActor", func(ctx context.Context) (substrate.Actor, error) {
		return r.substrate.SuspendActor(ctx, refOf(owner))
	})
	if err != nil {
		return owner, sleep, fmt.Errorf("suspend actor %s: %w", owner.Name, err)
	}
	saved := r.now()
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), helloBound)
	defer cancel()
	suspended, asleep, err := r.suspended(recording, records, owner, sleep, answered)
	if err != nil {
		return suspended, sleep, err
	}
	// The record names the activation that was suspended, when SuspendActor answered (saved), and the snapshot that a resume
	// restores as Restores picks it from that answer: after a save, the save's own.
	r.log.Info(DrainSuspendedRecord, "actor", owner.Name, "uid", owner.UID, "state", answered.State, "transition", sleep.Transition,
		"activation", activation, "saved", saved, restoredSnapshot(answered))
	return suspended, asleep, nil
}

// restoredSnapshot is the record's attribute snapshot: the snapshot that a resume of the actor restores, or "none".
func restoredSnapshot(actor substrate.Actor) slog.Attr {
	snap, ok := actor.Restores()
	if !ok {
		return slog.String("snapshot", "none")
	}
	return slog.Group("snapshot", "uuid", snap.UUID, "generation", snap.Generation, "fidelity", snap.Fidelity.String(),
		"durable", snap.Durable, "node", snap.Locality, "template", snap.TemplateUID)
}
