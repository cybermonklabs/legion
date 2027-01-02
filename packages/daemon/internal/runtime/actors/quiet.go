package actors

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var _ runtime.IssueSleeper = (*Runtime)(nil)

// quietOwner is the kind and key of the owner record that the quiet decision's key names: the project's controller
// for the controller's claim token, and otherwise the issue.
func (r *Runtime) quietOwner(key string) (OwnerKind, string) {
	if key == string(claim.ControllerToken(r.projectToken)) {
		return OwnerController, r.project
	}
	return OwnerIssue, key
}

// quietKey is the quiet decision's key of the owner's actor (runtime.QuietKey).
func (r *Runtime) quietKey(owner Owner) string {
	if owner.Kind == OwnerController {
		return string(claim.ControllerToken(r.projectToken))
	}
	return owner.Key
}

func (r *Runtime) issueSleep(owner Owner, sleep Sleep) runtime.IssueSleep {
	return runtime.IssueSleep{Key: r.quietKey(owner), UID: owner.UID, Transition: sleep.Transition, Phase: sleep.Phase,
		Asleep: sleep.Suspended && sleep.Transition == "", Deadline: sleep.Deadline, ResumeOwed: sleep.ResumeOwed}
}

// unreadTransition stands for a record that could not be read after a step failed: the caller settles it.
const unreadTransition = "unread"

// readSleep reads what the owner's record holds now. A record that cannot be read counts as a transition that did not
// end, so the caller settles it (SettleIssue).
func (r *Runtime) readSleep(ctx context.Context, records SleepRecords, owner Owner) runtime.IssueSleep {
	sleep, err := sleepOf(ctx, records, owner.UID)
	if err != nil {
		return runtime.IssueSleep{Key: r.quietKey(owner), UID: owner.UID, Transition: unreadTransition, Phase: unreadTransition}
	}
	return r.issueSleep(owner, sleep)
}

// SleepIssue suspends the actor that key names after the quiet period, under the actor's lock, so that no launch,
// resume or delete of the actor comes between its steps. Each step is recorded before it starts:
//
//  1. It finishes a transition that the record holds (settle), and refuses while SuspendHold names a hold of an issue's
//     actor.
//  2. It records the phase closing, with the agents that it closes (Opens).
//  3. It closes the turn admission of each agent, and asks the order's Closed with each answer.
//  4. It releases each agent's roles and registration.
//  5. It reads the record again: a wake that came since step 2 changed it, and calls the suspend off.
//  6. It takes a current answer from every configured slot of the actor, a status from each slot that runs an agent,
//     and asks the order's Final with them. A slot whose launcher is not connected calls the suspend off.
//  7. It records the phase suspending with Final's deadline, at the revision that step 5 read, tells the order's Armed,
//     and sends SuspendActor until Agent Substrate answers (suspend).
//
// A step that fails before the call ends the transition with the actor running: each agent that step 2 names owes an
// open, which the runtime sends until its launcher confirms it (abort).
func (r *Runtime) SleepIssue(ctx context.Context, key string, order runtime.SleepOrder) (runtime.IssueSleep, error) {
	kind, ownerKey := r.quietOwner(key)
	defer r.lock(ownerKey)()
	refused := func(err error) error { return fmt.Errorf("%w: %w", runtime.ErrSleepRefused, err) }
	none := runtime.IssueSleep{Key: key}
	records, err := r.sleepRecords()
	if err != nil {
		return none, refused(err)
	}
	owner, ok, err := r.owners.Live(ctx, kind, ownerKey)
	switch {
	case err != nil:
		return none, refused(fmt.Errorf("read the owner record of %s: %w", key, err))
	case !ok:
		return none, refused(fmt.Errorf("%w: %s has no live actor", runtime.ErrNoActor, key))
	case owner.Deleting():
		return none, refused(fmt.Errorf("%w: the actor of %s: %w", runtime.ErrNoActor, key, ErrOwnerDeleting))
	case owner.UID == "":
		return none, refused(fmt.Errorf("the actor %s of %s has no UID yet", owner.Name, key))
	}
	owner, prior, err := r.settle(ctx, records, owner)
	if err != nil {
		return r.readSleep(ctx, records, owner), fmt.Errorf("finish the transition that the record of the actor of %s holds: %w", key, err)
	}
	if prior.Suspended {
		return r.issueSleep(owner, prior), fmt.Errorf("the actor %s of %s is recorded suspended already", owner.Name, key)
	}
	if kind == OwnerIssue {
		if hold := r.SuspendHold(key); hold != "" {
			return r.issueSleep(owner, prior), refused(fmt.Errorf("%w: %s", runtime.ErrSleepHeld, hold))
		}
	}
	opens := make([]string, 0, len(order.Agents))
	for _, agent := range order.Agents {
		opens = append(opens, string(agent.Token))
	}
	closing := Sleep{Suspended: true, Transition: order.Transition, Phase: SleepClosing, Opens: opens}
	recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, closing)
	if err != nil {
		return r.readSleep(ctx, records, owner), refused(fmt.Errorf("record the suspend of the actor of %s: %w", key, err))
	}
	owner = recorded
	abort := func(why error) (runtime.IssueSleep, error) {
		r.log.Info("actor runtime: the quiet suspend of an actor is called off before its call", "key", key, "actor", owner.Name, "uid", owner.UID,
			"transition", order.Transition, "why", why)
		running, now, err := r.abort(ctx, records, owner, closing)
		if err != nil {
			return r.readSleep(ctx, records, running), fmt.Errorf("the suspend of the actor of %s is called off (%v), and the end of its transition is not recorded: %w",
				key, why, err)
		}
		return r.issueSleep(running, now), refused(fmt.Errorf("the suspend of the actor of %s is called off: %w", key, why))
	}
	admit := r.launchers.Agents()
	for _, agent := range order.Agents {
		status, err := admit.AgentAdmission(ctx, agent.Token, owner.UID, agent.Generation, shimwire.AdmissionOpClose)
		if err != nil {
			return abort(fmt.Errorf("%s did not close its admission: %w", agent.Token, err))
		}
		if order.Closed != nil {
			if err := order.Closed(agent, status); err != nil {
				return abort(fmt.Errorf("%s: %w", agent.Token, err))
			}
		}
	}
	for _, agent := range order.Agents {
		if _, err := admit.AgentAdmission(ctx, agent.Token, owner.UID, agent.Generation, shimwire.AdmissionOpRelease); err != nil {
			return abort(fmt.Errorf("%s did not release its roles and registration: %w", agent.Token, err))
		}
	}
	current, ok, err := r.owners.ByUID(ctx, owner.UID)
	switch {
	case err != nil:
		return abort(fmt.Errorf("read the owner record again: %w", err))
	case !ok || current.Deleting():
		return abort(errors.New("the owner record no longer names a live actor"))
	case current.Revision != owner.Revision:
		return abort(fmt.Errorf("the owner record changed during the close, at revision %d after %d: a wake came", current.Revision, owner.Revision))
	}
	slots, err := r.slotAnswers(ctx, owner)
	if err != nil {
		return abort(err)
	}
	deadline, err := order.Final(owner.UID, slots)
	if err != nil {
		return abort(err)
	}
	suspending := Sleep{Suspended: true, Transition: order.Transition, Phase: SleepSuspending, Deadline: deadline, Opens: opens}
	recorded, err = records.RecordSleep(ctx, owner.UID, owner.Revision, suspending)
	if err != nil {
		return abort(fmt.Errorf("record the call to suspend: %w", err))
	}
	if order.Armed != nil {
		order.Armed(deadline)
	}
	suspended, done, err := r.suspend(ctx, records, recorded, suspending)
	switch {
	case err == nil:
		r.log.Info("actor runtime: the actor of a quiet issue is suspended", "key", key, "actor", owner.Name, "uid", owner.UID, "deadline", deadline)
		return r.issueSleep(suspended, done), nil
	case errors.Is(err, actorrequests.ErrRefused) && !done.Suspended && done.Transition == "":
		return r.issueSleep(suspended, done), refused(err)
	}
	return r.readSleep(ctx, records, suspended), err
}

// slotAnswers takes a current answer from every slot of the owner's actor: the agent generation that its launcher
// runs, on the connection that numbers it, and the status of a slot that runs an agent. An issue actor's slots are
// those that roleSlots names, with each slot that its launcher serves, as a plan agent's that a later adoption added,
// so the actor's launcher must be connected. A slot whose launcher is not connected cannot say what it runs, so it
// fails.
func (r *Runtime) slotAnswers(ctx context.Context, owner Owner) ([]runtime.SlotAnswer, error) {
	slots, served := r.slots(owner.Kind), []string(nil)
	if owner.Kind == OwnerIssue {
		link := r.links.Link(owner.UID, owner.UID)
		if link == nil || link.Closed() {
			return nil, fmt.Errorf("the launcher of the actor %s is not connected, so the slots that it serves cannot be read", owner.Name)
		}
		slots, served = r.roleSlots(owner, link)
	}
	runs := r.launchers.PodRuns(owner.UID)
	admit := r.launchers.Agents()
	var answers []runtime.SlotAnswer
	for _, slot := range slots {
		token, _, err := r.roleClaim(owner, slot, served)
		if err != nil {
			return nil, fmt.Errorf("the claim of the slot %s: %w", slot, err)
		}
		run, open := runs[token]
		if _, connected := r.launchers.State(token, owner.UID); !open || !connected {
			return nil, fmt.Errorf("the launcher of the slot %s (%s) is not connected, so what it runs cannot be read", slot, token)
		}
		answer := runtime.SlotAnswer{Token: token, Generation: run.Generation, Connection: run.Connection}
		if run.Generation != 0 {
			answer.Status, err = admit.AgentAdmission(ctx, token, owner.UID, run.Generation, shimwire.AdmissionOpStatus)
			if err != nil {
				return nil, fmt.Errorf("%s did not answer its status: %w", token, err)
			}
		}
		answers = append(answers, answer)
	}
	return answers, nil
}

// SettleIssue finishes the transition that the record of the actor uid holds, under the actor's lock, and resumes
// the actor when its record holds it suspended and resume is set or a wake owes its resume (ResumeOwed).
func (r *Runtime) SettleIssue(ctx context.Context, uid string, resume bool) (runtime.IssueSleep, error) {
	read := func() (Owner, error) {
		owner, ok, err := r.owners.ByUID(ctx, uid)
		switch {
		case err != nil:
			return Owner{}, fmt.Errorf("read the owner record of actor %s: %w", uid, err)
		case !ok || owner.Deleting():
			return Owner{}, fmt.Errorf("%w: actor %s", runtime.ErrNoActor, uid)
		}
		return owner, nil
	}
	owner, err := read()
	if err != nil {
		return runtime.IssueSleep{UID: uid}, err
	}
	defer r.lock(owner.Key)()
	if owner, err = read(); err != nil {
		return runtime.IssueSleep{UID: uid}, err
	}
	records, err := r.sleepRecords()
	if err != nil {
		return r.issueSleep(owner, Sleep{Transition: unreadTransition}), err
	}
	owner, sleep, err := r.settle(ctx, records, owner)
	if err != nil {
		return r.readSleep(ctx, records, owner), fmt.Errorf("finish the transition of actor %s (uid %s): %w", owner.Name, uid, err)
	}
	if !sleep.Suspended || !resume && !sleep.ResumeOwed {
		return r.issueSleep(owner, sleep), nil
	}
	_, resumed, err := r.resume(ctx, records, owner, sleep)
	if err != nil {
		return r.readSleep(ctx, records, resumed), fmt.Errorf("resume actor %s (uid %s): %w", owner.Name, uid, err)
	}
	r.log.Info("actor runtime: a quiet actor is resumed", "key", r.quietKey(owner), "actor", owner.Name, "uid", uid, "owed", sleep.ResumeOwed)
	return r.issueSleep(resumed, Sleep{}), nil
}

// IssueSleeps reads each actor, of an issue or of the controller, that its record holds suspended or in a
// transition.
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
		if sleep.Owner.Kind != OwnerIssue && sleep.Owner.Kind != OwnerController {
			continue
		}
		out = append(out, r.issueSleep(sleep.Owner, sleep.Sleep))
	}
	return out, nil
}
