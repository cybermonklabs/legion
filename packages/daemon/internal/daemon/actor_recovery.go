package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var _ actors.RecoveryRecords = actorOwners{}

// Recovery reads the live record of the actor uid: the record, its transition and what it holds for
// the actor's recovery and its moves.
func (a actorOwners) Recovery(ctx context.Context, uid string) (actors.Owner, actors.Sleep, actors.Recovery, error) {
	found, ok, err := a.st.ActorOwnerByUID(ctx, a.project, uid)
	switch {
	case err != nil:
		return actors.Owner{}, actors.Sleep{}, actors.Recovery{}, ownerError(err)
	case !ok || found.DeletedAt != nil:
		return actors.Owner{}, actors.Sleep{}, actors.Recovery{}, fmt.Errorf("%w: %s", actors.ErrNoOwner, uid)
	}
	rec, err := recoveryOf(found)
	if err != nil {
		return actors.Owner{}, actors.Sleep{}, actors.Recovery{}, fmt.Errorf("read the recovery of actor %s: %w", uid, err)
	}
	return ownerOf(found), sleepOf(found), rec, nil
}

// RecordRecovery writes the actor's transition, as RecordSleep writes it, and what the record holds for
// its recovery and its moves, at revision, in one write.
func (a actorOwners) RecordRecovery(ctx context.Context, uid string, revision int64, sleep actors.Sleep, recovery actors.Recovery) (actors.Owner, error) {
	version := int64(0)
	if recovery.Version != "" {
		parsed, err := strconv.ParseInt(recovery.Version, 10, 64)
		if err != nil || parsed < 0 {
			return actors.Owner{}, fmt.Errorf("the actor version %q is not a metadata version", recovery.Version)
		}
		version = parsed
	}
	worker, err := json.Marshal(recovery.Worker)
	if err != nil {
		return actors.Owner{}, err
	}
	restarts := recovery.Restarts
	if restarts == nil {
		restarts = []actors.Restart{}
	}
	listed, err := json.Marshal(restarts)
	if err != nil {
		return actors.Owner{}, err
	}
	uids := recovery.TemplateUIDs
	if uids == nil {
		uids = map[string]string{}
	}
	named, err := json.Marshal(uids)
	if err != nil {
		return actors.Owner{}, err
	}
	changed, err := a.st.ChangeActorOwner(ctx, a.project, uid, revision, func(state store.ActorOwnerState) (store.ActorOwnerState, error) {
		state = sleptState(state, sleep, time.Now().UTC())
		if recovery.Template != "" {
			state.Template = recovery.Template
		}
		state.Saved, state.ActorVersion, state.Worker, state.Restarts = recovery.Saved, version, worker, listed
		state.SnapshotTemplate, state.RestartOwed = recovery.Snapshot, string(recovery.Owed)
		state.UpdateTarget, state.TemplateUIDs = recovery.Target, named
		return state, nil
	})
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(changed), nil
}

func sleepOf(owner store.ActorOwner) actors.Sleep {
	sleep := actors.Sleep{Suspended: owner.IntendedState == store.ActorSuspended, Transition: owner.TransitionID, Phase: owner.TransitionPhase,
		Opens: owner.Opens, ResumeOwed: owner.ResumeOwed}
	if owner.EarliestTimerAt != nil {
		sleep.Deadline = *owner.EarliestTimerAt
	}
	return sleep
}

func recoveryOf(owner store.ActorOwner) (actors.Recovery, error) {
	rec := actors.Recovery{Template: owner.Template, Saved: owner.Saved, Snapshot: owner.SnapshotTemplate, Owed: actors.RestartCause(owner.RestartOwed),
		Target: owner.UpdateTarget}
	if owner.ActorVersion > 0 {
		rec.Version = strconv.FormatInt(owner.ActorVersion, 10)
	}
	if len(owner.Worker) > 0 {
		if err := json.Unmarshal(owner.Worker, &rec.Worker); err != nil {
			return actors.Recovery{}, fmt.Errorf("its worker: %w", err)
		}
	}
	if len(owner.Restarts) > 0 {
		if err := json.Unmarshal(owner.Restarts, &rec.Restarts); err != nil {
			return actors.Recovery{}, fmt.Errorf("its restarts: %w", err)
		}
	}
	if len(owner.TemplateUIDs) > 0 {
		if err := json.Unmarshal(owner.TemplateUIDs, &rec.TemplateUIDs); err != nil {
			return actors.Recovery{}, fmt.Errorf("its template UIDs: %w", err)
		}
		if len(rec.TemplateUIDs) == 0 {
			rec.TemplateUIDs = nil
		}
	}
	return rec, nil
}
