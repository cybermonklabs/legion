package actors

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// WorkerLoss is what a worker cluster event says of a worker that went away: the worker pod of
// PodUID ended or was deleted, or the node of NodeUID, named Node, was deleted. Finished is when the
// kubelet reported the last container of that pod finished, when the event's pod object shows each
// of its containers terminated; the owner records it as progress of the kubelet's proof, since the
// pod object can be gone by the time the owner reads it.
type WorkerLoss struct {
	PodUID   string
	Node     string
	NodeUID  string
	Finished time.Time
}

func (loss WorkerLoss) names(worker Worker) bool {
	return loss.PodUID != "" && worker.PodUID == loss.PodUID || loss.NodeUID != "" && worker.NodeUID == loss.NodeUID
}

// ErrCrashHeld: a crash event came while the owner's record holds a transition that is not a
// recovery, so the owner cannot yet tell whether the event is of the activation that the
// transition starts. The route of actor events gives the event again later.
var ErrCrashHeld = errors.New("the actor's record holds a transition that is not finished, so the crash event waits for it")

const (
	recoveryRetryFirst   = 5 * time.Second
	recoveryRetryLongest = 5 * time.Minute
	recoveryWorkers      = 16
	heldLossTries        = 12
)

type recoveries struct {
	mu      sync.Mutex
	running map[string]bool
	again   map[string]bool
	tries   map[string]int
	timers  map[string]*time.Timer
	slots   chan struct{}
	busy    int
	closed  bool
}

func newRecoveries() *recoveries {
	return &recoveries{
		running: map[string]bool{}, again: map[string]bool{}, tries: map[string]int{}, timers: map[string]*time.Timer{},
		slots: make(chan struct{}, recoveryWorkers),
	}
}

func (q *recoveries) idle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.busy == 0
}

func (q *recoveries) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	for uid, timer := range q.timers {
		timer.Stop()
		delete(q.timers, uid)
	}
}

func (r *Runtime) retryWait(tries int) time.Duration {
	return min(r.recoveryRetry<<min(tries, 6), recoveryRetryLongest)
}

// ActorCrashed takes Agent Substrate's ate.actor.crashed event of the actor uid, which Agent
// Substrate wrote at at: the owner records the actor's recovery and returns, and the recovery goes
// on apart from the caller (pursue). The event names no activation, so the owner places it by
// Agent Substrate's own clock: an event from before the recorded worker's Started, which is the
// time of the write that set the recorded activation running, is of an earlier activation and
// starts none, and so does an event with no time, or one for an actor recorded asleep. An event
// that comes while the record holds another transition gives ErrCrashHeld, so it comes again once
// that transition ends and the record names the activation it started.
func (r *Runtime) ActorCrashed(ctx context.Context, uid, reason string, at time.Time) error {
	if at.IsZero() {
		r.log.Warn("actor runtime: a crash event names no time, so no activation can be placed by it; it starts no recovery", "uid", uid, "reason", reason)
		return nil
	}
	owner, ok, err := r.owners.ByUID(ctx, uid)
	if err != nil || !ok || owner.Deleting() {
		return err
	}
	defer r.lock(owner.Key)()
	records, ok := r.recoveryRecords()
	if !ok {
		return r.recoverLocked(ctx, owner, CauseCrashed)
	}
	owner, sleep, rec, err := records.Recovery(ctx, uid)
	if err != nil {
		return fmt.Errorf("read the record of the crashed actor %s: %w", owner.Name, err)
	}
	switch {
	case asleep(sleep) || at.Before(rec.Worker.Started):
		r.log.Info("actor runtime: a crash event names an actor that sleeps, or an earlier activation of it; it starts no recovery",
			"actor", owner.Name, "uid", uid, "crashed", at, "started", rec.Worker.Started, "suspended", sleep.Suspended)
		return nil
	case sleep.Phase == PhaseReverting || sleep.Phase == PhaseUpdating:
		r.log.Info("actor runtime: a crash event names an actor whose old worker is confirmed stopped; its recovery goes on",
			"actor", owner.Name, "uid", uid, "crashed", at, "phase", sleep.Phase)
		r.pursue(uid)
		return nil
	case sleep.Transition != "" && sleep.Phase != PhaseConfirming:
		return fmt.Errorf("crash event of actor %s at %s, in phase %q: %w", owner.Name, at.UTC().Format(time.RFC3339Nano), sleep.Phase, ErrCrashHeld)
	}
	r.log.Warn("actor runtime: Agent Substrate reports an actor crashed", "actor", owner.Name, "uid", uid, "reason", reason, "crashed", at,
		"activation", rec.Worker.Activation)
	return r.recordLoss(ctx, records, owner, sleep, rec, CauseCrashed)
}

// WorkerGone takes a worker cluster event that a worker pod ended or was deleted, or that a node
// was deleted, and returns once each actor whose recorded worker it names, by pod UID or by node
// UID, has its own step started: that step records the recovery of an actor that is not asleep,
// or the event's proof of the pod's end when its recovery waits for that, and goes on apart from
// the other actors. A node of the same name with another UID is another node.
func (r *Runtime) WorkerGone(ctx context.Context, loss WorkerLoss) error {
	records, ok := r.recoveryRecords()
	if !ok || loss.PodUID == "" && loss.NodeUID == "" {
		return nil
	}
	owners, err := r.owners.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, listed := range owners {
		if listed.UID == "" || listed.Deleting() {
			continue
		}
		_, sleep, rec, err := records.Recovery(ctx, listed.UID)
		switch {
		case err != nil:
			errs = append(errs, err)
		case !asleep(sleep) && loss.names(rec.Worker):
			go r.takeWorkerLoss(listed, loss, 0)
		}
	}
	return errors.Join(errs...)
}

// SweepWorkers takes, at the daemon's start and once the worker cluster's caches hold its worker
// pods and nodes, the losses of workers that went while no daemon watched them. look answers, from
// those caches, whether a recorded worker's pod is gone or ended, or its node is gone, with the
// loss; it never reads the actor. Each live record of an actor that is not asleep, whose recorded
// worker look finds gone, takes the loss as WorkerGone's event does, and each record left in a
// phase of a recovery goes on with it.
func (r *Runtime) SweepWorkers(ctx context.Context, look func(Worker) (WorkerLoss, bool)) error {
	records, ok := r.recoveryRecords()
	if !ok {
		return nil
	}
	owners, err := r.owners.List(ctx)
	if err != nil {
		return fmt.Errorf("read the owner records: %w", err)
	}
	var errs []error
	for _, listed := range owners {
		if listed.UID == "" || listed.Deleting() {
			continue
		}
		_, sleep, rec, err := records.Recovery(ctx, listed.UID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		switch sleep.Phase {
		case PhaseDrainSuspending, PhaseDrainResuming, PhaseConfirming, PhaseReverting, PhaseUpdating, PhaseColdResuming:
			r.pursue(listed.UID)
			continue
		}
		if asleep(sleep) || rec.Worker.Activation == "" {
			continue
		}
		if loss, gone := look(rec.Worker); gone {
			r.log.Warn("actor runtime: the recorded worker of an actor went while no daemon watched it", "actor", listed.Name, "uid", listed.UID,
				"pod", rec.Worker.Pod, "podUID", loss.PodUID, "node", rec.Worker.Node, "nodeUID", loss.NodeUID)
			go r.takeWorkerLoss(listed, loss, 0)
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) takeWorkerLoss(listed Owner, loss WorkerLoss, tries int) {
	ctx, cancel := context.WithTimeout(context.Background(), r.provisionBound)
	defer cancel()
	records, ok := r.recoveryRecords()
	if !ok {
		return
	}
	defer r.lock(listed.Key)()
	owner, sleep, rec, err := records.Recovery(ctx, listed.UID)
	switch {
	case errors.Is(err, ErrNoOwner):
		return
	case err != nil:
		r.log.Warn("actor runtime: the record of an actor whose worker went could not be read; it is read again", "actor", listed.Name, "error", err)
		r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
		return
	case owner.Deleting() || asleep(sleep) || !loss.names(rec.Worker):
		return
	case suspendPhase(sleep.Phase):
		if _, _, err := r.settle(ctx, records, owner); err != nil {
			r.log.Info("actor runtime: the worker of an actor went during a suspend or a resume that is not finished; the loss is taken again once it is",
				"actor", owner.Name, "phase", sleep.Phase, "tries", tries, "error", err)
			if tries < heldLossTries {
				r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
			}
			return
		}
		owner, sleep, rec, err = records.Recovery(ctx, listed.UID)
		switch {
		case err != nil:
			r.log.Warn("actor runtime: the record of an actor whose worker went could not be read; it is read again", "actor", listed.Name, "error", err)
			r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
			return
		case owner.Deleting() || asleep(sleep) || !loss.names(rec.Worker):
			return
		}
	}
	if loss.PodUID != "" && loss.PodUID == rec.Worker.PodUID && !loss.Finished.IsZero() && !loss.Finished.Equal(rec.Worker.Finished) {
		rec.Worker.Finished = loss.Finished
		if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
			r.log.Warn("actor runtime: the end of an actor's worker pod could not be recorded; it is written again", "actor", owner.Name, "error", err)
			r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
			return
		}
	}
	switch {
	case sleep.Phase == PhaseConfirming && causeOf(sleep.Transition) == CauseLinkClosed:
		if err := r.recordLoss(ctx, records, owner, sleep, rec, CauseWorkerGone); err != nil {
			r.log.Warn("actor runtime: the loss of the worker of an actor in recovery could not be recorded; it is written again", "actor", owner.Name, "error", err)
			r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
		}
	case sleep.Phase == PhaseConfirming || sleep.Phase == PhaseReverting || sleep.Phase == PhaseUpdating || sleep.Phase == PhaseColdResuming:
		r.pursue(owner.UID)
	case sleep.Transition != "":
		r.log.Info("actor runtime: the worker of an actor went while its record holds another transition; the loss is taken again once it ends",
			"actor", owner.Name, "phase", sleep.Phase, "tries", tries)
		if tries < heldLossTries {
			r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
		}
	default:
		if err := r.recordLoss(ctx, records, owner, sleep, rec, CauseWorkerGone); err != nil {
			r.log.Warn("actor runtime: the recovery of an actor whose worker went could not be recorded; it is written again", "actor", owner.Name, "error", err)
			r.later(tries, func() { r.takeWorkerLoss(listed, loss, tries+1) })
		}
	}
}

func suspendPhase(phase string) bool {
	switch phase {
	case SleepClosing, SleepSuspending, SleepResuming, SleepRescuing, SleepOpening:
		return true
	}
	return false
}

func (r *Runtime) later(tries int, f func()) {
	q := r.recoveries
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	time.AfterFunc(r.retryWait(tries), f)
}

func (r *Runtime) recordLoss(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery, cause RestartCause) error {
	switch {
	case sleep.Phase != PhaseConfirming:
		sleep = Sleep{Suspended: sleep.Suspended, Transition: newTransition("recover", cause, owner.UID, r.now()), Phase: PhaseConfirming, Deadline: sleep.Deadline,
			Opens: sleep.Opens, ResumeOwed: sleep.ResumeOwed}
		if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
			return err
		}
	case causeOf(sleep.Transition) == CauseLinkClosed && cause != CauseLinkClosed:
		r.log.Warn("actor runtime: an actor recovering after its PID 1 link closed crashed or lost its worker; the recovery takes that cause",
			"actor", owner.Name, "uid", owner.UID, "transition", sleep.Transition, "cause", cause)
		sleep.Transition = newTransition("recover", cause, owner.UID, r.now())
		if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
			return err
		}
	}
	r.pursue(owner.UID)
	return nil
}

func (r *Runtime) recoverLocked(ctx context.Context, owner Owner, cause RestartCause) error {
	records, ok := r.recoveryRecords()
	if !ok {
		r.alert(ctx, "actor-recovery-unrecorded", owner.Key, "actor-recovery-unrecorded/"+owner.UID,
			fmt.Sprintf("Actor %s needs recovery (%s), and the owner store records none: it stays stopped.", owner.Name, cause))
		return fmt.Errorf("recover actor %s: the owner store records no recovery", owner.Name)
	}
	owner, sleep, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		return fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
	}
	return r.recordLoss(ctx, records, owner, sleep, rec, cause)
}

func (r *Runtime) pursue(uid string) {
	q := r.recoveries
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return
	}
	if timer := q.timers[uid]; timer != nil {
		timer.Stop()
		delete(q.timers, uid)
	}
	if q.running[uid] {
		q.again[uid] = true
		q.mu.Unlock()
		return
	}
	q.running[uid] = true
	q.busy++
	q.mu.Unlock()
	go func() {
		for {
			q.slots <- struct{}{}
			pending := r.pursueOnce(uid)
			<-q.slots
			q.mu.Lock()
			if q.again[uid] && !q.closed {
				delete(q.again, uid)
				q.mu.Unlock()
				continue
			}
			delete(q.running, uid)
			q.busy--
			switch {
			case q.closed:
			case pending:
				wait := r.retryWait(q.tries[uid])
				q.tries[uid]++
				q.timers[uid] = time.AfterFunc(wait, func() { r.pursue(uid) })
			default:
				delete(q.tries, uid)
			}
			q.mu.Unlock()
			return
		}
	}()
}

func (r *Runtime) pursueOnce(uid string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), r.provisionBound)
	defer cancel()
	records, ok := r.recoveryRecords()
	if !ok {
		return false
	}
	owner, found, err := r.owners.ByUID(ctx, uid)
	switch {
	case err != nil:
		r.log.Warn("actor runtime: the record of an actor in recovery could not be read; it is read again", "uid", uid, "error", err)
		return true
	case !found || owner.Deleting():
		return false
	}
	defer r.lock(owner.Key)()
	owner, sleep, _, err := records.Recovery(ctx, uid)
	switch {
	case errors.Is(err, ErrNoOwner):
		return false
	case err != nil:
		r.log.Warn("actor runtime: the record of an actor in recovery could not be read; it is read again", "actor", owner.Name, "error", err)
		return true
	case !ownPhase(sleep.Phase):
		return false
	}
	if _, _, err = r.settle(ctx, records, owner); err != nil {
		if !errors.Is(err, ErrStopUnconfirmed) {
			r.log.Warn("actor runtime: a step of an actor's recovery failed; it is tried again", "actor", owner.Name, "phase", sleep.Phase, "error", err)
		}
		return true
	}
	return false
}
