package actors

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

var _ runtime.IssueSleeper = (*Runtime)(nil)

// The phases of a quiet suspend that the owner record holds. Each is recorded before its step starts.
const (
	// SleepClosing: the daemon closes turn admission and releases the agents' roles and registration.
	SleepClosing = "closing"
	// SleepSuspending: the daemon calls SuspendActor.
	SleepSuspending = "suspending"
)

// Sleep is what an owner record holds of a quiet suspend: whether the daemon intends the actor suspended, and the
// transition that has not ended, with its phase. An actor that sleeps is intended suspended with no transition;
// one that runs is intended running with none.
type Sleep struct {
	Suspended  bool
	Transition string
	Phase      string
	// Deadline is the earliest timer deadline of the actor's agents that the suspend holds, and zero when there is
	// none: the daemon resumes the actor before it.
	Deadline time.Time
}

// OwnerSleep is a live issue record with what it holds of a quiet suspend.
type OwnerSleep struct {
	Owner Owner
	Sleep Sleep
}

// SleepRecords is the part of the owner store that records a quiet suspend. RecordSleep writes sleep at the
// record's revision (ErrOwnerChanged for another), keeps the start of a transition across its phases, and keeps
// how long the actor slept. Sleeps reads each live issue record that is intended suspended or holds a transition.
// The daemon's store has it; a runtime whose owner store lacks it suspends no actor.
type SleepRecords interface {
	RecordSleep(ctx context.Context, uid string, revision int64, sleep Sleep) (Owner, error)
	Sleeps(ctx context.Context) ([]OwnerSleep, error)
}

// suspendRetryLongest bounds the wait between two SuspendActor calls that got no response, and between two records
// of an actor that was suspended.
const suspendRetryLongest = 30 * time.Second

func (r *Runtime) sleepRecords() (SleepRecords, error) {
	records, ok := r.owners.(SleepRecords)
	if !ok {
		return nil, errors.New("the actor runtime's owner store records no suspend, so no actor suspends")
	}
	return records, nil
}

// sleeper is the owner record of the issue's actor and the store that records its suspend.
func (r *Runtime) sleeper(ctx context.Context, issue string) (SleepRecords, Owner, error) {
	records, err := r.sleepRecords()
	if err != nil {
		return nil, Owner{}, err
	}
	owner, ok, err := r.owners.Live(ctx, OwnerIssue, issue)
	switch {
	case err != nil:
		return nil, Owner{}, fmt.Errorf("read the owner record of %s: %w", issue, err)
	case !ok:
		return nil, Owner{}, fmt.Errorf("%w: %s has no live actor", ErrNoOwner, issue)
	case owner.Deleting():
		return nil, Owner{}, fmt.Errorf("%w: the actor of %s", ErrOwnerDeleting, issue)
	case owner.UID == "":
		return nil, Owner{}, fmt.Errorf("the actor %s of %s has no UID yet", owner.Name, issue)
	}
	return records, owner, nil
}

// RecordIssueSleep records that transition starts to suspend the issue's actor, before the daemon closes turn
// admission. It refuses while SuspendHold names a hold. It holds the actor's lock, so no launch or delete of the
// actor comes between its read and its write.
func (r *Runtime) RecordIssueSleep(ctx context.Context, issue, transition string) error {
	defer r.lock(issue)()
	if hold := r.SuspendHold(issue); hold != "" {
		return fmt.Errorf("%w: %s", runtime.ErrSleepHeld, hold)
	}
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	if phase := r.ownPhase(ctx, owner); phase != "" {
		return fmt.Errorf("%w: the owner's %s phase runs", runtime.ErrSleepHeld, phase)
	}
	if _, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{Suspended: true, Transition: transition, Phase: SleepClosing}); err != nil {
		return fmt.Errorf("record the suspend of the actor of %s: %w", issue, err)
	}
	return nil
}

// SleepIssue records the call and calls SuspendActor with the actor's UID, synchronously, under the actor's lock, so
// no launch or delete of the actor comes between. Right before the call it asks the order's Proceed with that UID.
// A call that gets no response is sent again until one comes or ctx ends; a refusal is ErrSleepRefused, and the
// actor runs, as after any step before the call. Once the actor is suspended, the record of it is written until it
// is written or ctx ends, against the same actor. Any error after the first call leaves the transition recorded: the
// caller wakes the actor, and the next boot does when the caller cannot. It reads no actor state.
func (r *Runtime) SleepIssue(ctx context.Context, issue string, order runtime.SleepOrder) error {
	defer r.lock(issue)()
	refused := func(err error) error { return fmt.Errorf("%w: %w", runtime.ErrSleepRefused, err) }
	if hold := r.SuspendHold(issue); hold != "" {
		return refused(fmt.Errorf("%w: %s", runtime.ErrSleepHeld, hold))
	}
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return refused(err)
	}
	if phase := r.ownPhase(ctx, owner); phase != "" {
		return refused(fmt.Errorf("%w: the owner's %s phase runs", runtime.ErrSleepHeld, phase))
	}
	recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{Suspended: true, Transition: order.Transition, Phase: SleepSuspending, Deadline: order.Deadline})
	if err != nil {
		return refused(fmt.Errorf("record the call to suspend the actor of %s: %w", issue, err))
	}
	if order.Proceed != nil {
		if err := order.Proceed(owner.UID); err != nil {
			return refused(fmt.Errorf("the suspend of the actor of %s is called off before its call: %w", issue, err))
		}
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	var suspended substrate.Actor
	for failures := 0; ; failures++ {
		answer, err := r.substrate.SuspendActor(ctx, ref)
		suspended = answer
		if err == nil {
			break
		}
		if substrate.Answered(err) {
			return refused(err)
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Warn("actor runtime: SuspendActor got no response; the same call goes again", "issue", issue, "actor", owner.Name, "in", wait, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("SuspendActor of %s got no response before its caller ended; the actor may be suspended: %w", owner.Name, errors.Join(ctx.Err(), err))
		case <-time.After(wait):
		}
	}
	if recovery, ok := r.recoveryRecords(); ok {
		return r.recordAsleep(ctx, recovery, owner, issue, suspended, order)
	}
	for failures := 0; ; failures++ {
		_, err := records.RecordSleep(ctx, recorded.UID, recorded.Revision, Sleep{Suspended: true, Deadline: order.Deadline})
		if err == nil {
			break
		}
		current, live, readErr := r.owners.Live(ctx, OwnerIssue, issue)
		switch {
		case readErr == nil && (!live || current.UID != owner.UID):
			return fmt.Errorf("the actor %s of %s was suspended, and its record no longer names it: %w", owner.Name, issue, err)
		case readErr == nil:
			recorded = current
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Warn("actor runtime: the record of a suspended actor failed; it is written again", "issue", issue, "actor", owner.Name, "in", wait, "error", errors.Join(err, readErr))
		select {
		case <-ctx.Done():
			return fmt.Errorf("the actor %s of %s was suspended, and the record of it failed: %w", owner.Name, issue, errors.Join(ctx.Err(), err))
		case <-time.After(wait):
		}
	}
	r.log.Info("actor runtime: the actor of a quiet issue is suspended", "issue", issue, "actor", owner.Name, "uid", owner.UID, "deadline", order.Deadline)
	return nil
}

// MarkIssueAwake records that the issue's actor runs, with no call to Agent Substrate.
func (r *Runtime) MarkIssueAwake(ctx context.Context, issue string) error {
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	if phase := r.ownPhase(ctx, owner); phase != "" {
		return fmt.Errorf("the actor of %s is in the owner's %s phase, which only the answer to the owner's own call ends", issue, phase)
	}
	if _, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{}); err != nil {
		return fmt.Errorf("record the actor of %s running: %w", issue, err)
	}
	return nil
}

// WakeIssue resumes the issue's actor, the same actor with its processes, under the actor's lock, and then records
// that it runs: the record keeps the actor suspended, or its transition, until Agent Substrate has confirmed the
// resume. A resume of an actor that runs succeeds.
func (r *Runtime) WakeIssue(ctx context.Context, issue string) error {
	defer r.lock(issue)()
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	if err := r.substrate.PutEgressPolicy(ctx, ref, r.rules); err != nil {
		return fmt.Errorf("write the egress policy of actor %s: %w", owner.Name, err)
	}
	if _, ok := r.recoveryRecords(); ok {
		if _, err := r.bringUp(ctx, owner); err != nil {
			return fmt.Errorf("resume actor %s: %w", owner.Name, err)
		}
		r.log.Info("actor runtime: the actor of a woken issue is resumed", "issue", issue, "actor", owner.Name, "uid", owner.UID)
		return nil
	}
	if _, err := r.substrate.ResumeActor(ctx, ref); err != nil {
		return fmt.Errorf("resume actor %s: %w", owner.Name, err)
	}
	if _, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{}); err != nil {
		return fmt.Errorf("record the actor of %s running after its resume: %w", issue, err)
	}
	r.log.Info("actor runtime: the actor of a woken issue is resumed", "issue", issue, "actor", owner.Name, "uid", owner.UID)
	return nil
}

// IssueSleeps reads each issue whose actor is recorded suspended or in a transition.
func (r *Runtime) IssueSleeps(ctx context.Context) ([]runtime.IssueSleep, error) {
	records, err := r.sleepRecords()
	if err != nil {
		return nil, err
	}
	sleeps, err := records.Sleeps(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]runtime.IssueSleep, 0, len(sleeps))
	for _, sleep := range sleeps {
		if sleep.Owner.Kind != OwnerIssue {
			continue
		}
		out = append(out, runtime.IssueSleep{Issue: sleep.Owner.Key, Transition: sleep.Sleep.Transition,
			Asleep: sleep.Sleep.Suspended && sleep.Sleep.Transition == "", Deadline: sleep.Sleep.Deadline})
	}
	return out, nil
}
