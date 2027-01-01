package actors

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
// the lock. An actor that runs is read first: no role runs in it and its launchers hold no report
// they have not sent, so no agent writes a saved report, then its saved reports and, for a cleanup,
// its unpushed work; the record then takes the delete at once. From there no launcher's hello is
// admitted and no role starts in it (ErrOwnerDeleting), so nothing writes on its volume, and a later
// call reads it again only while its launcher is connected, and otherwise sends DeleteActor again.
// The record closes on Agent Substrate's answer for the record's UID: DeleteActor succeeded, or
// answered NotFound for that UID. A record whose CreateActor never answered sends the same create
// again; an actor that it binds never ran, so it is deleted with nothing read.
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
		bound, err := r.finishCreate(ctx, owner)
		if err != nil || bound.UID == "" {
			return err
		}
		marked, err := r.owners.MarkDeleting(ctx, bound.UID, bound.Revision, reason)
		if err != nil {
			return fmt.Errorf("record the delete of actor %s, which never ran: %w", bound.Name, err)
		}
		owner = marked
	case !owner.Deleting():
		if err := r.deleteChecks(ctx, owner, reason); err != nil {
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
		if err := r.holds(ctx, owner, owner.DeleteReason == DeleteCleanup); err != nil {
			return err
		}
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	if err := r.substrate.DeleteActor(ctx, ref); err != nil && !errors.Is(err, substrate.ErrGone) {
		return fmt.Errorf("delete actor %s (uid %s): %w", owner.Name, owner.UID, err)
	}
	r.dropLinks(owner.UID)
	if _, err := r.owners.MarkDeleted(ctx, owner.UID, owner.DeleteReason); err != nil {
		return fmt.Errorf("record actor %s deleted: %w", owner.Name, err)
	}
	r.mu.Lock()
	delete(r.repos, owner.Key)
	delete(r.known, owner.Key)
	r.mu.Unlock()
	r.log.Info("actor runtime: deleted an issue's actor and its volume", "issue", owner.Key, "actor", owner.Name, "uid", owner.UID, "reason", reason)
	return nil
}

// deleteChecks finishes a transition the owner's record holds and reads what holds its actor. A
// transition that cannot finish, such as a rescue whose pod may remain, holds the actor too.
func (r *Runtime) deleteChecks(ctx context.Context, owner Owner, reason DeleteReason) error {
	held := func(err error) error {
		var hold *runtime.ActorHeldError
		if errors.As(err, &hold) {
			r.alert(ctx, "actor-cleanup-held", owner.Key, "actor-cleanup-held/"+owner.UID, hold.Error())
		}
		return err
	}
	records, err := r.sleepRecords()
	if err != nil {
		return err
	}
	if _, _, err := r.settle(ctx, records, owner); err != nil {
		return held(&runtime.ActorHeldError{Issue: owner.Key, Reason: err.Error()})
	}
	return held(r.holds(ctx, owner, reason == DeleteCleanup))
}

// finishCreate sends again the CreateActor of a record that holds no UID, whose earlier call got no
// answer, and binds the UID of the actor of its name. An answer that refuses the create leaves the
// name to tell: Agent Substrate's CreateActor takes no request ID, so the daemon reads the actor of
// the recorded name. A name that holds none closes the record, which has no actor; the record is
// returned with no UID.
func (r *Runtime) finishCreate(ctx context.Context, owner Owner) (Owner, error) {
	var created substrate.Actor
	err := r.resend(ctx, owner, "CreateActor", func(ctx context.Context) error {
		actor, err := r.substrate.CreateActor(ctx, owner.Atespace, owner.Name, owner.Template)
		created = actor
		return err
	})
	if errors.Is(err, errNoAnswer) {
		return owner, err
	}
	if err != nil {
		found, readErr := r.substrate.GetActor(ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name})
		switch {
		case errors.Is(readErr, substrate.ErrGone):
			closed, closeErr := r.owners.CloseUnbound(ctx, owner.Atespace, owner.Name)
			if closeErr != nil {
				return owner, fmt.Errorf("close the record of actor %s, which was never created: %w", owner.Name, errors.Join(err, closeErr))
			}
			return closed, nil
		case readErr != nil:
			return owner, fmt.Errorf("create actor %s again: %w", owner.Name, errors.Join(err, readErr))
		}
		created = found
	}
	bound, err := r.owners.Bind(ctx, owner.Atespace, owner.Name, created.UID)
	if err != nil {
		return owner, fmt.Errorf("bind actor %s (uid %s): %w", owner.Name, created.UID, err)
	}
	return bound, nil
}

// readable says whether the actor's launcher and each role's launcher are connected, so that holds
// can read them.
func (r *Runtime) readable(owner Owner) bool {
	if r.links.Link(owner.UID, owner.UID) == nil {
		return false
	}
	for _, slot := range r.slots(owner.Kind) {
		token, _, err := r.roleClaim(owner, slot)
		if err != nil {
			return false
		}
		if _, connected := r.launchers.State(token, owner.UID); !connected {
			return false
		}
	}
	return true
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
	for _, slot := range r.slots(owner.Kind) {
		token, _, err := r.roleClaim(owner, slot)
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
