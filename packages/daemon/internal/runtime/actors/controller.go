package actors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const controllerReleasing = "controller-releasing"
const controllerRetained = "controller-retained"
const controllerRescueStopped = "controller-rescue-stopped"

func (r *Runtime) reconcileHeldController(ctx context.Context, owner store.ActorOwnerRecord) (store.ActorOwnerRecord, error) {
	if owner.Key != r.ControllerKey() {
		return owner, errors.New("controller record belongs to another owner")
	}
	switch owner.Phase {
	case controllerReleasing:
		// A restarted daemon cannot infer that the workspace read or the
		// prior role stop finished. Keep the volume until explicit rescue.
		return r.controllerPhase(ctx, owner, controllerRetained)
	case controllerRetained, controllerRescueStopped:
		return owner, nil
	}
	if owner.ActorUID != "" {
		a, err := r.GetActor(ctx, owner)
		if err != nil {
			return owner, err
		}
		if r.opts.Reconcile != nil {
			if handled, err := r.opts.Reconcile(ctx, r, owner, a); handled || err != nil {
				return owner, err
			}
		}
	}
	return r.advanceStart(ctx, owner)
}

func (r *Runtime) SetControllerStopEvidence(confirm func(context.Context, Execution) (StopConfirmation, error)) {
	r.controllerStopEvidence = confirm
}

func (r *Runtime) ControllerKey() store.ActorOwnerKey {
	return store.ActorOwnerKey{Project: r.project, Kind: "controller", Key: r.project}
}

// ControllerLifecycleHeld prevents the process keeper from issuing a role
// start while the actor owner is suspending, resuming or preserving its volume.
func (r *Runtime) ControllerLifecycleHeld(ctx context.Context) (bool, error) {
	owner, err := r.ActorOwner(ctx, r.ControllerKey())
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return owner.IntendedState != "running" || store.ActorWakePhase(owner.Phase) ||
		owner.Phase == controllerReleasing || owner.Phase == controllerRetained ||
		owner.Phase == controllerRescueStopped || owner.MaintenanceOperation != nil, nil
}

func controllerQuiet(c supervise.Claim, owner store.ActorOwnerRecord, now time.Time, quiet time.Duration) bool {
	if quiet <= 0 || c.Role != claim.RoleController || (c.State != supervise.StateIdle && c.State != supervise.StateReady) ||
		c.Pending != nil || c.ActivityBackground || c.MessageMarked() || owner.OwedWake {
		return false
	}
	if _, open := c.OpenTurn(); open {
		return false
	}
	if !c.ActivityNextReminderAt.IsZero() && !c.ActivityNextReminderAt.After(now) {
		return false
	}
	latest := c.LastTurnEnd
	if c.LastReady.After(latest) {
		latest = c.LastReady
	}
	if owner.ThawedAt != nil && owner.ThawedAt.After(latest) {
		latest = *owner.ThawedAt
	}
	return !latest.IsZero() && !latest.Add(quiet).After(now)
}

func (r *Runtime) SuspendQuietController(ctx context.Context, c supervise.Claim, now time.Time) error {
	if c.Token != claim.ControllerToken(r.project) || c.Locator == nil || c.Locator.Actor == nil {
		return nil
	}
	owner, err := r.ActorOwner(ctx, r.ControllerKey())
	if err != nil {
		return err
	}
	if owner.ActorUID != c.Locator.Actor.UID || owner.Phase != "" || owner.MaintenanceOperation != nil ||
		!controllerQuiet(c, owner, now, time.Duration(r.QuietMinutes())*time.Minute) {
		return nil
	}
	err = r.SuspendPlace(ctx, owner.Key, SuspendOptions{beforeArm: func(ctx context.Context, tx pgx.Tx, current *store.ActorOwnerRecord) error {
		if current.ActorUID != c.Locator.Actor.UID {
			return ErrSuspendHeld
		}
		quiet, err := store.ControllerQuietTx(ctx, tx, c.Token, c.Generation, now, now.Add(-time.Duration(r.QuietMinutes())*time.Minute))
		if err != nil {
			return err
		}
		if !quiet {
			return ErrSuspendHeld
		}
		return nil
	}})
	if errors.Is(err, ErrSuspendHeld) {
		return nil
	}
	return err
}

// ReleaseController owns the retained volume after the supervisor retires the
// controller. It cannot delete a replaced UID or read the workspace of a role
// that is still running. A failed or unreadable check records retention.
func (r *Runtime) ReleaseController(ctx context.Context, token claim.Token, uid string, generation uint64) error {
	if token != claim.ControllerToken(r.project) || uid == "" || generation == 0 {
		return errors.New("controller release needs the held claim, actor UID and generation")
	}
	key := r.ControllerKey()
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		owner, err := r.ActorOwner(ctx, key)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if owner.ActorUID != uid {
			return nil
		} // An older claim's delayed release.
		if owner.Phase == phaseDelete {
			return r.finishDelete(ctx, owner)
		}
		rescued, err := r.store.ControllerRescued(ctx, uid)
		if err != nil {
			return err
		}
		if (owner.Phase == controllerRetained || owner.Phase == controllerRescueStopped) && !rescued {
			return ErrActorHoldsWork
		}
		if owner.MaintenanceOperation != nil || (owner.Phase != "" && owner.Phase != controllerReleasing && owner.Phase != controllerRetained && owner.Phase != controllerRescueStopped) {
			return errors.New("the controller has a different actor transition")
		}
		if owner.Phase == "" {
			owner, err = r.controllerPhase(ctx, owner, controllerReleasing)
			if err != nil {
				return err
			}
		}
		if !rescued {
			err := r.proveControllerPushed(ctx, owner, generation)
			if err == nil {
				err = r.confirmControllerStopped(ctx, owner)
			}
			if err != nil {
				_, settle := r.controllerPhase(ctx, owner, controllerRetained)
				r.log.Error("controller actor volume retained", "project", r.project, "actor_uid", uid, "error", err)
				return errors.Join(ErrActorHoldsWork, settle)
			}
		}
		return r.deleteReleasedController(ctx, owner)
	})
}

func (r *Runtime) controllerPhase(ctx context.Context, owner store.ActorOwnerRecord, phase string) (store.ActorOwnerRecord, error) {
	next := owner
	if phase == controllerReleasing {
		a, err := r.GetActor(ctx, owner)
		if err != nil {
			return owner, err
		}
		assignment := a.GetStatus().GetWorkerAssignment()
		if uid := assignment.GetActorActivationUid(); uid != "" {
			if next.OldExecution != uid {
				next.OldNodeInstance = ""
			}
			next.OldExecution, next.OldWorker, next.OldNode = uid, assignment.GetWorker().GetName(), assignment.GetNodeName()
			next.OldWorkerPod, next.OldWorkerPodUID, next.OldWorkerNamespace = assignment.GetWorkerPod(), assignment.GetWorkerPodUid(), assignment.GetWorkerNamespace()
		}
	}
	next.Phase, next.TransitionID = phase, phase+"-"+owner.ActorUID
	if phase == phaseDelete {
		next.IntendedState = "deleted"
	}
	if err := r.store.ChangeActorOwner(ctx, owner, next); err != nil {
		return owner, err
	}
	next.Revision++
	return next, nil
}

func (r *Runtime) deleteReleasedController(ctx context.Context, owner store.ActorOwnerRecord) error {
	next, err := r.controllerPhase(ctx, owner, phaseDelete)
	if err != nil {
		return err
	}
	return r.finishDelete(ctx, next)
}

func (r *Runtime) proveControllerPushed(ctx context.Context, owner store.ActorOwnerRecord, generation uint64) error {
	read, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	l, err := r.Launcher(read, owner)
	if err != nil {
		return err
	}
	state, ok := l.State(claim.RoleController)
	if !ok {
		return ErrActorHoldsWork
	}
	if state.Child != nil {
		if state.Child.Generation != generation {
			return ErrActorHoldsWork
		}
		if err := l.Stop(read, claim.RoleController, shimwire.LauncherStop{ID: fmt.Sprintf("controller-release-%d", generation), Generation: generation, GraceMs: 10000}); err != nil {
			return err
		}
	}
	link, err := l.wait(read, claim.RoleController)
	if err != nil {
		return err
	}
	id := "controller-work-" + owner.ActorUID
	frame, err := link.ask(read, responseKey(shimwire.WorkspaceWorkResult{ID: id}), shimwire.WorkspaceWork{ID: id, Controller: true, AllHeads: true, TimeoutMs: 25000})
	if err != nil {
		return err
	}
	answer, ok := frame.(shimwire.WorkspaceWorkResult)
	if !ok || answer.Validate() != nil || !answer.OK || !answer.AllHeads || answer.Count != 0 || answer.Changed || len(answer.Commits) != 0 {
		return ErrActorHoldsWork
	}
	return nil
}

func (r *Runtime) confirmControllerStopped(ctx context.Context, owner store.ActorOwnerRecord) error {
	if r.controllerStopEvidence == nil {
		return errors.New("controller stop evidence is unavailable")
	}
	old := oldExecution(owner)
	proof, err := r.controllerStopEvidence(ctx, old)
	if err != nil {
		return err
	}
	if !proof.confirms(old) {
		return errors.New("the controller's exact old activation was not confirmed stopped")
	}
	return nil
}

func (r *Runtime) prepareControllerRescue(ctx context.Context, owner store.ActorOwnerRecord) (store.ActorOwnerRecord, error) {
	if owner.Phase == controllerRetained {
		if err := r.confirmControllerStopped(ctx, owner); err != nil {
			return owner, err
		}
		var err error
		owner, err = r.controllerPhase(ctx, owner, controllerRescueStopped)
		if err != nil {
			return owner, err
		}
	}
	a, err := r.GetActor(ctx, owner)
	if err != nil {
		return owner, err
	}
	if reverted(a) {
		return owner, nil
	}
	if uid := a.GetStatus().GetWorkerAssignment().GetActorActivationUid(); uid != "" && uid != owner.OldExecution {
		return owner, errors.New("rescue refuses an activation other than the stopped controller")
	}
	callErr := r.RevertActor(ctx, owner)
	a, err = r.GetActor(ctx, owner)
	if err != nil || !reverted(a) {
		return owner, errors.Join(callErr, err, errors.New("controller volume release not confirmed"))
	}
	return owner, nil
}

// RescueController records the result of the actual copy of this exact
// retained actor before recording delete intent. A receipt cannot predate the
// release or apply to a later actor UID.
func (r *Runtime) RescueController(ctx context.Context, uid string, rescue V1ControllerRescue) error {
	return r.rescueController(ctx, uid, rescue.Copy)
}

func (r *Runtime) rescueController(ctx context.Context, uid string, rescue func(context.Context, string, string) (string, error)) error {
	if uid == "" || rescue == nil {
		return errors.New("controller rescue needs an actor UID and a copy operation")
	}
	key := r.ControllerKey()
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		owner, err := r.ActorOwner(ctx, key)
		if err != nil {
			return err
		}
		if owner.ActorUID != uid || (owner.Phase != controllerRetained && owner.Phase != controllerRescueStopped) || owner.MaintenanceOperation != nil {
			return errors.New("rescue must name the retained controller actor UID")
		}
		found, err := r.store.ControllerRescued(ctx, uid)
		if err != nil {
			return err
		}
		if !found {
			owner, err = r.prepareControllerRescue(ctx, owner)
			if err != nil {
				return err
			}
			receipt, err := rescue(ctx, owner.Atespace, uid)
			if err != nil {
				return err
			}
			if err := r.store.RecordControllerRescue(ctx, owner, receipt); err != nil {
				return err
			}
		}
		return r.deleteReleasedController(ctx, owner)
	})
}
