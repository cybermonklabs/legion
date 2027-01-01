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

// suspendRetryLongest bounds the wait between two SuspendActor calls that got no response.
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
// admission. It refuses while SuspendHold names a hold.
func (r *Runtime) RecordIssueSleep(ctx context.Context, issue, transition string) error {
	if hold := r.SuspendHold(issue); hold != "" {
		return fmt.Errorf("%w: %s", runtime.ErrSleepHeld, hold)
	}
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	if _, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{Suspended: true, Transition: transition, Phase: SleepClosing}); err != nil {
		return fmt.Errorf("record the suspend of the actor of %s: %w", issue, err)
	}
	return nil
}

// SleepIssue records the call and calls SuspendActor with the actor's UID, synchronously. A call that gets no
// response is sent again until one comes; a refusal is ErrSleepRefused, and the actor runs. It then records the
// actor suspended. It reads no actor state.
func (r *Runtime) SleepIssue(ctx context.Context, issue, transition string) error {
	if hold := r.SuspendHold(issue); hold != "" {
		return fmt.Errorf("%w: %w: %s", runtime.ErrSleepRefused, runtime.ErrSleepHeld, hold)
	}
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{Suspended: true, Transition: transition, Phase: SleepSuspending})
	if err != nil {
		return fmt.Errorf("record the call to suspend the actor of %s: %w", issue, err)
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	for failures := 0; ; failures++ {
		_, err := r.substrate.SuspendActor(ctx, ref)
		if err == nil {
			break
		}
		if substrate.Answered(err) {
			return fmt.Errorf("%w: %w", runtime.ErrSleepRefused, err)
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Warn("actor runtime: SuspendActor got no response; the same call goes again", "issue", issue, "actor", owner.Name, "in", wait, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("SuspendActor of %s got no response before the transition's bound: %w", owner.Name, errors.Join(ctx.Err(), err))
		case <-time.After(wait):
		}
	}
	if _, err := records.RecordSleep(ctx, owner.UID, recorded.Revision, Sleep{Suspended: true}); err != nil {
		return fmt.Errorf("record the actor of %s suspended: %w", issue, err)
	}
	r.log.Info("actor runtime: the actor of a quiet issue is suspended", "issue", issue, "actor", owner.Name, "uid", owner.UID)
	return nil
}

// MarkIssueAwake records that the issue's actor runs, with no call to Agent Substrate.
func (r *Runtime) MarkIssueAwake(ctx context.Context, issue string) error {
	records, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	if _, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{}); err != nil {
		return fmt.Errorf("record the actor of %s running: %w", issue, err)
	}
	return nil
}

// WakeIssue records the resume of the issue's actor, and then resumes it: the same actor, with its processes.
func (r *Runtime) WakeIssue(ctx context.Context, issue string) error {
	if err := r.MarkIssueAwake(ctx, issue); err != nil {
		return err
	}
	_, owner, err := r.sleeper(ctx, issue)
	if err != nil {
		return err
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	if err := r.substrate.PutEgressPolicy(ctx, ref, r.rules); err != nil {
		return fmt.Errorf("write the egress policy of actor %s: %w", owner.Name, err)
	}
	if _, err := r.substrate.ResumeActor(ctx, ref); err != nil {
		return fmt.Errorf("resume actor %s: %w", owner.Name, err)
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
			Asleep: sleep.Sleep.Suspended && sleep.Sleep.Transition == ""})
	}
	return out, nil
}
