package actors

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/store"
	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

const (
	suspendQueued      = "suspend-queued"
	suspendAdmission   = "suspend-admission"
	suspendRelease     = "suspend-release"
	suspendFreeze      = "suspend-freeze"
	suspendCall        = "suspend-call"
	suspended          = "suspended"
	suspendAbort       = "suspend-abort"
	suspendAbortFrozen = "suspend-abort-frozen"
	suspendReopen      = "suspend-reopen"
	resumeCall         = "resume-call"
	resumeOpen         = "resume-open"
	resumeCold         = "resume-cold"
)

// ErrSuspendHeld means the actor was left awake, without stopping a role.
var ErrSuspendHeld = errors.New("actor suspend held")

// SuspendOptions shares the guarded transition with maintenance and image release.
// AfterSuspend runs under the actor lock after the saved state commits. Durable
// image policy uses SetAfterActorSuspend instead, so reconciliation can retry it.
type SuspendOptions struct {
	Maintenance  bool
	AfterSuspend func(context.Context) error
	beforeArm    func(context.Context, pgx.Tx, *store.ActorOwnerRecord) error
	// QueueID confines an outbox retry to the transition armed by its own row.
	QueueID string
	// ActivationUID names the running worker that requested a drain save.
	ActivationUID string
}

func (r *Runtime) SetAfterActorSuspend(hook func(context.Context, store.ActorOwnerRecord) error) {
	r.afterActorSuspend = hook
}

func (r *Runtime) SetRestartActorRoles(restart func(context.Context, store.ActorOwnerRecord) error) {
	r.restartActorRoles = restart
}

// SuspendPlace records the transition before touching the launcher. A wake can write
// to the record while WithActor serializes lifecycle calls on this owner.
func (r *Runtime) SuspendPlace(ctx context.Context, key store.ActorOwnerKey, opts SuspendOptions) error {
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		rec, err := r.ActorOwner(ctx, key)
		if err != nil {
			return err
		}
		if opts.ActivationUID != "" {
			a, err := r.GetActor(ctx, rec)
			if err != nil {
				return err
			}
			if a.GetStatus().GetWorkerAssignment().GetActorActivationUid() != opts.ActivationUID {
				return fmt.Errorf("%w: actor %s no longer holds the draining activation", ErrSuspendHeld, key.Key)
			}
		}
		if opts.QueueID != "" && opts.QueueID != rec.TransitionID {
			return nil // A delayed retry must not start another suspension.
		}
		if opts.QueueID != "" && rec.Phase != suspendQueued {
			return r.advanceSuspend(ctx, rec, opts.AfterSuspend)
		}
		if rec.Phase == suspended {
			return r.advanceSuspend(ctx, rec, opts.AfterSuspend)
		}
		if opts.Maintenance && rec.MaintenanceOperation != nil {
			switch rec.Phase {
			case suspendAdmission, suspendRelease, suspendFreeze, suspendCall:
				return r.advanceSuspend(ctx, rec, opts.AfterSuspend)
			}
		}
		if (rec.Phase != "" && (rec.Phase != suspendQueued || opts.QueueID == "")) || rec.IntendedState != "running" {
			return fmt.Errorf("%w: actor %s is in %s/%s", ErrSuspendHeld, key.Key, rec.IntendedState, rec.Phase)
		}
		clearQueued := func() error {
			if rec.Phase != suspendQueued {
				return nil
			}
			return r.finishSuspend(ctx, rec)
		}
		if rec.Phase == suspendQueued && (rec.OwedWake || rec.MaintenanceOperation != nil) {
			return clearQueued()
		}
		launcher, err := r.Launcher(ctx, rec)
		if err != nil {
			return err
		}
		if build, ok := launcher.FreezeSupport(); !ok {
			if err := clearQueued(); err != nil {
				return err
			}
			return fmt.Errorf("%w: launcher build %q does not support freezing", ErrSuspendHeld, build)
		}
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return err
		}
		id := hex.EncodeToString(random[:])
		if opts.QueueID != "" {
			id = opts.QueueID
		}
		armed, err := r.changeSuspend(ctx, rec, func(ctx context.Context, tx pgx.Tx, next *store.ActorOwnerRecord) error {
			if (next.OwedWake && !opts.Maintenance) || (next.MaintenanceOperation != nil) != opts.Maintenance {
				return fmt.Errorf("%w: actor has an owed wake or a different maintenance hold", ErrSuspendHeld)
			}
			if opts.beforeArm != nil {
				if err := opts.beforeArm(ctx, tx, next); err != nil {
					return err
				}
			}
			next.TransitionID, next.Phase = id, suspendAdmission
			return nil
		})
		if err != nil {
			if errors.Is(err, ErrSuspendHeld) && rec.Phase == suspendQueued {
				if clearErr := clearQueued(); clearErr != nil {
					return clearErr
				}
			}
			return err
		}
		return r.advanceSuspend(ctx, armed, opts.AfterSuspend)
	})
}

// ResumePlace advances an owed wake. A maintenance hold leaves it owed. Calling
// again after a successful warm resume does not issue another activation.
func (r *Runtime) ResumePlace(ctx context.Context, key store.ActorOwnerKey) error {
	if err := r.UpdateActorOwner(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.RecordActorWake(ctx, tx, key)
		return err
	}); err != nil {
		return err
	}
	_, err := r.ReconcileSuspend(ctx, key)
	return err
}

// ReconcileSuspend is called before the ordinary start/recovery pass. A crashed
// actor is left for recovery, which must fence the old execution before starting.
func (r *Runtime) ReconcileSuspend(ctx context.Context, key store.ActorOwnerKey) (handled bool, err error) {
	var cold store.ActorOwnerRecord
	err = r.WithActor(ctx, key, func(ctx context.Context) error {
		rec, err := r.ActorOwner(ctx, key)
		if err != nil || !store.ActorWakePhase(rec.Phase) {
			return err
		}
		if rec.Phase == suspendQueued {
			handled = true // The lifecycle row owns this step.
			return nil
		}
		if rec.Phase == resumeCold && rec.MaintenanceOperation != nil {
			handled = true
			return nil
		}
		a, err := r.GetActor(ctx, rec)
		if err != nil {
			handled = true
			return err
		}
		if a.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_CRASHED {
			return nil
		}
		if rec.Phase == resumeCold {
			handled = true
			if a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
				return fmt.Errorf("cold activation for %s has not reached running", key.Key)
			}
			cold = rec
			return nil
		}
		handled = true
		return r.advanceSuspend(ctx, rec, nil)
	})
	if err == nil && cold.Phase == resumeCold {
		if r.restartActorRoles == nil {
			return true, fmt.Errorf("actor %s cannot restart its saved roles: no restart handler", key.Key)
		}
		if err := r.restartActorRoles(ctx, cold); err != nil {
			return true, err
		}
		err = r.WithActor(ctx, key, func(ctx context.Context) error {
			return r.finishSuspend(ctx, cold)
		})
	}
	return handled, err
}

// changeSuspend compares the transition, not the wake bit: that bit belongs to
// the same row and may have changed since the last launcher or Substrate call.
func (r *Runtime) changeSuspend(ctx context.Context, prior store.ActorOwnerRecord, change func(context.Context, pgx.Tx, *store.ActorOwnerRecord) error) (next store.ActorOwnerRecord, err error) {
	err = r.UpdateActorOwner(ctx, func(ctx context.Context, tx pgx.Tx) error {
		current, err := store.LockActorOwner(ctx, tx, prior.Key)
		if err != nil {
			return err
		}
		if current.ActorUID != prior.ActorUID || current.TransitionID != prior.TransitionID || current.Phase != prior.Phase {
			return store.ErrActorOwnerChanged
		}
		next = current
		if err := change(ctx, tx, &next); err != nil {
			return err
		}
		return store.UpdateActorOwner(ctx, tx, current, next)
	})
	return next, err
}

func (r *Runtime) finishSuspend(ctx context.Context, rec store.ActorOwnerRecord) error {
	_, err := r.changeSuspend(ctx, rec, func(_ context.Context, _ pgx.Tx, next *store.ActorOwnerRecord) error {
		if next.Phase == resumeCold && next.MaintenanceOperation != nil {
			return fmt.Errorf("actor %s is held for maintenance", rec.Key.Key)
		}
		if next.Phase == resumeCold {
			stampThaw(next)
		}
		next.IntendedState, next.Phase, next.TransitionID, next.OwedWake = "running", "", "", false
		return nil
	})
	return err
}

func stampThaw(rec *store.ActorOwnerRecord) {
	at := time.Now().UTC()
	rec.ThawedAt = &at
}

type suspendObservation uint8

const (
	actorUnknown suspendObservation = iota
	actorRunning
	actorBusy
	actorSaved
)

type suspendAction uint8

const (
	waitSuspend suspendAction = iota
	abortSuspend
	callSuspend
	recordSuspended
	beginResume
	callResume
	finishResume
)

func decideSuspendAction(phase string, owed, held bool, observed suspendObservation) suspendAction {
	switch phase {
	case suspendAdmission, suspendRelease, suspendFreeze:
		if owed && !held {
			return abortSuspend
		}
	case suspendCall:
		switch observed {
		case actorSaved:
			return recordSuspended
		case actorRunning:
			return callSuspend
		}
	case suspended:
		if owed && !held {
			return beginResume
		}
	case resumeCall:
		switch observed {
		case actorRunning:
			return finishResume
		case actorSaved:
			if !held {
				return callResume
			}
		}
	}
	return waitSuspend
}

func observeSuspend(state *ateapi.ActorStatus) suspendObservation {
	switch state.GetState() {
	case ateapi.ActorState_ACTOR_STATE_RUNNING:
		return actorRunning
	case ateapi.ActorState_ACTOR_STATE_SUSPENDED:
		for _, snapshot := range state.GetSnapshots() {
			if snapshot.GetGeneration() == state.GetLastAssignedGeneration() &&
				snapshot.GetDurableSnapshot().GetState() == ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED {
				return actorSaved
			}
		}
	case ateapi.ActorState_ACTOR_STATE_SUSPENDING, ateapi.ActorState_ACTOR_STATE_RESUMING:
		return actorBusy
	}
	return actorUnknown
}

func (r *Runtime) advanceSuspend(ctx context.Context, rec store.ActorOwnerRecord, after func(context.Context) error) error {
	setPhase := func(phase string) (err error) {
		rec, err = r.changeSuspend(ctx, rec, func(_ context.Context, _ pgx.Tx, next *store.ActorOwnerRecord) error {
			// This transaction is the last wake check before the freeze or RPC.
			if (phase == suspendFreeze || phase == suspendCall) && next.OwedWake && next.MaintenanceOperation == nil {
				if next.Phase == suspendFreeze {
					next.Phase = suspendAbortFrozen
				} else {
					next.Phase = suspendAbort
				}
				return nil
			}
			if phase == resumeCall && next.MaintenanceOperation != nil {
				return fmt.Errorf("actor %s is held for maintenance", rec.Key.Key)
			}
			if phase == "" && (next.Phase == resumeOpen || next.Phase == suspendReopen) {
				stampThaw(next)
			}
			next.Phase = phase
			switch phase {
			case suspended:
				next.IntendedState = "suspended"
			case "":
				next.IntendedState, next.TransitionID, next.OwedWake = "running", "", false
			}
			return nil
		})
		return err
	}
	var refused error
	for {
		id := rec.TransitionID
		if err := ctx.Err(); err != nil {
			return err
		}
		if decideSuspendAction(rec.Phase, rec.OwedWake, rec.MaintenanceOperation != nil, actorUnknown) == abortSuspend {
			abort := suspendAbort
			if rec.Phase == suspendFreeze {
				abort = suspendAbortFrozen
			}
			if err := setPhase(abort); err != nil {
				return err
			}
		}
		switch rec.Phase {
		case suspendAdmission, suspendRelease, suspendFreeze, suspendAbort, suspendAbortFrozen, suspendReopen, resumeOpen:
			launcher, err := r.Launcher(ctx, rec)
			if err != nil {
				return err
			}
			switch rec.Phase {
			case suspendAdmission:
				state, err := launcher.Admission(ctx, id, true)
				if err != nil || state.Turn || (state.Background && rec.MaintenanceOperation == nil) {
					if err == nil && state.Turn && rec.MaintenanceOperation != nil {
						return fmt.Errorf("actor %s still has a turn under its maintenance hold", rec.Key.Key)
					}
					refused = fmt.Errorf("%w: admission did not confirm a quiet role (turn=%t, background=%t): %v", ErrSuspendHeld, state.Turn, state.Background, err)
					if err := setPhase(suspendAbort); err != nil {
						return err
					}
				} else if err := setPhase(suspendRelease); err != nil {
					return err
				}
			case suspendRelease:
				if err := launcher.ReleasePresence(ctx, id); err != nil {
					refused = fmt.Errorf("%w: could not park role presence: %w", ErrSuspendHeld, err)
					if err := setPhase(suspendAbort); err != nil {
						return err
					}
				} else if err := setPhase(suspendFreeze); err != nil {
					return err
				}
			case suspendFreeze:
				if _, err := launcher.Nonce(ctx, id, &id); err != nil {
					return err
				}
				if err := setPhase(suspendFreeze); err != nil {
					return err
				}
				if rec.Phase != suspendFreeze {
					continue
				}
				if err := launcher.Freeze(ctx, id); err != nil {
					refused = err
					if err := setPhase(suspendAbortFrozen); err != nil {
						return err
					}
				} else if err := setPhase(suspendCall); err != nil {
					return err
				}
			case suspendAbortFrozen:
				if err := launcher.Thaw(ctx, id); err != nil {
					return err
				}
				if err := setPhase(suspendReopen); err != nil {
					return err
				}
			case suspendAbort, suspendReopen, resumeOpen:
				if _, err := launcher.Admission(ctx, id, false); err != nil {
					return err
				}
				if err := setPhase(""); err != nil {
					return err
				}
				return refused
			}
		case suspendCall, resumeCall:
			a, err := r.GetActor(ctx, rec)
			if err != nil {
				return err
			}
			switch decideSuspendAction(rec.Phase, rec.OwedWake, rec.MaintenanceOperation != nil, observeSuspend(a.GetStatus())) {
			case callSuspend:
				if err := r.SuspendActor(ctx, rec); err != nil {
					return err // Lost reply: leave the durable phase, never thaw on an error.
				}
				saved, err := r.GetActor(ctx, rec)
				if err != nil {
					return err
				}
				if observeSuspend(saved.GetStatus()) != actorSaved {
					return fmt.Errorf("actor %s did not report a completed snapshot", rec.Key.Key)
				}
				fallthrough
			case recordSuspended:
				if err := setPhase(suspended); err != nil {
					return err
				}
			case callResume:
				if err := r.ResumeActor(ctx, rec); err != nil {
					return err
				}
				// Read back rather than reissue if the RPC returned but did not activate.
				return r.finishActorResume(ctx, rec, setPhase)
			case finishResume:
				return r.finishActorResume(ctx, rec, setPhase)
			default:
				return fmt.Errorf("cannot confirm actor %s lifecycle while %s", rec.Key.Key, rec.Phase)
			}
		case suspended:
			if r.afterActorSuspend != nil {
				if err := r.afterActorSuspend(ctx, rec); err != nil {
					return err
				}
			}
			if after != nil {
				if err := after(ctx); err != nil {
					return err
				}
			}
			if decideSuspendAction(rec.Phase, rec.OwedWake, rec.MaintenanceOperation != nil, actorSaved) != beginResume {
				return nil
			}
			if err := setPhase(resumeCall); err != nil {
				return err
			}
		case resumeCold:
			return nil // Reconcile starts the saved roles after releasing WithActor.
		default:
			return fmt.Errorf("unexpected actor suspend phase %q", rec.Phase)
		}
	}
}

func (r *Runtime) finishActorResume(ctx context.Context, rec store.ActorOwnerRecord, setPhase func(string) error) error {
	a, err := r.GetActor(ctx, rec)
	if err != nil {
		return err
	}
	if a.GetStatus().GetState() != ateapi.ActorState_ACTOR_STATE_RUNNING {
		return fmt.Errorf("actor %s has not activated", rec.Key.Key)
	}
	launcher, err := r.Launcher(ctx, rec)
	if err != nil {
		return err
	}
	id := rec.TransitionID
	nonce, err := launcher.Nonce(ctx, id, nil)
	if err != nil {
		return err
	}
	activation := a.GetStatus().GetWorkerAssignment().GetActorActivationUid()
	if nonce == "" {
		if err := launcher.Restart(ctx, id); err != nil {
			return err
		}
		if err := r.RecordActorWake(ctx, rec.ActorUID, activation, "cold boot"); err != nil {
			return err
		}
		return setPhase(resumeCold)
	}
	if nonce != id {
		return fmt.Errorf("actor %s reported a nonce from another activation", rec.Key.Key)
	}
	if err := r.RecordActorWake(ctx, rec.ActorUID, activation, ""); err != nil {
		return err
	}
	if err := launcher.Thaw(ctx, id); err != nil {
		return err
	}
	if err := setPhase(resumeOpen); err != nil {
		return err
	}
	if _, err := launcher.Admission(ctx, id, false); err != nil {
		return err
	}
	return setPhase("")
}
