package actors

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.CallerSource = (*Runtime)(nil)

// Callers lists the actors of the project's live owner records whose record holds the actor's UID,
// which is the actorUID of its token: an issue's actor with its issue, the controller's with none.
// A record whose create has no UID yet runs no caller. A record whose delete the daemon means
// starts and admits no role again, so its actor is no caller either. A suspended actor, and one
// created but not yet started, stay listed: an entry matches only a call that carries its own UID,
// such an actor makes no call until it runs, and once it runs its calls take their class at once,
// with no wake.
func (r *Runtime) Callers(ctx context.Context) ([]runtime.Caller, error) {
	owners, err := r.owners.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the actor owner records of project %s: %w", r.project, err)
	}
	callers := make([]runtime.Caller, 0, len(owners))
	for _, owner := range owners {
		if owner.UID == "" || owner.Deleting() {
			continue
		}
		switch owner.Kind {
		case OwnerIssue:
			callers = append(callers, runtime.Caller{UID: owner.UID, Issue: owner.Key})
		case OwnerController:
			callers = append(callers, runtime.Caller{UID: owner.UID, Controller: true})
		}
	}
	return callers, nil
}

// WatchCallers makes the runtime call wake after each owner record write that adds or removes a
// caller: the bind of a created actor's UID, and the delete that the daemon means or records.
func (r *Runtime) WatchCallers(wake func()) {
	if wake == nil {
		r.callersWake.Store(nil)
		return
	}
	r.callersWake.Store(&wake)
}

func (r *Runtime) wakeCallers() {
	if wake := r.callersWake.Load(); wake != nil {
		(*wake)()
	}
}
