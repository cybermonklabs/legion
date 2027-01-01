package actors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// DrainBudget is the drain budget of an Agent Substrate worker that goes: its calls in flight and its
// actors' SIGTERM share 30 minutes (workloadGracePeriod in Agent Substrate's
// cmd/ateworker-microvm/shutdown.go), and each actor left at its end is killed and CRASHED. The
// owner's suspend of a draining actor runs inside it.
const DrainBudget = 30 * time.Minute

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
	ctx, cancel := context.WithTimeout(context.Background(), DrainBudget)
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
	sleep = Sleep{Transition: newTransition("drain", CauseDrain, owner.UID, r.now()), Phase: PhaseDrainSuspending}
	if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
		recorded <- err
		return
	}
	recorded <- nil
	r.log.Warn("actor runtime: an actor's worker drains; the owner suspends it with its memory", "actor", owner.Name, "drain", drain.ID,
		"reason", drain.Reason, "activeTurns", drain.ActiveTurns, "transition", sleep.Transition)
	if owner, rec, err = r.drainSuspend(ctx, records, owner, sleep, rec); err != nil {
		r.alert(ctx, "actor-drain-unsaved", owner.Key, "actor-drain-unsaved/"+sleep.Transition,
			fmt.Sprintf("The worker of actor %s drains, and the owner's suspend of it failed: %v. The actor recovers once its old worker is confirmed stopped.", owner.Name, err))
		return
	}
	if _, err := r.runSuspended(ctx, records, owner, rec); err != nil {
		r.log.Warn("actor runtime: an actor saved at a drain did not resume; its next start resumes it", "actor", owner.Name, "error", err)
	}
}

func (r *Runtime) drainSuspend(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery) (Owner, Recovery, error) {
	actor, err := r.resend(ctx, "SuspendActor", owner, func(ctx context.Context) (substrate.Actor, error) {
		return r.substrate.SuspendActor(ctx, refOf(owner))
	})
	if err != nil {
		if substrate.Answered(err) {
			if writeErr := r.writeRecovery(ctx, records, &owner, Sleep{}, rec); writeErr != nil {
				err = errors.Join(err, writeErr)
			}
		}
		return owner, rec, err
	}
	rec.Saved, rec.Version = actor.State == substrate.StateSuspended, actor.Version
	if err := r.writeRecovery(ctx, records, &owner, Sleep{Suspended: true}, rec); err != nil {
		return owner, rec, err
	}
	r.log.Info("actor runtime: a draining actor is suspended", "actor", owner.Name, "state", actor.State, "saved", rec.Saved, "transition", sleep.Transition)
	return r.move(ctx, records, owner, Sleep{Suspended: true}, rec)
}

func (r *Runtime) runSuspended(ctx context.Context, records RecoveryRecords, owner Owner, rec Recovery) (substrate.Actor, error) {
	if err := r.substrate.PutEgressPolicy(ctx, refOf(owner), r.rules); err != nil {
		return substrate.Actor{}, fmt.Errorf("write the egress policy of actor %s: %w", owner.Name, err)
	}
	if !plainResumeIsSafe(rec) {
		return r.coldStart(ctx, records, owner, Sleep{}, rec, CauseUnconfirmedSave)
	}
	return r.resume(ctx, records, owner, rec)
}
