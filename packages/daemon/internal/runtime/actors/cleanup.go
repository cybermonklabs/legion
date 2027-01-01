package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// deletePoll is how often a delete reads whether Agent Substrate has removed the actor.
const deletePoll = time.Second

var _ runtime.ActorDeleter = (*Runtime)(nil)

// CleanupTree deletes the actor of each issue of the tree, and its volume, unless the actor holds
// work: a saved report with no final answer, a saved request its launcher cannot read, or work its
// workspace has not pushed. A held actor stays with its volume, the daemon alerts naming the issue,
// and CleanupTree returns a wait, so that its caller tries the cleanup again.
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
// issue's work is saved elsewhere. It reads no unpushed work, but a saved report with no final
// answer, or a saved request the launcher cannot read, still holds the actor: a
// *runtime.ActorHeldError. The issue's live owner record stands for its actor until Agent Substrate
// no longer holds it: DeleteActor succeeded, or answered NotFound for the record's UID. A call after
// a delete that stopped halfway, with the record intended deleted and not yet closed, sends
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

// deleteIssueActor reads what holds the owner's actor, then records the delete, deletes the actor
// with its UID, waits until Agent Substrate no longer holds it, and closes the record.
func (r *Runtime) deleteIssueActor(ctx context.Context, owner Owner, reason DeleteReason) error {
	defer r.lock(owner.Key)()
	if owner.UID == "" {
		// A record whose CreateActor never answered: the name it holds tells whether an actor came of
		// it, once no create of it can still commit. The client ends each create after provisionBound
		// and Agent Substrate after 10 minutes, and this daemon holds the key's lock, so only an earlier
		// daemon's create can still be in flight, for provisionBound from the record at most.
		if settled := owner.CreatedAt.Add(provisionBound); r.now().Before(settled) {
			return &runtime.ActorHeldError{Issue: owner.Key, Reason: fmt.Sprintf(
				"its actor %s has no UID, and a create of it can still commit at Agent Substrate until %s", owner.Name, settled.UTC().Format(time.RFC3339))}
		}
		// None: close the record. One: bind it, and delete it as any other.
		found, err := r.substrate.GetActor(ctx, substrate.Ref{Atespace: owner.Atespace, Name: owner.Name})
		switch {
		case errors.Is(err, substrate.ErrGone):
			if _, err := r.owners.CloseUnbound(ctx, owner.Atespace, owner.Name); err != nil {
				return fmt.Errorf("close the record of actor %s, which was never created: %w", owner.Name, err)
			}
			return nil
		case err != nil:
			return fmt.Errorf("read whether actor %s was created: %w", owner.Name, err)
		}
		bound, err := r.owners.Bind(ctx, owner.Atespace, owner.Name, found.UID)
		if err != nil {
			return fmt.Errorf("bind actor %s (uid %s): %w", owner.Name, found.UID, err)
		}
		owner = bound
	}
	if !owner.Deleting() {
		resumed, err := r.resumeSuspended(ctx, owner)
		if err != nil {
			r.alert(ctx, "actor-cleanup-held", owner.Key, "actor-cleanup-held/"+owner.UID, err.Error())
			return err
		}
		owner = resumed
		if err := r.holds(ctx, owner, reason == DeleteCleanup); err != nil {
			var hold *runtime.ActorHeldError
			if errors.As(err, &hold) {
				r.alert(ctx, "actor-cleanup-held", owner.Key, "actor-cleanup-held/"+owner.UID, hold.Error())
			}
			return err
		}
		marked, err := r.owners.MarkDeleting(ctx, owner.UID, owner.Revision, reason)
		if err != nil {
			return fmt.Errorf("record the delete of actor %s: %w", owner.Name, err)
		}
		owner = marked
	}
	if owner.UID != "" {
		ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
		if err := r.substrate.DeleteActor(ctx, ref); err != nil && !errors.Is(err, substrate.ErrGone) {
			return fmt.Errorf("delete actor %s (uid %s): %w", owner.Name, owner.UID, err)
		}
		if err := r.awaitGone(ctx, ref); err != nil {
			return err
		}
		if link := r.links.Link(owner.UID, owner.UID); link != nil {
			link.Close()
		}
	}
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

// resumeSuspended resumes the owner's actor when its record holds a quiet suspend, or a transition to one, so that
// its launcher connects and the checks of the delete can read its saved reports and its workspace. The caller
// holds the actor's lock, so no suspend comes between. Once its launcher has connected, it records the actor
// running, and returns the record. A resume that fails holds the actor (*runtime.ActorHeldError).
func (r *Runtime) resumeSuspended(ctx context.Context, owner Owner) (Owner, error) {
	records, ok := r.owners.(SleepRecords)
	if !ok || owner.Kind != OwnerIssue || owner.UID == "" {
		return owner, nil
	}
	held := func(err error) (Owner, error) {
		return owner, &runtime.ActorHeldError{Issue: owner.Key, Reason: fmt.Sprintf(
			"its actor %s is suspended, and its resume for the checks of the delete failed: %v", owner.Name, err)}
	}
	sleeps, err := records.Sleeps(ctx)
	if err != nil {
		return held(fmt.Errorf("read whether it is suspended: %w", err))
	}
	if !slices.ContainsFunc(sleeps, func(sleep OwnerSleep) bool { return sleep.Owner.UID == owner.UID }) {
		return owner, nil
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	if err := r.substrate.PutEgressPolicy(ctx, ref, r.rules); err != nil {
		return held(fmt.Errorf("write its egress policy: %w", err))
	}
	if _, err := r.substrate.ResumeActor(ctx, ref); err != nil {
		return held(fmt.Errorf("resume it: %w", err))
	}
	connecting, cancel := context.WithTimeout(ctx, launchBound)
	defer cancel()
	if _, err := r.links.Await(connecting, owner.UID, owner.UID); err != nil {
		return held(fmt.Errorf("wait for its launcher: %w", err))
	}
	running, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{})
	if err != nil {
		return held(fmt.Errorf("record it running: %w", err))
	}
	r.log.Info("actor runtime: a suspended actor is resumed for the checks of its delete", "issue", owner.Key, "actor", owner.Name, "uid", owner.UID)
	return running, nil
}

// holds reads what keeps the owner's actor: its launcher's saved-report list, and with unpushed,
// its workspace's unpushed work. An actor whose launcher is not connected cannot be read, so it is
// held too.
func (r *Runtime) holds(ctx context.Context, owner Owner, unpushed bool) error {
	held := func(reason string, keys, unread []string) error {
		return &runtime.ActorHeldError{Issue: owner.Key, Keys: keys, Unread: unread, Reason: reason}
	}
	link := r.links.Link(owner.UID, owner.UID)
	if link == nil || link.Closed() {
		return held(fmt.Sprintf("its launcher (actor %s) is not connected, so its saved reports cannot be read", owner.Name), nil, nil)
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

// awaitGone waits until Agent Substrate holds no actor of ref's name and UID.
func (r *Runtime) awaitGone(ctx context.Context, ref substrate.Ref) error {
	bounded, cancel := context.WithTimeout(ctx, r.provisionBound)
	defer cancel()
	for {
		actor, err := r.substrate.GetActor(bounded, substrate.Ref{Atespace: ref.Atespace, Name: ref.Name})
		switch {
		case errors.Is(err, substrate.ErrGone):
			return nil
		case err == nil && actor.UID != ref.UID:
			return nil
		case err != nil && bounded.Err() != nil:
			return fmt.Errorf("wait for the delete of actor %s (uid %s): %w", ref.Name, ref.UID, err)
		}
		select {
		case <-bounded.Done():
			return fmt.Errorf("wait for the delete of actor %s (uid %s): %w", ref.Name, ref.UID, bounded.Err())
		case <-time.After(deletePoll):
		}
	}
}
