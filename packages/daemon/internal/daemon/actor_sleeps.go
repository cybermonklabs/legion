package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/store"
)

var _ actors.SleepRecords = actorOwners{}

// RecordSleep writes a transition into the owner record: the state the daemon intends, the transition and its phase,
// the earliest timer deadline of a suspend (EarliestTimerAt), which a record of the actor running clears, the opens
// that the actor's agents are owed, and a resume that a wake owes, which only a record that holds the actor suspended
// or in a transition keeps. A transition keeps the time it started across its phases, the record of an actor that
// sleeps holds since when, and the record of an actor that runs again adds that time to how long it slept.
func (a actorOwners) RecordSleep(ctx context.Context, uid string, revision int64, sleep actors.Sleep) (actors.Owner, error) {
	changed, err := a.st.ChangeActorOwner(ctx, a.project, uid, revision, func(state store.ActorOwnerState) (store.ActorOwnerState, error) {
		return sleptState(state, sleep, time.Now().UTC()), nil
	})
	if err != nil {
		return actors.Owner{}, ownerError(err)
	}
	return ownerOf(changed), nil
}

func sleptState(state store.ActorOwnerState, sleep actors.Sleep, now time.Time) store.ActorOwnerState {
	if sleep.Transition != state.TransitionID {
		state.TransitionStartedAt = nil
		if sleep.Transition != "" {
			state.TransitionStartedAt = &now
		}
	}
	state.TransitionID, state.TransitionPhase = sleep.Transition, sleep.Phase
	state.Opens = append([]string(nil), sleep.Opens...)
	state.ResumeOwed = sleep.ResumeOwed && (sleep.Suspended || sleep.Transition != "")
	state.EarliestTimerAt = nil
	if sleep.Suspended && !sleep.Deadline.IsZero() {
		deadline := sleep.Deadline.UTC()
		state.EarliestTimerAt = &deadline
	}
	switch {
	case sleep.Suspended:
		state.IntendedState = store.ActorSuspended
		if sleep.Transition == "" && state.SuspendedSince == nil {
			state.SuspendedSince = &now
		}
	default:
		state.IntendedState = store.ActorRunning
		if state.SuspendedSince != nil {
			state.SuspendedSeconds += int64(now.Sub(*state.SuspendedSince) / time.Second)
			state.SuspendedSince = nil
		}
	}
	return state
}

// Sleeps reads each live record of the project, of an issue or of the controller, that is intended suspended or
// holds a transition: the daemon finishes each transition at its start, and the controller's too.
func (a actorOwners) Sleeps(ctx context.Context) ([]actors.OwnerSleep, error) {
	found, err := a.st.ActorOwners(ctx, a.project)
	if err != nil {
		return nil, ownerError(err)
	}
	var out []actors.OwnerSleep
	for _, owner := range found {
		if owner.IntendedState == store.ActorDeleted {
			continue
		}
		if owner.IntendedState != store.ActorSuspended && owner.TransitionID == "" && len(owner.Opens) == 0 {
			continue
		}
		sleep := actors.Sleep{Suspended: owner.IntendedState == store.ActorSuspended, Transition: owner.TransitionID, Phase: owner.TransitionPhase,
			Opens: owner.Opens, ResumeOwed: owner.ResumeOwed}
		if owner.EarliestTimerAt != nil {
			sleep.Deadline = *owner.EarliestTimerAt
		}
		out = append(out, actors.OwnerSleep{Owner: ownerOf(owner), Sleep: sleep})
	}
	return out, nil
}
