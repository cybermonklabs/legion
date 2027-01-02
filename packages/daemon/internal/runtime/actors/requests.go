package actors

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// Rescue is what an operator's admitted rescue uses: the claim writer's client, which issues the
// read-only claim of an actor's work volume; the rescue placements of the worker classes, of which
// the worker pool that the actor's record holds picks one; the copy of that claim out as a tar
// stream through the rescue pod of the name it is given, placed as the placement says; and the
// removal of a rescue pod, which answers whether the pod is gone. The actor resumes only once its
// rescue pod is gone. Copy sends the pod's create only before its sendBy, with the server-side
// timeout CreateTimeout (zero is actorrequests.RescueCreateTimeout, which actorrequests.RescuePods
// sends), and answers actorrequests.ErrRescuePodMayRemain when the create got no answer.
type Rescue struct {
	Claims interface {
		Issue(ctx context.Context, req actorrequests.ClaimRequest) (actorrequests.IssuedClaim, error)
	}
	Placements    actorrequests.Placements
	Copy          func(ctx context.Context, claim actorrequests.IssuedClaim, pod string, placement actorrequests.Placement, sendBy time.Time, out io.Writer) error
	RemovePod     func(ctx context.Context, pod string) (gone bool, err error)
	CreateTimeout time.Duration
}

// rescueRemoveBound bounds the removal of a rescue pod after its copy, also once the operator's
// request has ended.
const rescueRemoveBound = time.Minute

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
// it in this daemon, and reads the actor's record again under it. Each finishes first a transition
// that the record holds. A suspend records the suspend and suspends the actor, unless an agent in
// an issue actor waits for its own job (SuspendHold); the daemon resumes the actor at its next start
// of a role. A resume and a reach-resume record the resume, resume the actor and wait until its
// launcher serves its link: a Legion actor has no session to reach, so a reach-resume is a resume.
// A rescue copies a suspended actor's work out read-only. A Legion actor holds no session, so a move
// and a return are refused. A lifecycle call goes until Agent Substrate answers, for at most
// provisionBound, also once the operator's request has ended: the record keeps a call that got no
// answer, and the actor's next step sends it again.
func (r *Runtime) Serve(ctx context.Context, op actorrequests.Op, atespace, uid string, body json.RawMessage) (any, error) {
	if len(body) != 0 {
		return nil, fmt.Errorf("a %s takes no body: %w", op, actorrequests.ErrBadRequest)
	}
	owner, err := r.ownedActor(ctx, atespace, uid)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", actorrequests.ErrRefused, err)
	}
	switch op {
	case actorrequests.OpSuspend, actorrequests.OpResume, actorrequests.OpReachResume:
		defer r.lock(owner.Key)()
		bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.provisionBound)
		defer cancel()
		current, err := r.ownedActor(bounded, atespace, uid)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", actorrequests.ErrRefused, err)
		}
		if op == actorrequests.OpSuspend {
			return r.suspendAtRequest(bounded, current)
		}
		if _, err := r.ensureRunning(bounded, current); err != nil {
			return nil, err
		}
		r.log.Info("actor runtime: resumed an actor at an operator's request", "op", op, "key", current.Key, "actor", current.Name, "uid", current.UID)
		return Outcome{Actor: current.Name, UID: current.UID, State: substrate.StateRunning.String()}, nil
	case actorrequests.OpRescue:
		if r.rescue == nil || r.rescue.Claims == nil || r.rescue.Copy == nil || r.rescue.RemovePod == nil {
			return nil, fmt.Errorf("this daemon has no rescue set up (runtime.actors.operators): %w", actorrequests.ErrRefused)
		}
		return actorrequests.StreamResult(func(w io.Writer) error { return r.rescueActor(ctx, owner, w) }), nil
	case actorrequests.OpMove, actorrequests.OpReturn:
		return nil, fmt.Errorf("a Legion actor holds no session to move into or out of an actor: %w", actorrequests.ErrRefused)
	}
	return nil, fmt.Errorf("unknown owner operation %q: %w", op, actorrequests.ErrBadRequest)
}

// suspendAtRequest suspends the owner's actor at an operator's request. The caller holds the actor's
// key lock. It refuses while SuspendHold names a hold of an issue actor: an actor does not suspend
// while an agent in it waits for its own job. The controller runs no task launch, so no wait of its
// own job counts for it. It finishes a transition the record holds, records the suspend, and sends
// SuspendActor until Agent Substrate answers.
func (r *Runtime) suspendAtRequest(ctx context.Context, owner Owner) (Outcome, error) {
	if owner.Kind == OwnerIssue {
		if hold := r.SuspendHold(owner.Key); hold != "" {
			return Outcome{}, fmt.Errorf("actor %s of %s does not suspend: %s: %w", owner.Name, owner.Key, hold, actorrequests.ErrRefused)
		}
	}
	records, err := r.sleepRecords()
	if err != nil {
		return Outcome{}, err
	}
	owner, sleep, err := r.settle(ctx, records, owner)
	if err != nil {
		return Outcome{}, err
	}
	suspended := Outcome{Actor: owner.Name, UID: owner.UID, State: substrate.StateSuspended.String()}
	if sleep.Suspended {
		return suspended, nil
	}
	begun := Sleep{Suspended: true, Transition: transitionID("suspend"), Phase: SleepSuspending}
	recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, begun)
	if err != nil {
		return Outcome{}, fmt.Errorf("record the suspend of actor %s: %w", owner.Name, err)
	}
	if _, _, err := r.suspend(ctx, records, recorded, begun); err != nil {
		return Outcome{}, err
	}
	r.log.Info("actor runtime: suspended an actor at an operator's request", "key", owner.Key, "actor", owner.Name, "uid", owner.UID)
	return suspended, nil
}

// rescueActor copies the work of owner's actor out while it holds the actor's key lock, so no
// spawn resumes the actor during the copy. It copies only an actor that its record holds suspended,
// whose worker Agent Substrate stopped, and asks the claim writer for the read-only claim of the
// work volume that the record holds from Agent Substrate's last lifecycle answer: the owner reads
// no actor. The rescue pod runs on a worker node of the class of the last worker pool that the
// record holds, whose nodes attach the volume; a record with no pool, or a pool of no class with a
// rescue placement, is refused. Before the rescue pod is made, the record takes the rescue with the
// pod's name; the record holds the actor suspended again only once the pod's removal is confirmed,
// and until then no spawn or resume resumes the actor. A create of the pod that got no answer may
// still commit, so its removal is confirmed only by a read taken once no create can commit
// (rescueCreateSettled), which the removal waits for.
func (r *Runtime) rescueActor(ctx context.Context, owner Owner, w io.Writer) error {
	defer r.lock(owner.Key)()
	current, err := r.ownedActor(ctx, owner.Atespace, owner.UID)
	if err != nil {
		return fmt.Errorf("%w: %w", actorrequests.ErrRefused, err)
	}
	records, err := r.sleepRecords()
	if err != nil {
		return err
	}
	current, sleep, err := r.settle(ctx, records, current)
	if err != nil {
		return err
	}
	if !sleep.Suspended {
		return fmt.Errorf("the record of actor %s holds it RUNNING: a rescue copies only a suspended actor, whose worker has stopped: %w", current.Name, actorrequests.ErrRefused)
	}
	if len(current.Volumes) != 1 {
		return fmt.Errorf("the record of actor %s holds %d work volumes from Agent Substrate's last lifecycle answer, want one: %w",
			current.Name, len(current.Volumes), actorrequests.ErrRefused)
	}
	if current.WorkerPool == "" {
		return fmt.Errorf("the record of actor %s holds no worker pool from Agent Substrate's lifecycle answers, so no rescue pod can be placed: %w",
			current.Name, actorrequests.ErrRefused)
	}
	class, placement, err := r.rescue.Placements.For(current.WorkerPool)
	if err != nil {
		return fmt.Errorf("actor %s: %w: %w", current.Name, err, actorrequests.ErrRefused)
	}
	issued, err := r.rescue.Claims.Issue(ctx, actorrequests.ClaimRequest{
		ActorUID: current.UID, Atespace: current.Atespace, ActorName: current.Name, ExternalVolume: current.Volumes[0], Purpose: actorrequests.ClaimRescue,
	})
	if err != nil {
		return fmt.Errorf("the claim of actor %s's work volume: %w", current.Name, err)
	}
	if err := actorrequests.CheckIssued(issued, current.UID); err != nil {
		return err
	}
	pod := "rescue-" + strings.ToLower(rand.Text())
	rescuing := Sleep{Suspended: true, Transition: rescueTransition(pod), Phase: SleepRescuing, Deadline: sleep.Deadline}
	// start is no later than the time the record takes the rescue (Sleep.Since), so a daemon after a restart, which
	// counts from that, waits no less than this one.
	start := r.now()
	reserved, err := records.RecordSleep(ctx, current.UID, current.Revision, rescuing)
	if err != nil {
		return fmt.Errorf("record the rescue pod %s of actor %s: %w", pod, current.Name, err)
	}
	copied := &countingWriter{w: w}
	copyErr := r.rescue.Copy(ctx, issued, pod, placement, start.Add(r.rescueCreateTimeout()), copied)
	settled := time.Time{}
	if errors.Is(copyErr, actorrequests.ErrRescuePodMayRemain) {
		settled = r.rescueCreateSettled(start)
	}
	r.rescueCreates.Store(rescuing.Transition, settled)
	removing, cancel := context.WithDeadline(context.WithoutCancel(ctx), later(r.now(), settled).Add(rescueRemoveBound))
	defer cancel()
	if _, _, err := r.endRescue(removing, records, reserved, rescuing); err != nil {
		copyErr = errors.Join(copyErr, err)
	}
	if copyErr != nil {
		return fmt.Errorf("copy actor %s's work out: %w", current.Name, copyErr)
	}
	if copied.n == 0 {
		return fmt.Errorf("the copy of actor %s's work wrote no archive", current.Name)
	}
	r.log.Info("actor runtime: copied an actor's work out at an operator's rescue", "key", current.Key, "actor", current.Name, "uid", current.UID,
		"worker_class", class, "bytes", copied.n)
	return nil
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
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
