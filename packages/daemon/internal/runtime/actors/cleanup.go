package actors

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var _ runtime.ActorDeleter = (*Runtime)(nil)

// CleanupTree deletes the actor of each issue of the tree, and its volume, unless the actor holds
// work: a role that runs, a report its launchers have not sent, a saved report with no final answer,
// a saved request its launcher cannot read, or work its workspace has not pushed. A held actor stays
// with its volume, the daemon alerts naming the issue, and CleanupTree returns a wait, so that its
// caller tries the cleanup again.
func (r *Runtime) CleanupTree(ctx context.Context, tree string) error {
	owners, err := r.owners.Tree(ctx, tree)
	if err != nil {
		return fmt.Errorf("cleanup of tree %s: read its actors: %w", tree, err)
	}
	var held []string
	for _, owner := range owners {
		err := r.deleteIssueActor(ctx, owner, DeleteCleanup)
		var hold *runtime.ActorHeldError
		switch {
		case errors.As(err, &hold):
			held = append(held, hold.Error())
		case err != nil:
			return fmt.Errorf("cleanup of tree %s: %w", tree, err)
		}
	}
	if len(held) > 0 {
		return wait.Errorf("cleanup of tree %s waits: %s", tree, strings.Join(held, "; "))
	}
	return nil
}

// DeleteRescuedIssueActor deletes the issue's actor and its volume on an operator's word that the
// issue's work is saved elsewhere. It reads no unpushed work, but a role that runs, a saved report
// with no final answer, or a saved request the launcher cannot read, still holds the actor: a
// *runtime.ActorHeldError. The issue's live owner record stands for its actor until Agent Substrate
// answers DeleteActor for the record's UID: it succeeded, or answered NotFound for that UID. A call
// after a delete that stopped halfway, with the record intended deleted and not yet closed, sends
// DeleteActor again and closes the record; that finishes an actor left in DELETING and one already
// gone alike. Agent Substrate deletes an actor's volumes inside DeleteActor, before the actor, so
// the daemon reads no volume: an issue with no live record has no actor, and the call returns
// runtime.ErrNoActor.
func (r *Runtime) DeleteRescuedIssueActor(ctx context.Context, issue string) error {
	owner, ok, err := r.owners.Live(ctx, OwnerIssue, issue)
	if err != nil {
		return fmt.Errorf("read the actor of %s: %w", issue, err)
	}
	if !ok {
		return fmt.Errorf("issue %s of project %s: %w", issue, r.project, runtime.ErrNoActor)
	}
	return r.deleteIssueActor(ctx, owner, DeleteRescued)
}

// deleteIssueActor deletes the owner's actor under its key lock. It reads the record again under
// the lock, and finishes a transition the record holds. It then closes the actor's admission
// (fence): no role's hello is admitted and, under the lock, no role starts, until the call ends.
// Only then is the actor read: no role runs in it and its launchers hold no report they have not
// sent, so no writer is left that could write a saved report, then its saved reports and, for a
// cleanup, its unpushed work; the record then takes the delete at once. From there no launcher's
// hello is admitted and no role starts in it (ErrOwnerDeleting). A later call, as after a delete
// that stopped halfway, closes the admission and reads the actor again in full before it sends
// DeleteActor again: an actor it cannot read, as one whose launcher is not connected, is held. The
// record closes on Agent Substrate's answer for the record's UID: DeleteActor succeeded, or
// answered NotFound for that UID. A record whose CreateActor never answered sends the same create,
// with the same request ID, again (createRecorded): an actor that it binds never ran, so it is
// deleted with nothing read, and a create that is refused closes the record with no actor.
func (r *Runtime) deleteIssueActor(ctx context.Context, owner Owner, reason DeleteReason) error {
	defer r.lock(owner.Key)()
	current, ok, err := r.owners.Live(ctx, owner.Kind, owner.Key)
	switch {
	case err != nil:
		return fmt.Errorf("read the actor of %s again: %w", owner.Key, err)
	case !ok || current.Name != owner.Name:
		return nil
	}
	owner = current
	switch {
	case owner.UID == "":
		bound, err := r.createRecorded(ctx, owner)
		if errors.Is(err, errCreateAborted) {
			r.log.Info("actor runtime: a cleanup closed the record of an actor that was never created", "issue", owner.Key, "actor", owner.Name, "error", err)
			return nil
		}
		if err != nil {
			return err
		}
		marked, err := r.owners.MarkDeleting(ctx, bound.UID, bound.Revision, reason)
		if err != nil {
			return fmt.Errorf("record the delete of actor %s, which never ran: %w", bound.Name, err)
		}
		owner = marked
	case !owner.Deleting():
		if err := r.settleForDelete(ctx, owner); err != nil {
			return err
		}
		if err := r.heldAlert(ctx, owner, r.holds(ctx, owner, reason == DeleteCleanup)); err != nil {
			return err
		}
		current, _, err := r.owners.ByUID(ctx, owner.UID)
		if err != nil {
			return fmt.Errorf("read the actor of %s again: %w", owner.Key, err)
		}
		marked, err := r.owners.MarkDeleting(ctx, owner.UID, current.Revision, reason)
		if err != nil {
			return fmt.Errorf("record the delete of actor %s: %w", owner.Name, err)
		}
		owner = marked
	case r.readable(owner):
		if err := r.heldAlert(ctx, owner, r.holds(ctx, owner, owner.DeleteReason == DeleteCleanup)); err != nil {
			return err
		}
	}
	return r.finishDelete(ctx, owner, false)
}

// finishDelete sends the DeleteActor of the owner's record, which is intended deleted, guarded by the record's UID,
// and closes the record once Agent Substrate answered that the delete succeeded or found no actor of that UID. With
// resend, a call that got no response goes again until Agent Substrate answers or ctx ends. The caller holds the
// actor's key lock.
func (r *Runtime) finishDelete(ctx context.Context, owner Owner, resend bool) error {
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	send := func(ctx context.Context) error { return r.substrate.DeleteActor(ctx, ref) }
	var err error
	if resend {
		err = r.resend(ctx, owner, "DeleteActor", send)
	} else {
		err = send(ctx)
	}
	if err != nil && !errors.Is(err, substrate.ErrGone) {
		return fmt.Errorf("delete actor %s (uid %s): %w", owner.Name, owner.UID, err)
	}
	r.dropLinks(owner.UID)
	if _, err := r.owners.MarkDeleted(ctx, owner.UID, owner.DeleteReason); err != nil {
		return fmt.Errorf("record actor %s deleted: %w", owner.Name, err)
	}
	r.mu.Lock()
	delete(r.repos, owner.Key)
	delete(r.places, owner.Key)
	delete(r.known, owner.Key)
	r.mu.Unlock()
	r.log.Info("actor runtime: deleted an actor and its volume", "key", owner.Key, "actor", owner.Name, "uid", owner.UID, "reason", owner.DeleteReason)
	return nil
}

// settleForDelete finishes a transition the owner's record holds. A transition that cannot finish, such as a rescue
// whose pod may remain, holds the actor.
func (r *Runtime) settleForDelete(ctx context.Context, owner Owner) error {
	records, err := r.sleepRecords()
	if err != nil {
		return err
	}
	if _, _, err := r.settle(ctx, records, owner); err != nil {
		return r.heldAlert(ctx, owner, &runtime.ActorHeldError{Issue: owner.Key, Reason: err.Error()})
	}
	return nil
}

// heldAlert alerts naming the issue when err holds the owner's actor (*runtime.ActorHeldError), and returns err.
func (r *Runtime) heldAlert(ctx context.Context, owner Owner, err error) error {
	var hold *runtime.ActorHeldError
	if errors.As(err, &hold) {
		r.alert(ctx, "actor-cleanup-held", owner.Key, "actor-cleanup-held/"+owner.UID, hold.Error())
	}
	return err
}

// fence closes the admission of the actor uid until the returned func runs: the resolver admits no role's hello in
// it (refuseFenced), and sends no adoption again until it opens (readopt). The caller holds the actor's key lock,
// under which no role starts in it.
func (r *Runtime) fence(uid string) func() {
	r.fenced.Store(uid, struct{}{})
	return func() { r.fenced.Delete(uid) }
}

// isFenced says whether a delete holds the actor uid's admission closed (fence).
func (r *Runtime) isFenced(uid string) bool {
	_, fenced := r.fenced.Load(uid)
	return fenced
}

// roleSlots is each slot of the owner's actor whose launcher a delete reads, and the slots the actor's
// launcher serves (link.Roles): the slots the daemon adopts into every actor of the owner's kind, and
// for an issue actor each slot its launcher serves too, as a plan agent's that a later adoption added.
func (r *Runtime) roleSlots(owner Owner, link *launcherconn.Link) ([]claim.Agent, []string) {
	slots, served := r.slots(owner.Kind), link.Roles()
	if owner.Kind == OwnerIssue {
		slots = withServed(slots, served)
	}
	return slots, served
}

// holds reads what keeps the owner's actor: a role that runs, a launcher that holds a report it has
// not sent, its launcher's saved-report list, and with unpushed, its workspace's unpushed work. An
// actor whose launchers are not connected cannot be read, so it is held too.
func (r *Runtime) holds(ctx context.Context, owner Owner, unpushed bool) error {
	held := func(reason string, keys, unread []string) error {
		return &runtime.ActorHeldError{Issue: owner.Key, Keys: keys, Unread: unread, Reason: reason}
	}
	link := r.links.Link(owner.UID, owner.UID)
	if link == nil || link.Closed() {
		return held(fmt.Sprintf("its launcher (actor %s) is not connected, so its saved reports cannot be read", owner.Name), nil, nil)
	}
	slots, served := r.roleSlots(owner, link)
	for _, slot := range slots {
		token, _, err := r.roleClaim(owner, slot, served)
		if err != nil {
			return held(fmt.Sprintf("the claim of its %s: %v", slot, err), nil, nil)
		}
		state, connected := r.launchers.State(token, owner.UID)
		switch {
		case !connected:
			return held(fmt.Sprintf("its %s launcher is not connected, so whether the %s runs cannot be read", slot, slot), nil, nil)
		case state.Child != nil:
			return held(fmt.Sprintf("its %s runs generation %d: a delete needs the actor with no role running", slot, state.Child.Generation), nil, nil)
		case state.UnsentReports > 0 || state.UnansweredReports > 0 || state.UnsentReportsUnknown:
			return held(fmt.Sprintf("its %s launcher holds reports it has not sent (%d unsent, %d unanswered, count unknown %t)",
				slot, state.UnsentReports, state.UnansweredReports, state.UnsentReportsUnknown), nil, nil)
		}
	}
	listing, cancel := context.WithTimeout(ctx, launchBound)
	defer cancel()
	list, err := link.SavedList(listing)
	if err != nil {
		return held(fmt.Sprintf("its saved reports cannot be read: %v", err), nil, nil)
	}
	var keys []string
	for _, hold := range list.Holds {
		keys = append(keys, hold.Slot+"/"+hold.Key)
	}
	if len(keys) > 0 || len(list.Unread) > 0 || list.Error != "" {
		reason := ""
		if list.Error != "" {
			reason = "its launcher could not list its saved reports: " + list.Error
		}
		return held(reason, keys, list.Unread)
	}
	if !unpushed {
		return nil
	}
	var merged []string
	if r.mergedHeads != nil {
		if merged, err = r.mergedHeads(ctx, owner.Key); err != nil {
			return held(fmt.Sprintf("its merged heads cannot be read: %v", err), nil, nil)
		}
	}
	work, err := r.PodWorkspaceWork(ctx, owner.Key, merged)
	switch {
	case err != nil:
		return held(fmt.Sprintf("its workspace cannot be read: %v", err), nil, nil)
	case work.Changed || work.Count > 0:
		return held(fmt.Sprintf("its workspace holds unpushed work (%d commits, changed files %t)", work.Count, work.Changed), nil, nil)
	}
	return nil
}

// readable says whether the actor's launcher and each role's launcher are connected, so that holds
// can read them.
func (r *Runtime) readable(owner Owner) bool {
	link := r.links.Link(owner.UID, owner.UID)
	if link == nil {
		return false
	}
	slots, served := r.roleSlots(owner, link)
	for _, slot := range slots {
		token, _, err := r.roleClaim(owner, slot, served)
		if err != nil {
			return false
		}
		if _, connected := r.launchers.State(token, owner.UID); !connected {
			return false
		}
	}
	return true
}
