package actors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// Rescue is what an operator's admitted rescue uses: the claim writer's client, which issues the
// read-only claim of an actor's work volume, and the copy of that claim out as a tar stream.
type Rescue struct {
	Claims interface {
		Issue(ctx context.Context, req actorrequests.ClaimRequest) (actorrequests.IssuedClaim, error)
	}
	Copy func(ctx context.Context, claim actorrequests.IssuedClaim, out io.Writer) error
}

// Outcome is the answer of an admitted suspend, resume or reach-resume: the actor and its state.
type Outcome struct {
	Actor string `json:"actor"`
	UID   string `json:"actor_uid"`
	State string `json:"state"`
}

var _ actorrequests.Actors = (*Runtime)(nil)

// Owned answers nil for a live actor of the daemon's project whose UID is uid in atespace: its
// owner record is bound to that UID and not intended deleted.
func (r *Runtime) Owned(ctx context.Context, atespace, uid string) error {
	_, err := r.ownedActor(ctx, atespace, uid)
	return err
}

func (r *Runtime) ownedActor(ctx context.Context, atespace, uid string) (Owner, error) {
	if atespace != r.atespace {
		return Owner{}, fmt.Errorf("atespace %s is not project %s's (%s): %w", atespace, r.project, r.atespace, actorrequests.ErrNotOwned)
	}
	owner, ok, err := r.owners.ByUID(ctx, uid)
	switch {
	case err != nil:
		return Owner{}, fmt.Errorf("read the owner record of actor %s: %w", uid, err)
	case !ok || owner.UID != uid || owner.Atespace != atespace:
		return Owner{}, fmt.Errorf("actor %s/%s: %w", atespace, uid, actorrequests.ErrNotOwned)
	case owner.Deleting():
		return Owner{}, fmt.Errorf("actor %s/%s is intended deleted: %w", atespace, uid, actorrequests.ErrNotOwned)
	}
	return owner, nil
}

// Serve runs an operator's admitted request on one of the daemon's actors. Each takes the actor's
// key lock, which a spawn, a stop and a delete of the actor take too, so none of them runs beside
// it in this daemon. A suspend suspends the actor, and the daemon resumes it at its next start of
// a role; a resume and a reach-resume resume it and wait for its launcher; a rescue copies a
// suspended actor's work out read-only. A Legion actor holds no session, so a move and a return
// are refused.
func (r *Runtime) Serve(ctx context.Context, op actorrequests.Op, atespace, uid string, body json.RawMessage) (any, error) {
	if len(body) != 0 {
		return nil, fmt.Errorf("a %s takes no body: %w", op, actorrequests.ErrBadRequest)
	}
	owner, err := r.ownedActor(ctx, atespace, uid)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", actorrequests.ErrRefused, err)
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	switch op {
	case actorrequests.OpSuspend:
		defer r.lock(owner.Key)()
		actor, err := r.substrate.SuspendActor(ctx, ref)
		if err != nil {
			return nil, fmt.Errorf("suspend actor %s (uid %s): %w", owner.Name, owner.UID, err)
		}
		r.log.Info("actor runtime: suspended an actor at an operator's request", "issue", owner.Key, "actor", owner.Name, "uid", owner.UID, "state", actor.State)
		return Outcome{Actor: owner.Name, UID: owner.UID, State: actor.State.String()}, nil
	case actorrequests.OpResume, actorrequests.OpReachResume:
		defer r.lock(owner.Key)()
		resuming, cancel := context.WithTimeout(ctx, r.provisionBound)
		defer cancel()
		if _, err := r.ensureRunning(resuming, owner); err != nil {
			return nil, err
		}
		r.log.Info("actor runtime: resumed an actor at an operator's request", "op", op, "issue", owner.Key, "actor", owner.Name, "uid", owner.UID)
		return Outcome{Actor: owner.Name, UID: owner.UID, State: substrate.StateRunning.String()}, nil
	case actorrequests.OpRescue:
		if r.rescue == nil || r.rescue.Claims == nil || r.rescue.Copy == nil {
			return nil, fmt.Errorf("this daemon has no rescue set up (runtime.actors.operators): %w", actorrequests.ErrRefused)
		}
		return actorrequests.StreamResult(func(w io.Writer) error { return r.rescueActor(ctx, owner, w) }), nil
	case actorrequests.OpMove, actorrequests.OpReturn:
		return nil, fmt.Errorf("a Legion actor holds no session to move into or out of an actor: %w", actorrequests.ErrRefused)
	}
	return nil, fmt.Errorf("unknown owner operation %q: %w", op, actorrequests.ErrBadRequest)
}

// rescueActor copies the work of owner's actor out while it holds the actor's key lock, so no
// spawn resumes the actor during the copy. It copies only a SUSPENDED actor, whose worker Agent
// Substrate stopped, and asks the claim writer for the read-only claim of the work volume Agent
// Substrate lists for it.
func (r *Runtime) rescueActor(ctx context.Context, owner Owner, w io.Writer) error {
	defer r.lock(owner.Key)()
	current, err := r.ownedActor(ctx, owner.Atespace, owner.UID)
	if err != nil {
		return fmt.Errorf("%w: %w", actorrequests.ErrRefused, err)
	}
	actor, err := r.substrate.GetActor(ctx, substrate.Ref{Atespace: current.Atespace, Name: current.Name})
	switch {
	case errors.Is(err, substrate.ErrGone):
		return fmt.Errorf("actor %s is gone: %w", current.Name, actorrequests.ErrRefused)
	case err != nil:
		return fmt.Errorf("read actor %s: %w", current.Name, err)
	case actor.UID != current.UID:
		return fmt.Errorf("the name %s holds actor %s, not %s: %w", current.Name, actor.UID, current.UID, actorrequests.ErrRefused)
	case actor.State != substrate.StateSuspended:
		return fmt.Errorf("actor %s is %s: a rescue copies only a suspended actor, whose worker has stopped: %w", current.Name, actor.State, actorrequests.ErrRefused)
	case len(actor.Volumes) != 1:
		return fmt.Errorf("Agent Substrate lists %d work volumes of actor %s, want one", len(actor.Volumes), current.Name)
	}
	issued, err := r.rescue.Claims.Issue(ctx, actorrequests.ClaimRequest{
		ActorUID: current.UID, Atespace: current.Atespace, ActorName: current.Name, ExternalVolume: actor.Volumes[0], Purpose: actorrequests.ClaimRescue,
	})
	if err != nil {
		return fmt.Errorf("the claim of actor %s's work volume: %w", current.Name, err)
	}
	if err := actorrequests.CheckIssued(issued, current.UID); err != nil {
		return err
	}
	copied := &countingWriter{w: w}
	if err := r.rescue.Copy(ctx, issued, copied); err != nil {
		return fmt.Errorf("copy actor %s's work out: %w", current.Name, err)
	}
	if copied.n == 0 {
		return fmt.Errorf("the copy of actor %s's work wrote no archive", current.Name)
	}
	r.log.Info("actor runtime: copied an actor's work out at an operator's rescue", "issue", current.Key, "actor", current.Name, "uid", current.UID, "bytes", copied.n)
	return nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}
