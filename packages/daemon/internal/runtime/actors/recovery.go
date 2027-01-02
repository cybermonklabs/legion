package actors

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
// Agent Substrate's own time of the write that set the activation running. Boot is the activation in
// which the actor last started without its memory: a warm resume keeps it, and a cold start or a
// resume on a template other than the one of the latest save sets it to the new activation. Finished
// is when the kubelet reported the last container of the recorded pod finished, as a worker cluster
// event showed it. After a crash the owner confirms that this exact worker stopped. It never takes a
// worker from a later read: after a node loss Agent Substrate releases the assignment while the old
// execution may still run. A crash event that Agent Substrate wrote before Started is of an earlier
// activation, and starts no recovery. DrainBy is, once the worker drains, when its drain ends: the
// worker kills each actor left on it then, so the owner's suspend of the actor ends by that time.
type Worker struct {
	Activation string `json:"activation,omitempty"`
	Boot       string `json:"boot,omitempty"`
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
// one agent of a running actor (Role set). Failed says that the agent's start failed. Request is,
// for an agent, the request ID of the launcher start that the restart sent, so a write that goes
// again records it once.
type Restart struct {
	Cause      RestartCause `json:"cause"`
	Cold       bool         `json:"cold,omitempty"`
	Role       string       `json:"role,omitempty"`
	Generation uint64       `json:"generation,omitempty"`
	Failed     bool         `json:"failed,omitempty"`
	Transition string       `json:"transition,omitempty"`
	Request    string       `json:"request,omitempty"`
	At         time.Time    `json:"at"`
}

// Recovery is what the owner record holds beside its transition for the actor's recovery and its
// moves. Template is the template the record names. Saved is true only while the latest suspend
// returned success with the actor in SUSPENDED and no resume started after it. Snapshot is the
// template that the latest completed save was taken on, empty when the actor has none: a resume
// restores the save only on that template, so the owner resumes the actor warm only when Saved or
// when its template differs from Snapshot, and a cold start picks a template other than Snapshot.
// Version is the actor's metadata version from the latest answer to a lifecycle call, which
// UpdateActor takes as its precondition, since the owner reads no actor. Worker is the worker of the
// latest activation, and Restarts the restart records. Owed is the cause of a cold restart that a
// move made owed: the restart is recorded once the next activation starts.
type Recovery struct {
	Template string
	Saved    bool
	Version  string
	Worker   Worker
	Restarts []Restart
	Snapshot string
	Owed     RestartCause
}

// RecoveryRecords is the part of the owner store that records the owner's recovery, drains and
// moves in the same record as a quiet suspend. Recovery reads the live record of the actor uid
// with its transition and what it holds for recovery. RecordRecovery writes both at the record's
// revision (ErrOwnerChanged for another), as RecordSleep writes the transition, and returns the
// record it wrote. The daemon's store has it; a runtime whose store lacks it resumes each actor with
// a plain resume and recovers none.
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

// ErrNoColdTemplate: a cold start needs a template other than the one of the actor's latest save,
// and the runtime.actors block names none.
var ErrNoColdTemplate = errors.New("the runtime.actors block names no cold template for the actor, so it cannot start cold")

func (r *Runtime) recoveryRecords() (RecoveryRecords, bool) {
	records, ok := r.owners.(RecoveryRecords)
	return records, ok
}

func ownPhase(phase string) bool {
	switch phase {
	case PhaseDrainSuspending, PhaseConfirming, PhaseReverting, PhaseUpdating, PhaseColdResuming, PhaseMoving:
		return true
	}
	return false
}

func (r *Runtime) settleOwn(ctx context.Context, records SleepRecords, owner Owner) (Owner, Sleep, error) {
	recoveries, ok := records.(RecoveryRecords)
	if !ok {
		return owner, Sleep{}, fmt.Errorf("the record of actor %s holds a phase of a recovery, and the owner store records no recovery", owner.Name)
	}
	owner, sleep, rec, err := recoveries.Recovery(ctx, owner.UID)
	if err != nil {
		return owner, Sleep{}, fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
	}
	switch sleep.Phase {
	case PhaseDrainSuspending:
		return r.finishDrain(recoveries, owner, sleep, rec)
	case PhaseConfirming:
		return r.confirm(ctx, recoveries, owner, sleep, rec)
	case PhaseReverting, PhaseUpdating, PhaseColdResuming:
		return r.coldStart(ctx, recoveries, owner, sleep, rec, causeOf(sleep.Transition))
	case PhaseMoving:
		return r.move(ctx, recoveries, owner, sleep, rec)
	}
	return owner, sleep, fmt.Errorf("the record of actor %s holds the phase %q after the phase of a recovery was read", owner.Name, sleep.Phase)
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

func (r *Runtime) coldTarget(kind OwnerKind, rec Recovery) string {
	current, twin := r.templates(kind)
	switch {
	case r.released(kind, rec.Template) && current != rec.Snapshot:
		return current
	case r.released(kind, rec.Template):
		return twin
	case rec.Template != rec.Snapshot:
		return rec.Template
	case rec.Template == twin:
		return current
	}
	return twin
}

func plainResumeIsSafe(rec Recovery) bool {
	return rec.Saved || rec.Snapshot != rec.Template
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

func (r *Runtime) recordWith(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep, change func(*Recovery)) (Owner, error) {
	recoveries, ok := records.(RecoveryRecords)
	if !ok {
		return records.RecordSleep(ctx, owner.UID, owner.Revision, sleep)
	}
	current, _, rec, err := recoveries.Recovery(ctx, owner.UID)
	switch {
	case err != nil:
		return owner, err
	case current.Revision != owner.Revision:
		return owner, fmt.Errorf("actor %s is at revision %d, not %d: %w", owner.Name, current.Revision, owner.Revision, ErrOwnerChanged)
	}
	change(&rec)
	written, err := recoveries.RecordRecovery(ctx, owner.UID, owner.Revision, sleep, rec)
	if err != nil {
		return owner, err
	}
	r.keep(written)
	return written, nil
}

func (r *Runtime) call(ctx context.Context, owner Owner, name string, do func(context.Context) (substrate.Actor, error)) (substrate.Actor, error) {
	var answered substrate.Actor
	err := r.resend(ctx, owner, name, func(ctx context.Context) error {
		actor, err := do(ctx)
		answered = actor
		return err
	})
	return answered, err
}

func (r *Runtime) updateActor(ctx context.Context, owner Owner, version, target string) (substrate.Actor, error) {
	return r.call(ctx, owner, "UpdateActor", func(ctx context.Context) (substrate.Actor, error) {
		actor, err := r.substrate.UpdateActor(ctx, refOf(owner), version, target)
		if status.Code(err) == codes.Aborted {
			return actor, fmt.Errorf("UpdateActor at the metadata version %s was refused: %s", version, status.Convert(err).Message())
		}
		return actor, err
	})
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

func (r *Runtime) recordStarted(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep, answered substrate.Actor) (Owner, error) {
	if _, ok := records.(RecoveryRecords); !ok {
		return owner, nil
	}
	return r.recordWith(ctx, records, owner, sleep, func(rec *Recovery) {
		if answered.ActivationUID != "" && answered.ActivationUID != rec.Worker.Activation {
			boot := rec.Worker.Boot
			if rec.Snapshot != rec.Template {
				boot = answered.ActivationUID
			}
			rec.Worker = r.workerOf(ctx, owner, answered)
			rec.Worker.Boot = boot
		}
		if answered.Version != "" {
			rec.Version = answered.Version
		}
		if answered.Template != "" {
			rec.Template = answered.Template
		}
		if rec.Owed != "" {
			*rec = rec.restarted(Restart{Cause: rec.Owed, Cold: true, At: r.now()})
			rec.Owed = ""
		}
	})
}

func (r *Runtime) resumesCold(ctx context.Context, records SleepRecords, owner Owner, prior Sleep) (bool, Owner, error) {
	recoveries, ok := records.(RecoveryRecords)
	if !ok || !prior.Suspended {
		return false, owner, nil
	}
	current, _, rec, err := recoveries.Recovery(ctx, owner.UID)
	if err != nil {
		return false, owner, fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
	}
	return !plainResumeIsSafe(rec), current, nil
}

func (r *Runtime) resumeCold(ctx context.Context, records SleepRecords, owner Owner, prior Sleep) (*launcherconn.Link, Owner, error) {
	recoveries := records.(RecoveryRecords)
	owner, now, rec, err := recoveries.Recovery(ctx, owner.UID)
	if err != nil {
		return nil, owner, fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
	}
	r.log.Warn("actor runtime: the latest save of a suspended actor is not confirmed, so the actor starts cold with its volume",
		"actor", owner.Name, "uid", owner.UID, "template", rec.Template, "snapshot", rec.Snapshot)
	started, _, err := r.coldStart(ctx, recoveries, owner, Sleep{Deadline: now.Deadline, Opens: prior.Opens, ResumeOwed: now.ResumeOwed}, rec, CauseUnconfirmedSave)
	if err != nil {
		return nil, started, err
	}
	link, err := r.awaitLink(ctx, started)
	if err != nil {
		return nil, started, fmt.Errorf("wait for the launcher of actor %s: %w", started.Name, err)
	}
	return link, started, nil
}

func (r *Runtime) recoverRefusedResume(ctx context.Context, records SleepRecords, owner Owner, resuming, back Sleep, refusal error) (bool, error) {
	recoveries, ok := records.(RecoveryRecords)
	if !ok || status.Code(refusal) != codes.FailedPrecondition {
		return false, nil
	}
	current, now, rec, err := recoveries.Recovery(ctx, owner.UID)
	switch {
	case err != nil:
		return false, fmt.Errorf("read the record of actor %s: %w", owner.Name, err)
	case rec.Worker.Activation == "" || now.Transition != resuming.Transition:
		return false, nil
	}
	back.ResumeOwed = now.ResumeOwed
	return true, r.recordLoss(ctx, recoveries, current, back, rec, CauseFailedResume)
}

func currentLink(link *launcherconn.Link, owner Owner) bool {
	return link.Activation == "" || owner.Activation == "" || link.Activation == owner.Activation
}

func (r *Runtime) awaitLink(ctx context.Context, owner Owner) (*launcherconn.Link, error) {
	for {
		link, err := r.links.Await(ctx, owner.UID, owner.UID)
		if err != nil || currentLink(link, owner) {
			return link, err
		}
		r.log.Info("actor runtime: an actor's launcher link is of an earlier activation; the owner ends it and waits for the link of the recorded one",
			"actor", owner.Name, "uid", owner.UID, "link", link.Activation, "recorded", owner.Activation)
		link.Close()
	}
}

func (r *Runtime) bootOf(ctx context.Context, owner Owner) string {
	recoveries, ok := r.recoveryRecords()
	if !ok {
		return ""
	}
	_, _, rec, err := recoveries.Recovery(ctx, owner.UID)
	if err != nil {
		r.log.Warn("actor runtime: the record of an actor could not be read; the locator names no boot of it", "actor", owner.Name, "error", err)
		return ""
	}
	return rec.Worker.Boot
}

func (r *Runtime) bootEnded(ctx context.Context, loc *runtime.ActorLocator) bool {
	recoveries, ok := r.recoveryRecords()
	if !ok || loc.Boot == "" {
		return false
	}
	_, sleep, rec, err := recoveries.Recovery(ctx, loc.UID)
	if err != nil {
		return false
	}
	return rec.Worker.Boot != "" && rec.Worker.Boot != loc.Boot && sleep.Transition == "" && !sleep.Suspended
}

func (r *Runtime) coldStart(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery, cause RestartCause) (Owner, Sleep, error) {
	transition := sleep.Transition
	if transition == "" {
		transition = newTransition("cold", cause, owner.UID, r.now())
	}
	at := func(phase string) Sleep {
		return Sleep{Transition: transition, Phase: phase, Opens: sleep.Opens, ResumeOwed: sleep.ResumeOwed}
	}
	noTemplate := func() (Owner, Sleep, error) {
		r.alert(ctx, "actor-no-cold-template", owner.Key, "actor-no-cold-template/"+transition,
			fmt.Sprintf("Actor %s must start cold (%s), and the runtime.actors block names no template for it other than the one of its latest save (%s): it stays stopped.",
				owner.Name, cause, rec.Snapshot))
		return owner, sleep, fmt.Errorf("start actor %s cold: %w", owner.Name, ErrNoColdTemplate)
	}
	ref := refOf(owner)
	phase := sleep.Phase
	if phase == "" || phase == PhaseConfirming {
		phase = PhaseReverting
	}
	if phase == PhaseReverting {
		if r.coldTarget(owner.Kind, rec) == "" {
			return noTemplate()
		}
		if err := r.writeRecovery(ctx, records, &owner, at(PhaseReverting), rec); err != nil {
			return owner, sleep, err
		}
		reverted, err := r.call(ctx, owner, "RevertActor", func(ctx context.Context) (substrate.Actor, error) { return r.substrate.RevertActor(ctx, ref) })
		if err != nil {
			return owner, at(PhaseReverting), fmt.Errorf("revert actor %s: %w", owner.Name, err)
		}
		r.dropLinks(owner.UID)
		if owner, err = r.recordAnswer(ctx, owner, reverted); err != nil {
			return owner, at(PhaseReverting), err
		}
		rec.Version = reverted.Version
		phase = PhaseUpdating
		if err := r.writeRecovery(ctx, records, &owner, at(phase), rec); err != nil {
			return owner, at(PhaseReverting), err
		}
	}
	if phase == PhaseUpdating {
		target := r.coldTarget(owner.Kind, rec)
		if target == "" {
			return noTemplate()
		}
		if target != rec.Template {
			updated, err := r.update(ctx, owner, rec.Version, target)
			if err != nil {
				return owner, at(PhaseUpdating), fmt.Errorf("point actor %s at the template %s: %w", owner.Name, target, err)
			}
			rec.Template, rec.Version = target, updated.Version
		}
		phase = PhaseColdResuming
		if err := r.writeRecovery(ctx, records, &owner, at(phase), rec); err != nil {
			return owner, at(PhaseUpdating), err
		}
	}
	if err := r.substrate.PutEgressPolicy(ctx, ref, r.rules); err != nil {
		return owner, at(PhaseColdResuming), fmt.Errorf("write the egress policy of actor %s: %w", owner.Name, err)
	}
	resumed, err := r.call(ctx, owner, "ResumeActor", func(ctx context.Context) (substrate.Actor, error) { return r.substrate.ResumeActor(ctx, ref) })
	switch {
	case errors.Is(err, errNoAnswer):
		return owner, at(PhaseColdResuming), fmt.Errorf("resume actor %s cold: %w", owner.Name, err)
	case err != nil:
		refused := fmt.Errorf("resume actor %s cold: %w: %w", owner.Name, actorrequests.ErrRefused, err)
		failed := Sleep{Transition: newTransition("recover", CauseFailedResume, owner.UID, r.now()), Phase: PhaseConfirming, Opens: sleep.Opens, ResumeOwed: sleep.ResumeOwed}
		rec.Worker = Worker{}
		if recordErr := r.writeRecovery(ctx, records, &owner, failed, rec); recordErr != nil {
			return owner, at(PhaseColdResuming), errors.Join(refused, recordErr)
		}
		r.log.Warn("actor runtime: Agent Substrate refused the cold resume of an actor; the actor stays stopped until no process of the attempted activation can run",
			"actor", owner.Name, "uid", owner.UID, "transition", failed.Transition, "error", err)
		r.pursue(owner.UID)
		return owner, failed, refused
	}
	if owner, err = r.recordAnswer(ctx, owner, resumed); err != nil {
		return owner, at(PhaseColdResuming), err
	}
	rec.Saved, rec.Version, rec.Owed = false, resumed.Version, ""
	rec.Worker = r.workerOf(ctx, owner, resumed)
	rec.Worker.Boot = resumed.ActivationUID
	rec = rec.restarted(Restart{Cause: cause, Cold: true, Transition: transition, At: r.now()})
	if err := r.writeRecovery(ctx, records, &owner, Sleep{}, rec); err != nil {
		return owner, at(PhaseColdResuming), err
	}
	r.log.Warn("actor runtime: an actor started cold with its volume; each agent starts again from its saved conversation",
		"actor", owner.Name, "uid", owner.UID, "cause", cause, "template", rec.Template, "transition", transition)
	return owner, Sleep{}, nil
}

func (r *Runtime) update(ctx context.Context, owner Owner, version, target string) (substrate.Actor, error) {
	updated, err := r.updateActor(ctx, owner, version, target)
	if err == nil || errors.Is(err, errNoAnswer) {
		return updated, err
	}
	reverted, revertErr := r.call(ctx, owner, "RevertActor", func(ctx context.Context) (substrate.Actor, error) { return r.substrate.RevertActor(ctx, refOf(owner)) })
	if revertErr != nil {
		return substrate.Actor{}, errors.Join(err, revertErr)
	}
	if reverted.Template == target {
		return reverted, nil
	}
	return r.updateActor(ctx, owner, reverted.Version, target)
}

func (r *Runtime) moveSuspended(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep) (Owner, Sleep, error) {
	recoveries, ok := records.(RecoveryRecords)
	if !ok || !r.released(owner.Kind, owner.Template) {
		return owner, sleep, nil
	}
	current, now, rec, err := recoveries.Recovery(ctx, owner.UID)
	if err == nil {
		var moved Owner
		var asleep Sleep
		if moved, asleep, err = r.move(ctx, recoveries, current, now, rec); err == nil {
			return moved, asleep, nil
		}
	}
	r.log.Warn("actor runtime: a suspended actor did not move to its released template; its next settle or the next start of the daemon moves it",
		"actor", owner.Name, "uid", owner.UID, "template", owner.Template, "error", err)
	return owner, sleep, nil
}

func (r *Runtime) move(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery) (Owner, Sleep, error) {
	asleep := Sleep{Suspended: true, Deadline: sleep.Deadline, Opens: sleep.Opens, ResumeOwed: sleep.ResumeOwed}
	if !r.released(owner.Kind, rec.Template) {
		if sleep.Phase != PhaseMoving {
			return owner, sleep, nil
		}
		if err := r.writeRecovery(ctx, records, &owner, asleep, rec); err != nil {
			return owner, sleep, err
		}
		return owner, asleep, nil
	}
	current, _ := r.templates(owner.Kind)
	moving := sleep
	if sleep.Phase != PhaseMoving || sleep.Transition == "" {
		moving = asleep
		moving.Transition, moving.Phase = newTransition("move", CauseRelease, owner.UID, r.now()), PhaseMoving
		if err := r.writeRecovery(ctx, records, &owner, moving, rec); err != nil {
			return owner, sleep, err
		}
	}
	updated, err := r.updateActor(ctx, owner, rec.Version, current)
	switch {
	case errors.Is(err, errNoAnswer):
		return owner, moving, fmt.Errorf("move actor %s to the released template %s: %w", owner.Name, current, err)
	case err != nil:
		if recordErr := r.writeRecovery(ctx, records, &owner, asleep, rec); recordErr != nil {
			return owner, moving, errors.Join(err, recordErr)
		}
		r.alert(ctx, "actor-move-refused", owner.Key, "actor-move-refused/"+moving.Transition,
			fmt.Sprintf("Agent Substrate refused to move the suspended actor %s from the released template %s to %s: %v. The actor stays suspended on its template, and the owner reverts nothing.",
				owner.Name, rec.Template, current, err))
		return owner, asleep, nil
	}
	rec.Template, rec.Version, rec.Owed = current, updated.Version, CauseRelease
	if err := r.writeRecovery(ctx, records, &owner, asleep, rec); err != nil {
		return owner, moving, err
	}
	r.log.Info("actor runtime: a suspended actor moved to its released template; it stays suspended, and its next resume is cold",
		"actor", owner.Name, "uid", owner.UID, "template", current)
	return owner, asleep, nil
}

// MoveReleased moves each suspended actor of the daemon's project whose record names a template
// that the runtime.actors block no longer names to the block's template, as the INFRA-9380 spec's
// Upgrades and releases asks. It reads the owner records and the configuration, and no actor. A
// running actor moves at its next suspend. A moved actor stays suspended until a wake resumes it.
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
	activation := rec.Worker.Activation
	if activation == "" {
		link := r.links.Link(owner.UID, owner.UID)
		if link == nil || link.Activation == "" {
			return ""
		}
		return r.childrenEnded(ctx, owner, link.Activation)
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
	return r.childrenEnded(ctx, owner, activation)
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

func (r *Runtime) confirm(ctx context.Context, records RecoveryRecords, owner Owner, sleep Sleep, rec Recovery) (Owner, Sleep, error) {
	cause := causeOf(sleep.Transition)
	source := r.stopSource(ctx, owner, rec)
	if source == "" {
		r.alert(ctx, "actor-stop-unconfirmed", owner.Key, "actor-stop-unconfirmed/"+sleep.Transition,
			fmt.Sprintf("Actor %s needs recovery (%s), and the owner cannot confirm that its old worker (pod %s on node %s, instance %s, activation %q) stopped: it stays stopped, and the owner reads the worker's stop again with backoff.",
				owner.Name, cause, rec.Worker.Pod, rec.Worker.Node, rec.Worker.Instance, rec.Worker.Activation))
		return owner, sleep, fmt.Errorf("recover actor %s: %w", owner.Name, ErrStopUnconfirmed)
	}
	r.log.Warn("actor runtime: the old worker of an actor in recovery is confirmed stopped", "actor", owner.Name, "uid", owner.UID, "source", source, "cause", cause)
	if source != StopSuspended {
		return r.coldStart(ctx, records, owner, Sleep{Transition: sleep.Transition, Opens: sleep.Opens, ResumeOwed: sleep.ResumeOwed}, rec, cause)
	}
	reverted, err := r.call(ctx, owner, "RevertActor", func(ctx context.Context) (substrate.Actor, error) { return r.substrate.RevertActor(ctx, refOf(owner)) })
	if err != nil {
		return owner, sleep, fmt.Errorf("revert actor %s: %w", owner.Name, err)
	}
	if owner, err = r.recordAnswer(ctx, owner, reverted); err != nil {
		return owner, sleep, err
	}
	rec.Version = reverted.Version
	rec = rec.restarted(Restart{Cause: cause, Transition: sleep.Transition, At: r.now()})
	suspended := Sleep{Suspended: true, Deadline: sleep.Deadline, Opens: sleep.Opens, ResumeOwed: sleep.ResumeOwed}
	if err := r.writeRecovery(ctx, records, &owner, suspended, rec); err != nil {
		return owner, sleep, err
	}
	return owner, suspended, nil
}

func (r *Runtime) helloInRecovery(uid, activation string) {
	records, ok := r.recoveryRecords()
	if !ok || activation == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), helloBound)
	defer cancel()
	owner, found, err := r.owners.ByUID(ctx, uid)
	if err != nil || !found || owner.Deleting() {
		return
	}
	defer r.lock(owner.Key)()
	link := r.links.Link(uid, uid)
	if link == nil || link.Activation != activation {
		return
	}
	owner, sleep, rec, err := records.Recovery(ctx, uid)
	if err != nil || sleep.Phase != PhaseConfirming || causeOf(sleep.Transition) != CauseLinkClosed || rec.Worker.Activation != activation {
		return
	}
	if err := r.writeRecovery(ctx, records, &owner, Sleep{}, rec); err != nil {
		r.log.Warn("actor runtime: PID 1 of the recorded activation said hello again, and the end of its recovery could not be recorded", "actor", owner.Name, "error", err)
		return
	}
	r.log.Info("actor runtime: PID 1 of the recorded activation said hello again, so the activation still runs; its recovery ends",
		"actor", owner.Name, "uid", uid, "transition", sleep.Transition, "activation", activation)
}

func (r *Runtime) linkClosed(uid, activation string) {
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
		switch {
		case err != nil || sleep.Suspended || sleep.Transition != "" || rec.Worker.Activation == "":
			return
		case activation != "" && activation != rec.Worker.Activation:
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

const (
	agentStartWrites = 4
	agentStartBound  = 30 * time.Second
)

func (r *Runtime) recordAgentStart(ctx context.Context, owner Owner, role string, generation uint64, request string, failed bool) {
	records, ok := r.recoveryRecords()
	if !ok || generation <= 1 {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, agentStartBound)
	defer cancel()
	restart := Restart{Cause: CauseAgentExited, Role: role, Generation: generation, Failed: failed, Request: request, At: r.now()}
	var err error
writes:
	for attempt := 0; ; attempt++ {
		var current Owner
		var rec Recovery
		if current, rec, err = r.recordRestart(ctx, records, owner.UID, restart); err == nil {
			r.watchFailedStarts(current, role, rec.Restarts)
			return
		}
		if attempt+1 == agentStartWrites {
			break
		}
		select {
		case <-ctx.Done():
			break writes
		case <-time.After(time.Second << attempt):
		}
	}
	r.log.Warn("actor runtime: the restart of an agent could not be recorded", "actor", owner.Name, "role", role, "generation", generation,
		"request", request, "failed", failed, "error", errors.Join(err, ctx.Err()))
}

func (r *Runtime) recordRestart(ctx context.Context, records RecoveryRecords, uid string, restart Restart) (Owner, Recovery, error) {
	owner, sleep, rec, err := records.Recovery(ctx, uid)
	if err != nil {
		return owner, rec, err
	}
	if restart.Request != "" && slices.ContainsFunc(rec.Restarts, func(recorded Restart) bool { return recorded.Request == restart.Request }) {
		return owner, rec, nil
	}
	rec = rec.restarted(restart)
	if err := r.writeRecovery(ctx, records, &owner, sleep, rec); err != nil {
		return owner, rec, err
	}
	return owner, rec, nil
}
