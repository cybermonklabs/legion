package actors

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The phases of the owner's own transitions that the owner record holds beside a quiet suspend's
// (SleepClosing, SleepSuspending). Each is recorded before its call starts, and a boot, or the next
// wake or start of the actor, goes on from the recorded phase: it sends the recorded call again.
const (
	// PhaseDrainSuspending: PID 1 told the owner of a drain, and the owner calls SuspendActor.
	PhaseDrainSuspending = "drain-suspending"
	// PhaseConfirming: a crash event came, and the owner waits for the confirmation that the
	// recorded worker stopped. The actor stays stopped while this phase stands.
	PhaseConfirming = "recover-confirming"
	// PhaseReverting: the owner calls RevertActor to start the actor cold.
	PhaseReverting = "cold-reverting"
	// PhaseUpdating: the owner calls UpdateActor to point the reverted actor at the other template.
	PhaseUpdating = "cold-updating"
	// PhaseColdResuming: the owner calls ResumeActor on the actor it pointed at the other template.
	PhaseColdResuming = "cold-resuming"
	// PhaseMoving: the owner calls UpdateActor to move a suspended actor to a released template.
	PhaseMoving = "move-updating"
)

// RestartCause is why the owner restarted an actor, or one of its agents: the cause each restart
// record holds, as the INFRA-9380 spec's Recovery asks ("The owner records each restart with its
// cause").
type RestartCause string

const (
	CauseCrashed         RestartCause = "crashed"
	CauseLinkClosed      RestartCause = "launcher-link-closed"
	CauseWorkerGone      RestartCause = "worker-gone"
	CauseFailedResume    RestartCause = "failed-resume"
	CauseUnconfirmedSave RestartCause = "unconfirmed-save"
	CauseRelease         RestartCause = "release"
	CauseAgentExited     RestartCause = "agent-exited"
)

const maxRestarts = 200

// FailedStartsAlertAfter is how long an agent's starts in a running actor fail before the owner
// alerts; the daemon starts the agent again with backoff for at least that long.
const FailedStartsAlertAfter = 15 * time.Minute

// Worker is the worker that the owner let the actor's activation run on, as it recorded it from the
// ResumeActor answer: the activation, the template it ran under, its placement, the node's UID and
// Compute Engine instance, which StopProof.Locate completes, and Started, the answer's Updated:
// Agent Substrate's own time of the write that set the activation running. Finished is when the
// kubelet reported the last container of the recorded pod finished, as a worker cluster event
// showed it. After a crash the owner confirms that this exact worker stopped. It never takes a
// worker from a later read: after a node loss Agent Substrate releases the assignment while the old
// execution may still run. A crash event that Agent Substrate wrote before Started is of an earlier
// activation, and starts no recovery. DrainBy is, once the worker drains, when its drain ends: the
// worker kills each actor left on it then, so the owner's suspend of the actor ends by that time.
type Worker struct {
	Activation string `json:"activation,omitempty"`
	Template   string `json:"template,omitempty"`
	substrate.Placement
	NodeUID    string    `json:"nodeUid,omitempty"`
	Project    string    `json:"project,omitempty"`
	Zone       string    `json:"zone,omitempty"`
	Instance   string    `json:"instance,omitempty"`
	InstanceID uint64    `json:"instanceId,omitempty"`
	Started    time.Time `json:"started,omitzero"`
	Finished   time.Time `json:"finished,omitzero"`
	DrainBy    time.Time `json:"drainBy,omitzero"`
}

// Restart is one restart that the owner recorded: of the actor (Role empty), warm or cold, or of
// one agent of a running actor (Role set). Failed says that the agent's start failed.
type Restart struct {
	Cause      RestartCause `json:"cause"`
	Cold       bool         `json:"cold,omitempty"`
	Role       string       `json:"role,omitempty"`
	Generation uint64       `json:"generation,omitempty"`
	Failed     bool         `json:"failed,omitempty"`
	Transition string       `json:"transition,omitempty"`
	At         time.Time    `json:"at"`
}

// Recovery is what the owner record holds beside its transition for the actor's recovery and its
// moves. Template is the template the record names. Saved is true only while the latest suspend
// returned success with the actor in SUSPENDED and no resume followed: only then may the owner
// resume the actor's snapshot warm. Version is the actor's metadata version from the latest answer
// to a lifecycle call, which UpdateActor takes as its precondition, since the owner reads no
// actor. Worker is the worker of the latest activation, and Restarts the restart records.
type Recovery struct {
	Template string
	Saved    bool
	Version  string
	Worker   Worker
	Restarts []Restart
}

// RecoveryRecords is the part of the owner store that records the owner's recovery, drains and
// moves in the same record as a quiet suspend. Recovery reads the live record of the actor uid
// with its transition and what it holds for recovery. RecordRecovery writes both at the record's
// revision (ErrOwnerChanged for another), as RecordSleep writes the transition, and returns the
// record it wrote. The daemon's store has it; a runtime whose store lacks it resumes an actor only
// where the record shows that it never ran or that its latest save is confirmed.
type RecoveryRecords interface {
	SleepRecords
	Recovery(ctx context.Context, uid string) (Owner, Sleep, Recovery, error)
	RecordRecovery(ctx context.Context, uid string, revision int64, sleep Sleep, recovery Recovery) (Owner, error)
}

// StopSource names what confirmed that an actor's recorded worker stopped.
type StopSource string

const (
	// StopSuspended: the latest suspend of the actor returned success with the actor in
	// SUSPENDED, and no resume followed, so no activation of it runs.
	StopSuspended StopSource = "suspend-completed"
	// StopKubelet: the kubelet of the recorded node reported each container of the recorded
	// worker pod terminated, and the node was Ready after that.
	StopKubelet StopSource = "kubelet-terminated"
	// StopCompute: Compute Engine reports the recorded instance stopped or deleted.
	StopCompute StopSource = "compute-instance-stopped-or-deleted"
	// StopWorkerRestarted: Agent Substrate reports that the Worker of the recorded worker pod, with
	// the same pod UID, registered a later epoch than the one the activation ran under
	// (WorkerStatus.registered_epoch), so the worker process that hosted the activation exited and
	// lost its sandboxes.
	StopWorkerRestarted StopSource = "worker-process-restarted"
	// StopChildrenEnded: PID 1 of the recorded activation answered on the actor's link that it
	// ended every other process of its PID namespace and exits (launcher_children_ended), which a
	// crash in a live worker, such as a failed atelet call or a probe that timed out, leaves running.
	StopChildrenEnded StopSource = "pid1-children-ended"
)

const childrenEndWait = 30 * time.Second

// StopProof reads what can confirm that a recorded worker stopped: the worker pod and its node on
// the worker cluster, and the node's Compute Engine instance. It never reads the actor. Locate
// completes a worker from a ResumeActor answer with its node's UID and instance, before the owner
// lets the activation run. Stopped names the source that confirms that the worker stopped, or is
// empty: a CRASHED actor, a missing pod object, a refused read and a timeout confirm nothing.
// DrainEnds reads, from the deletion of the recorded worker pod, when the drain of a worker that
// goes ends; it is zero when the pod shows no deletion.
type StopProof interface {
	Locate(ctx context.Context, activation string, placement substrate.Placement) (Worker, error)
	Stopped(ctx context.Context, worker Worker) (StopSource, error)
	DrainEnds(ctx context.Context, worker Worker) (time.Time, error)
}

// ErrStopUnconfirmed: the owner could not confirm that the actor's recorded worker stopped, so the
// actor stays stopped, with an alert, and the owner reads the worker's stop again with backoff.
var ErrStopUnconfirmed = errors.New("the owner cannot confirm that the actor's old worker stopped, so the actor stays stopped")

// ErrNoColdTemplate: a cold start needs the twin template, which the runtime.actors block names
// none of.
var ErrNoColdTemplate = errors.New("the runtime.actors block names no cold template for the actor, so it cannot start cold")

func (r *Runtime) recoveryRecords() (RecoveryRecords, bool) {
	records, ok := r.owners.(RecoveryRecords)
	return records, ok
}

func (r *Runtime) templates(kind OwnerKind) (current, twin string) {
	if kind == OwnerController {
		return r.actors.ControllerTemplate, r.actors.ControllerColdTemplate
	}
	return r.actors.IssueTemplate, r.actors.IssueColdTemplate
}

func (r *Runtime) released(kind OwnerKind, template string) bool {
	current, twin := r.templates(kind)
	return template != current && (twin == "" || template != twin)
}

func (r *Runtime) coldTarget(kind OwnerKind, template string) string {
	current, twin := r.templates(kind)
	switch {
	case r.released(kind, template):
		return current
	case twin == "":
		return ""
	case template == twin:
		return current
	}
	return twin
}

func plainResumeIsSafe(rec Recovery) bool {
	return rec.Saved || rec.Worker.Activation == "" || rec.Worker.Template != rec.Template
}

func newTransition(kind string, cause RestartCause, uid string, now time.Time) string {
	return kind + "/" + string(cause) + "/" + uid + "/" + strconv.FormatInt(now.UnixNano(), 36)
}

func causeOf(transition string) RestartCause {
	parts := strings.SplitN(transition, "/", 3)
	if len(parts) < 2 {
		return CauseCrashed
	}
	return RestartCause(parts[1])
}

func (rec Recovery) restarted(restart Restart) Recovery {
	rec.Restarts = append(append([]Restart(nil), rec.Restarts...), restart)
	if over := len(rec.Restarts) - maxRestarts; over > 0 {
		rec.Restarts = rec.Restarts[over:]
	}
	return rec
}

func (r *Runtime) writeRecovery(ctx context.Context, records RecoveryRecords, owner *Owner, sleep Sleep, rec Recovery) error {
	written, err := records.RecordRecovery(ctx, owner.UID, owner.Revision, sleep, rec)
	if err != nil {
		return fmt.Errorf("record the %q phase of actor %s: %w", sleep.Phase, owner.Name, err)
	}
	*owner = written
	r.keep(written)
	return nil
}

func (r *Runtime) resend(ctx context.Context, call string, owner Owner, do func(context.Context) (substrate.Actor, error)) (substrate.Actor, error) {
	return r.resendCall(ctx, call, owner, true, do)
}

func (r *Runtime) resendCall(ctx context.Context, call string, owner Owner, retryAborted bool, do func(context.Context) (substrate.Actor, error)) (substrate.Actor, error) {
	for failures := 0; ; failures++ {
		actor, err := do(ctx)
		if err == nil {
			return actor, nil
		}
		if substrate.Answered(err) && !(retryAborted && status.Code(err) == codes.Aborted) {
			return substrate.Actor{}, fmt.Errorf("%s of actor %s was refused: %w", call, owner.Name, err)
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Warn("actor runtime: a lifecycle call got no response; the same call goes again", "call", call, "actor", owner.Name, "in", wait, "error", err)
		select {
		case <-ctx.Done():
			return substrate.Actor{}, fmt.Errorf("%s of actor %s got no response before its caller ended: %w", call, owner.Name, errors.Join(ctx.Err(), err))
		case <-time.After(wait):
		}
	}
}

func refOf(owner Owner) substrate.Ref {
	return substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
}

func (r *Runtime) workerOf(ctx context.Context, owner Owner, actor substrate.Actor) Worker {
	worker := Worker{Activation: actor.ActivationUID, Template: actor.Template, Placement: actor.Placement, Started: actor.Updated}
	if r.stopProof == nil || actor.Placement.PodUID == "" {
		return worker
	}
	located, err := r.stopProof.Locate(ctx, actor.ActivationUID, actor.Placement)
	if err != nil {
		r.log.Warn("actor runtime: the worker of an actor's activation could not be located; a crash of it cannot be confirmed by its node",
			"actor", owner.Name, "activation", actor.ActivationUID, "pod", actor.Placement.Pod, "node", actor.Placement.Node, "error", err)
		return worker
	}
	located.Activation, located.Template, located.Placement, located.Started = actor.ActivationUID, actor.Template, actor.Placement, worker.Started
	return located
}

func (r *Runtime) bringUp(ctx context.Context, owner Owner) (substrate.Actor, error) {
	records, ok := r.recoveryRecords()
	if !ok {
		return r.substrate.ResumeActor(ctx, refOf(owner))
	}
	owner, sleep, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		return substrate.Actor{}, fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
	}
	switch sleep.Phase {
	case PhaseConfirming:
		actor, err := r.confirm(ctx, records, owner, sleep, rec)
		if err != nil || actor.UID != "" {
			return actor, err
		}
		if owner, sleep, rec, err = records.Recovery(ctx, owner.UID); err != nil {
			return substrate.Actor{}, fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
		}
	case PhaseDrainSuspending:
		if owner, rec, err = r.finishDrain(records, owner, sleep, rec); err != nil {
			return substrate.Actor{}, err
		}
		sleep = Sleep{Suspended: true}
	case PhaseReverting, PhaseUpdating, PhaseColdResuming:
		return r.coldStart(ctx, records, owner, sleep, rec, causeOf(sleep.Transition))
	case PhaseMoving:
		if owner, rec, err = r.move(ctx, records, owner, sleep, rec); err != nil {
			return substrate.Actor{}, err
		}
	}
	if sleep.Suspended && !plainResumeIsSafe(rec) {
		cause := CauseUnconfirmedSave
		return r.coldStart(ctx, records, owner, Sleep{Transition: newTransition("cold", cause, owner.UID, r.now())}, rec, cause)
	}
	return r.resume(ctx, records, owner, rec)
}

func (r *Runtime) resume(ctx context.Context, records RecoveryRecords, owner Owner, rec Recovery) (substrate.Actor, error) {
	actor, err := r.substrate.ResumeActor(ctx, refOf(owner))
	if err != nil {
		if status.Code(err) == codes.FailedPrecondition && rec.Worker.Activation != "" {
			if recoverErr := r.recoverLocked(ctx, owner, CauseFailedResume); recoverErr != nil {
				err = errors.Join(err, recoverErr)
			}
		}
		return substrate.Actor{}, fmt.Errorf("resume actor %s: %w", owner.Name, err)
	}
	if actor.ActivationUID == rec.Worker.Activation && !rec.Saved {
		return actor, nil
	}
	rec.Saved, rec.Version, rec.Worker = false, actor.Version, r.workerOf(ctx, owner, actor)
	if err := r.writeRecovery(ctx, records, &owner, Sleep{}, rec); err != nil {
		return actor, err
	}
	return actor, nil
}

func (r *Runtime) coldStart(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery, cause RestartCause) (substrate.Actor, error) {
	transition := sleep.Transition
	if transition == "" {
		transition = newTransition("cold", cause, owner.UID, r.now())
	}
	ref := refOf(owner)
	phase := sleep.Phase
	if phase == "" || phase == PhaseConfirming {
		phase = PhaseReverting
	}
	if phase == PhaseReverting {
		if r.coldTarget(owner.Kind, rec.Template) == "" {
			r.alert(ctx, "actor-no-cold-template", owner.Key, "actor-no-cold-template/"+transition,
				fmt.Sprintf("Actor %s must start cold (%s), and the runtime.actors block names no cold template for it: it stays stopped.", owner.Name, cause))
			return substrate.Actor{}, fmt.Errorf("start actor %s cold: %w", owner.Name, ErrNoColdTemplate)
		}
		if err := r.writeRecovery(ctx, records, &owner, Sleep{Transition: transition, Phase: PhaseReverting}, rec); err != nil {
			return substrate.Actor{}, err
		}
		reverted, err := r.resend(ctx, "RevertActor", owner, func(ctx context.Context) (substrate.Actor, error) { return r.substrate.RevertActor(ctx, ref) })
		if err != nil {
			return substrate.Actor{}, err
		}
		rec.Version = reverted.Version
		phase = PhaseUpdating
		if err := r.writeRecovery(ctx, records, &owner, Sleep{Transition: transition, Phase: phase}, rec); err != nil {
			return substrate.Actor{}, err
		}
	}
	if phase == PhaseUpdating {
		target := r.coldTarget(owner.Kind, rec.Template)
		updated, err := r.update(ctx, owner, rec.Version, target)
		if err != nil {
			return substrate.Actor{}, err
		}
		rec.Template, rec.Version = target, updated.Version
		phase = PhaseColdResuming
		if err := r.writeRecovery(ctx, records, &owner, Sleep{Transition: transition, Phase: phase}, rec); err != nil {
			return substrate.Actor{}, err
		}
	}
	actor, err := r.resend(ctx, "ResumeActor", owner, func(ctx context.Context) (substrate.Actor, error) { return r.substrate.ResumeActor(ctx, ref) })
	if err != nil {
		return substrate.Actor{}, err
	}
	rec.Saved, rec.Version, rec.Worker = false, actor.Version, r.workerOf(ctx, owner, actor)
	rec = rec.restarted(Restart{Cause: cause, Cold: true, Transition: transition, At: r.now()})
	if err := r.writeRecovery(ctx, records, &owner, Sleep{}, rec); err != nil {
		return actor, err
	}
	r.log.Warn("actor runtime: an actor started cold with its volume; each agent starts again from its saved conversation",
		"actor", owner.Name, "uid", owner.UID, "cause", cause, "template", rec.Template, "transition", transition)
	return actor, nil
}

func (r *Runtime) update(ctx context.Context, owner Owner, version, target string) (substrate.Actor, error) {
	ref := refOf(owner)
	updated, err := r.resendCall(ctx, "UpdateActor", owner, false, func(ctx context.Context) (substrate.Actor, error) {
		return r.substrate.UpdateActor(ctx, ref, version, target)
	})
	if err == nil {
		return updated, nil
	}
	reverted, revertErr := r.resend(ctx, "RevertActor", owner, func(ctx context.Context) (substrate.Actor, error) { return r.substrate.RevertActor(ctx, ref) })
	if revertErr != nil {
		return substrate.Actor{}, errors.Join(err, revertErr)
	}
	if reverted.Template == target {
		return reverted, nil
	}
	return r.resendCall(ctx, "UpdateActor", owner, false, func(ctx context.Context) (substrate.Actor, error) {
		return r.substrate.UpdateActor(ctx, ref, reverted.Version, target)
	})
}

func (r *Runtime) move(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery) (Owner, Recovery, error) {
	if !r.released(owner.Kind, rec.Template) {
		return owner, rec, nil
	}
	current, _ := r.templates(owner.Kind)
	transition := sleep.Transition
	if sleep.Phase != PhaseMoving || transition == "" {
		transition = newTransition("move", CauseRelease, owner.UID, r.now())
	}
	moving := Sleep{Suspended: sleep.Suspended, Transition: transition, Phase: PhaseMoving, Deadline: sleep.Deadline}
	if err := r.writeRecovery(ctx, records, &owner, moving, rec); err != nil {
		return owner, rec, err
	}
	updated, err := r.update(ctx, owner, rec.Version, current)
	if err != nil {
		return owner, rec, fmt.Errorf("move actor %s to the released template %s: %w", owner.Name, current, err)
	}
	rec.Template, rec.Version = current, updated.Version
	rec = rec.restarted(Restart{Cause: CauseRelease, Cold: true, Transition: transition, At: r.now()})
	if err := r.writeRecovery(ctx, records, &owner, Sleep{Suspended: sleep.Suspended, Deadline: sleep.Deadline}, rec); err != nil {
		return owner, rec, err
	}
	r.log.Info("actor runtime: a suspended actor moved to its released template; its next resume is cold",
		"actor", owner.Name, "uid", owner.UID, "template", current)
	return owner, rec, nil
}

// MoveReleased moves each suspended actor of the daemon's project whose record names a template
// that the runtime.actors block no longer names to the block's template, as the INFRA-9380 spec's
// Upgrades and releases asks. It reads the owner records and the configuration, and no actor. A
// running actor moves at its next suspend or cold start.
func (r *Runtime) MoveReleased(ctx context.Context) error {
	records, ok := r.recoveryRecords()
	if !ok {
		return nil
	}
	owners, err := r.owners.List(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, listed := range owners {
		if listed.UID == "" || listed.Deleting() || !r.released(listed.Kind, listed.Template) {
			continue
		}
		func() {
			defer r.lock(listed.Key)()
			owner, sleep, rec, err := records.Recovery(ctx, listed.UID)
			switch {
			case err != nil:
				errs = append(errs, err)
				return
			case !sleep.Suspended || sleep.Transition != "" && sleep.Phase != PhaseMoving:
				return
			}
			if _, _, err := r.move(ctx, records, owner, sleep, rec); err != nil {
				errs = append(errs, err)
			}
		}()
	}
	return errors.Join(errs...)
}

func asleep(sleep Sleep) bool {
	return sleep.Suspended && sleep.Transition == ""
}

func (r *Runtime) stopSource(ctx context.Context, owner Owner, rec Recovery) StopSource {
	if rec.Saved {
		return StopSuspended
	}
	if rec.Worker.Activation == "" {
		return ""
	}
	if r.stopProof != nil {
		source, err := r.stopProof.Stopped(ctx, rec.Worker)
		if err != nil {
			r.log.Warn("actor runtime: the stop of an actor's old worker could not be read; it confirms nothing",
				"actor", owner.Name, "pod", rec.Worker.Pod, "node", rec.Worker.Node, "instance", rec.Worker.Instance, "error", err)
		}
		if source != "" {
			return source
		}
	}
	return r.childrenEnded(ctx, owner, rec.Worker.Activation)
}

func (r *Runtime) childrenEnded(ctx context.Context, owner Owner, activation string) StopSource {
	link := r.links.Link(owner.UID, owner.UID)
	if link == nil {
		return ""
	}
	asking, cancel := context.WithTimeout(ctx, childrenEndWait)
	defer cancel()
	ended, err := link.EndChildren(asking, activation)
	switch {
	case err != nil:
		r.log.Warn("actor runtime: PID 1 on an actor's link did not answer the end of its activation's processes; it confirms nothing",
			"actor", owner.Name, "activation", activation, "error", err)
		return ""
	case !ended.Ended || ended.ActivationUID != activation:
		r.log.Info("actor runtime: PID 1 on an actor's link ended no process of the recorded activation; it confirms nothing",
			"actor", owner.Name, "activation", activation, "answered", ended.ActivationUID, "reason", ended.Error)
		return ""
	}
	return StopChildrenEnded
}

func (r *Runtime) confirm(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery) (substrate.Actor, error) {
	cause := causeOf(sleep.Transition)
	source := r.stopSource(ctx, owner, rec)
	if source == "" {
		r.alert(ctx, "actor-stop-unconfirmed", owner.Key, "actor-stop-unconfirmed/"+sleep.Transition,
			fmt.Sprintf("Actor %s needs recovery (%s), and the owner cannot confirm that its old worker (pod %s on node %s, instance %s) stopped: it stays stopped, and the owner reads the worker's stop again with backoff.",
				owner.Name, cause, rec.Worker.Pod, rec.Worker.Node, rec.Worker.Instance))
		return substrate.Actor{}, fmt.Errorf("recover actor %s: %w", owner.Name, ErrStopUnconfirmed)
	}
	r.log.Warn("actor runtime: the old worker of a crashed actor is confirmed stopped", "actor", owner.Name, "uid", owner.UID, "source", source, "cause", cause)
	if source == StopSuspended {
		reverted, err := r.resend(ctx, "RevertActor", owner, func(ctx context.Context) (substrate.Actor, error) { return r.substrate.RevertActor(ctx, refOf(owner)) })
		if err != nil {
			return substrate.Actor{}, err
		}
		rec.Version = reverted.Version
		rec = rec.restarted(Restart{Cause: cause, Transition: sleep.Transition, At: r.now()})
		return substrate.Actor{}, r.writeRecovery(ctx, records, &owner, Sleep{Suspended: true, Deadline: sleep.Deadline}, rec)
	}
	return r.coldStart(ctx, records, owner, Sleep{Transition: sleep.Transition}, rec, cause)
}

func (r *Runtime) helloInRecovery(owner Owner) {
	ctx, cancel := context.WithTimeout(context.Background(), launchBound)
	defer cancel()
	records, ok := r.recoveryRecords()
	if !ok {
		return
	}
	defer r.lock(owner.Key)()
	owner, sleep, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil || sleep.Phase != PhaseConfirming || rec.Saved {
		return
	}
	actor, err := r.substrate.ResumeActor(ctx, refOf(owner))
	if err != nil || actor.State != substrate.StateRunning {
		r.log.Warn("actor runtime: PID 1 of an actor in recovery said hello, and the owner's resume did not answer it running; the recovery stands",
			"actor", owner.Name, "state", actor.State, "error", err)
		return
	}
	if actor.ActivationUID != rec.Worker.Activation {
		rec.Version, rec.Worker = actor.Version, r.workerOf(ctx, owner, actor)
	}
	if err := r.writeRecovery(ctx, records, &owner, Sleep{}, rec); err != nil {
		r.log.Warn("actor runtime: the owner's resume answered an actor in recovery running, and the record of it failed", "actor", owner.Name, "error", err)
		return
	}
	r.log.Info("actor runtime: PID 1 of an actor in recovery said hello, and the owner's resume answered it running; the recovery ends",
		"actor", owner.Name, "transition", sleep.Transition, "activation", actor.ActivationUID)
}

func (r *Runtime) linkClosed(uid string) {
	time.AfterFunc(r.linkGrace, func() {
		if link := r.links.Link(uid, uid); link != nil && !link.Closed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), r.provisionBound)
		defer cancel()
		owner, ok, err := r.owners.ByUID(ctx, uid)
		if err != nil || !ok || owner.Deleting() {
			return
		}
		defer r.lock(owner.Key)()
		if link := r.links.Link(uid, uid); link != nil && !link.Closed() {
			return
		}
		records, ok := r.recoveryRecords()
		if !ok {
			return
		}
		_, sleep, rec, err := records.Recovery(ctx, uid)
		if err != nil || sleep.Suspended || sleep.Transition != "" || rec.Worker.Activation == "" {
			return
		}
		if err := r.recoverLocked(ctx, owner, CauseLinkClosed); err != nil && !errors.Is(err, ErrStopUnconfirmed) {
			r.log.Warn("actor runtime: the recovery after an actor's PID 1 link closed failed", "actor", owner.Name, "error", err)
		}
	})
}

func failingRun(restarts []Restart, role string) (time.Time, uint64, bool) {
	var since time.Time
	var generation uint64
	failing := false
	for _, restart := range restarts {
		switch {
		case restart.Role != role:
		case !restart.Failed:
			since, failing = time.Time{}, false
		default:
			if !failing {
				since, failing = restart.At, true
			}
			generation = restart.Generation
		}
	}
	return since, generation, failing
}

type failedStarts struct {
	since   time.Time
	alerted bool
	timer   *time.Timer
}

func (r *Runtime) watchFailedStarts(owner Owner, role string, restarts []Restart) {
	since, generation, failing := failingRun(restarts, role)
	key := owner.UID + "/" + role
	now := r.now()
	r.mu.Lock()
	watch := r.failedStarts[key]
	if watch != nil && (!failing || !watch.since.Equal(since)) {
		watch.timer.Stop()
		delete(r.failedStarts, key)
		watch = nil
	}
	if !failing {
		r.mu.Unlock()
		return
	}
	if watch == nil {
		watch = &failedStarts{since: since}
		r.failedStarts[key] = watch
	}
	due := !watch.alerted && now.Sub(since) >= FailedStartsAlertAfter
	watch.alerted = watch.alerted || due
	if watch.timer != nil {
		watch.timer.Stop()
	}
	if !watch.alerted {
		watch.timer = time.AfterFunc(since.Add(FailedStartsAlertAfter).Sub(now), func() { r.failedStartsDue(owner, role, since) })
	}
	r.mu.Unlock()
	if due {
		r.alertFailedStarts(owner, role, since, generation, now)
	}
}

func (r *Runtime) failedStartsDue(owner Owner, role string, since time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	records, ok := r.recoveryRecords()
	if !ok {
		return
	}
	current, _, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		r.log.Warn("actor runtime: the record of an agent whose starts fail could not be read; no alert is sent for it now", "actor", owner.Name, "role", role, "error", err)
		return
	}
	recorded, generation, failing := failingRun(rec.Restarts, role)
	if !failing || !recorded.Equal(since) {
		return
	}
	key := owner.UID + "/" + role
	r.mu.Lock()
	watch := r.failedStarts[key]
	due := watch != nil && watch.since.Equal(since) && !watch.alerted
	if due {
		watch.alerted = true
	}
	r.mu.Unlock()
	if due {
		r.alertFailedStarts(current, role, since, generation, r.now())
	}
}

func (r *Runtime) alertFailedStarts(owner Owner, role string, since time.Time, generation uint64, now time.Time) {
	r.alert(context.Background(), "actor-agent-failed-starts", owner.Key, "actor-agent-failed-starts/"+owner.UID+"/"+role+"/"+strconv.FormatInt(since.UnixNano(), 36),
		fmt.Sprintf("The starts of the %s agent of actor %s have failed for %s, since %s; the last was generation %d: the daemon keeps starting it with backoff.",
			role, owner.Name, now.Sub(since).Round(time.Second), since.UTC().Format(time.RFC3339), generation))
}

func (r *Runtime) watchRecordedFailedStarts(ctx context.Context) error {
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
		owner, _, rec, err := records.Recovery(ctx, listed.UID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		roles := map[string]bool{}
		for _, restart := range rec.Restarts {
			if restart.Role != "" && !roles[restart.Role] {
				roles[restart.Role] = true
				r.watchFailedStarts(owner, restart.Role, rec.Restarts)
			}
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) stopFailedStarts() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, watch := range r.failedStarts {
		if watch.timer != nil {
			watch.timer.Stop()
		}
		delete(r.failedStarts, key)
	}
}

func (r *Runtime) recordAgentStart(ctx context.Context, owner Owner, role string, generation uint64, failed bool) {
	records, ok := r.recoveryRecords()
	if !ok || generation <= 1 {
		return
	}
	owner, sleep, rec, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		r.log.Warn("actor runtime: the restart of an agent could not be recorded", "actor", owner.Name, "role", role, "error", err)
		return
	}
	rec = rec.restarted(Restart{Cause: CauseAgentExited, Role: role, Generation: generation, Failed: failed, At: r.now()})
	if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
		r.log.Warn("actor runtime: the restart of an agent could not be recorded", "actor", owner.Name, "role", role, "error", err)
		return
	}
	r.watchFailedStarts(owner, role, rec.Restarts)
}

func (r *Runtime) ownPhase(ctx context.Context, owner Owner) string {
	records, ok := r.recoveryRecords()
	if !ok {
		return ""
	}
	_, sleep, _, err := records.Recovery(ctx, owner.UID)
	if err != nil {
		return ""
	}
	switch sleep.Phase {
	case PhaseDrainSuspending, PhaseConfirming, PhaseReverting, PhaseUpdating, PhaseColdResuming, PhaseMoving:
		return sleep.Phase
	}
	return ""
}

func (r *Runtime) recordAsleep(ctx context.Context, records RecoveryRecords, owner Owner, issue string, suspended substrate.Actor, order runtime.SleepOrder) error {
	asleep := Sleep{Suspended: true, Deadline: order.Deadline}
	for failures := 0; ; failures++ {
		current, _, rec, err := records.Recovery(ctx, owner.UID)
		if err == nil {
			rec.Saved, rec.Version = suspended.State == substrate.StateSuspended, suspended.Version
			if err = r.writeRecovery(ctx, records, &current, asleep, rec); err == nil {
				if !rec.Saved {
					r.log.Warn("actor runtime: SuspendActor answered without the actor in SUSPENDED, so its save is not confirmed; its next resume is cold",
						"issue", issue, "actor", owner.Name, "state", suspended.State)
				}
				if _, _, err := r.move(ctx, records, current, asleep, rec); err != nil {
					r.log.Warn("actor runtime: a suspended actor did not move to its released template; the next boot moves it", "issue", issue, "actor", owner.Name, "error", err)
				}
				r.log.Info("actor runtime: the actor of a quiet issue is suspended", "issue", issue, "actor", owner.Name, "uid", owner.UID, "saved", rec.Saved, "deadline", order.Deadline)
				return nil
			}
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Warn("actor runtime: the record of a suspended actor failed; it is written again", "issue", issue, "actor", owner.Name, "in", wait, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("the actor %s of %s was suspended, and the record of it failed: %w", owner.Name, issue, errors.Join(ctx.Err(), err))
		case <-time.After(wait):
		}
	}
}
