package actors

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// The phases of a transition that the owner record holds. Each is recorded before its step starts. The owner finishes
// a recorded transition before the actor's next one, under the actor's lock, and at the daemon's start (settle,
// ReplayTransitions): a call that may have started is sent again until Agent Substrate answers it.
const (
	// SleepSuspending: the daemon calls SuspendActor.
	SleepSuspending = "suspending"
	// SleepResuming: the daemon calls ResumeActor, and waits until the actor's launcher serves its link.
	SleepResuming = "resuming"
	// SleepRescuing: a rescue pod, which the transition names, may mount the suspended actor's work volume. The actor
	// resumes only once the pod's removal is confirmed, by a NotFound read taken once no create of the pod can still
	// commit (rescueCreateSettled).
	SleepRescuing = "rescuing"
)

// Sleep is what an owner record holds of a suspend: whether the daemon intends the actor suspended, and the
// transition that has not ended, with its phase. An actor that sleeps is intended suspended with no transition;
// one that runs is intended running with none.
type Sleep struct {
	Suspended  bool
	Transition string
	Phase      string
	// Deadline is the earliest timer deadline of the actor's agents that the suspend holds, and zero when there is
	// none: the daemon resumes the actor before it.
	Deadline time.Time
	// Since is when the record took its transition, as the store read it back (Sleeps); a write ignores it, and the
	// store sets it when the transition changes.
	Since time.Time
}

// OwnerSleep is a live record with what it holds of a suspend.
type OwnerSleep struct {
	Owner Owner
	Sleep Sleep
}

// SleepRecords is the part of the owner store that records a transition. RecordSleep writes sleep at the record's
// revision (ErrOwnerChanged for another), keeps the start of a transition across its phases, and keeps how long the
// actor slept. Sleeps reads each live record, of an issue or of the controller, that is intended suspended or holds a
// transition. The daemon's store has it.
type SleepRecords interface {
	RecordSleep(ctx context.Context, uid string, revision int64, sleep Sleep) (Owner, error)
	Sleeps(ctx context.Context) ([]OwnerSleep, error)
}

// suspendRetryLongest bounds the wait between two calls that got no response.
const suspendRetryLongest = 30 * time.Second

func (r *Runtime) sleepRecords() (SleepRecords, error) {
	records, ok := r.owners.(SleepRecords)
	if !ok {
		return nil, errors.New("the actor runtime's owner store records no transition, so the daemon changes no actor")
	}
	return records, nil
}

// errNoAnswer marks a lifecycle call that got no answer before its caller ended. The call may have started, so the
// record keeps its transition, and the owner sends the same call again.
var errNoAnswer = errors.New("no answer came from Agent Substrate")

// resend sends call until Agent Substrate answers it, and returns the answer: nil for success, or the refusal. A call
// that got no response may have started, and only the same call again settles it (One owner for each actor). A ctx
// that ends first gives errNoAnswer.
func (r *Runtime) resend(ctx context.Context, owner Owner, name string, call func(context.Context) error) error {
	for failures := 0; ; failures++ {
		err := call(ctx)
		if substrate.Answered(err) {
			return err
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Warn("actor runtime: a lifecycle call got no response; the same call goes again",
			"call", name, "actor", owner.Name, "uid", owner.UID, "in", wait, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s of actor %s (uid %s): %w", name, owner.Name, owner.UID, errors.Join(errNoAnswer, ctx.Err(), err))
		case <-time.After(wait):
		}
	}
}

// sleepOf is what the record of the actor uid holds of a suspend: Sleep{} for a record intended running with no
// transition.
func sleepOf(ctx context.Context, records SleepRecords, uid string) (Sleep, error) {
	sleeps, err := records.Sleeps(ctx)
	if err != nil {
		return Sleep{}, fmt.Errorf("read the transitions of the owner records: %w", err)
	}
	for _, sleep := range sleeps {
		if sleep.Owner.UID == uid {
			return sleep.Sleep, nil
		}
	}
	return Sleep{}, nil
}

// transitionID is a new ID of a transition of kind.
func transitionID(kind string) string {
	return kind + "/" + strings.ToLower(rand.Text())
}

// rescueTransition is the ID of the rescue whose pod is pod, in actorrequests.RescueNamespace.
func rescueTransition(pod string) string {
	return "rescue/" + actorrequests.RescueNamespace + "/" + pod
}

// rescuePodOf is the rescue pod that a rescue transition names.
func rescuePodOf(transition string) (string, bool) {
	parts := strings.Split(transition, "/")
	if len(parts) != 3 || parts[0] != "rescue" || parts[1] != actorrequests.RescueNamespace || parts[2] == "" {
		return "", false
	}
	return parts[2], true
}

// settle finishes the transition that the owner's record holds, and returns the record and what it holds once no
// transition is left. The caller holds the actor's lock. A suspend or a resume whose call may have started is sent
// again until Agent Substrate answers, and the record takes the answer. A rescue ends once its pod's removal is
// confirmed; until then settle refuses, so the actor does not resume. A phase this daemon does not know is refused
// too: the writer that recorded it finishes it.
func (r *Runtime) settle(ctx context.Context, records SleepRecords, owner Owner) (Owner, Sleep, error) {
	sleep, err := sleepOf(ctx, records, owner.UID)
	if err != nil {
		return owner, Sleep{}, err
	}
	switch {
	case sleep.Transition == "" && sleep.Phase == "":
		return owner, sleep, nil
	case sleep.Phase == SleepSuspending:
		return r.suspend(ctx, records, owner, sleep)
	case sleep.Phase == SleepResuming:
		_, resumed, err := r.resume(ctx, records, owner, sleep)
		return resumed, Sleep{}, err
	case sleep.Phase == SleepRescuing:
		return r.endRescue(ctx, records, owner, sleep)
	}
	return owner, sleep, fmt.Errorf("the record of actor %s holds the transition %s in the phase %q, which this daemon does not finish",
		owner.Name, sleep.Transition, sleep.Phase)
}

// suspend sends the recorded SuspendActor of the owner's actor until Agent Substrate answers. A suspended actor's
// launchers connect again on new links when it resumes, so the daemon ends its links from the actor and the state
// they told; the record takes what the answer said of the actor (recordAnswer), which has no activation once it is
// suspended, and then holds the actor suspended. A refusal aborts: the actor runs, and the record says so.
func (r *Runtime) suspend(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep) (Owner, Sleep, error) {
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	var answered substrate.Actor
	err := r.resend(ctx, owner, "SuspendActor", func(ctx context.Context) error {
		actor, err := r.substrate.SuspendActor(ctx, ref)
		answered = actor
		return err
	})
	switch {
	case errors.Is(err, errNoAnswer):
		return owner, sleep, err
	case err != nil:
		refused := fmt.Errorf("suspend actor %s (uid %s): %w: %w", owner.Name, owner.UID, actorrequests.ErrRefused, err)
		running, recordErr := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{})
		if recordErr != nil {
			return owner, sleep, errors.Join(refused, fmt.Errorf("record that actor %s runs: %w", owner.Name, recordErr))
		}
		return running, Sleep{}, refused
	}
	r.dropLinks(owner.UID)
	owner, err = r.recordAnswer(ctx, owner, answered)
	if err != nil {
		return owner, sleep, err
	}
	done := Sleep{Suspended: true, Deadline: sleep.Deadline}
	suspended, err := records.RecordSleep(ctx, owner.UID, owner.Revision, done)
	if err != nil {
		return owner, sleep, fmt.Errorf("record actor %s suspended: %w", owner.Name, err)
	}
	return suspended, done, nil
}

// resume resumes the owner's actor and returns the launcher link that its connection serves. The record takes the
// resume before the call, unless prior is that record already, and keeps what prior held of a suspend, the timer
// deadline among it, until the resume is confirmed; the call goes until Agent Substrate answers; the record takes
// what the answer said of the actor (recordAnswer), its new activation and its volumes, before the launcher's link,
// and the resume waits for a link of that activation; a link that comes while the record holds no activation or
// another one, as after a refused resume of an actor that ran already, has the resume sent again for it
// (resumeForActivation), and the resume then waits for a link of the activation that answer names; and the record
// says the actor runs only once its launcher serves a link of the activation the record holds. A resume of an actor
// that runs can be refused while its launcher reconnects, so a refusal counts only when no link comes within
// launchBound: the transition then ends, and the record holds what prior held. A launcher that does not connect
// after a resume leaves the transition recorded, so the next settle sends the resume again.
func (r *Runtime) resume(ctx context.Context, records SleepRecords, owner Owner, prior Sleep) (*launcherconn.Link, Owner, error) {
	if prior.Phase != SleepResuming {
		// A refused resume puts back what the record held before it, also when a later daemon finishes it from the
		// record: so the resume's record keeps that.
		begun := Sleep{Suspended: prior.Suspended, Deadline: prior.Deadline, Transition: transitionID("resume"), Phase: SleepResuming}
		recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, begun)
		if err != nil {
			return nil, owner, fmt.Errorf("record the resume of actor %s: %w", owner.Name, err)
		}
		owner = recorded
	}
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	if err := r.substrate.PutEgressPolicy(ctx, ref, r.rules); err != nil {
		return nil, owner, fmt.Errorf("write the egress policy of actor %s: %w", owner.Name, err)
	}
	var answered substrate.Actor
	resumeErr := r.resend(ctx, owner, "ResumeActor", func(ctx context.Context) error {
		actor, err := r.substrate.ResumeActor(ctx, ref)
		answered = actor
		return err
	})
	if errors.Is(resumeErr, errNoAnswer) {
		return nil, owner, resumeErr
	}
	if resumeErr == nil {
		// Before the launcher's link: each role's hello is checked against the activation that the record holds.
		recorded, err := r.recordAnswer(ctx, owner, answered)
		if err != nil {
			return nil, owner, err
		}
		owner = recorded
	}
	wait := ctx
	if resumeErr != nil {
		var cancel context.CancelFunc
		wait, cancel = context.WithTimeout(ctx, launchBound)
		defer cancel()
	}
	activation := owner.Activation
	if resumeErr != nil {
		// A refused resume recorded no answer: the link of any activation ends the wait, and its activation is
		// checked below.
		activation = ""
	}
	link, err := r.awaitActivation(wait, owner.UID, activation)
	switch {
	case err != nil && resumeErr == nil:
		return nil, owner, fmt.Errorf("wait for the launcher of actor %s: %w", owner.Name, err)
	case err != nil:
		refused := fmt.Errorf("resume actor %s (uid %s): %w: %w", owner.Name, owner.UID, actorrequests.ErrRefused, resumeErr)
		// Agent Substrate answered, so the record takes the refusal even once the caller's bound has ended.
		back, recordErr := records.RecordSleep(context.WithoutCancel(ctx), owner.UID, owner.Revision, Sleep{Suspended: prior.Suspended, Deadline: prior.Deadline})
		if recordErr != nil {
			return nil, owner, errors.Join(refused, fmt.Errorf("record the end of the resume of actor %s: %w", owner.Name, recordErr))
		}
		return nil, back, refused
	}
	if owner.Activation == "" || link.ActivationUID != owner.Activation {
		// The link came with no activation in the record, or another one, as after a refused resume of an actor that
		// ran already: each role's hello is admitted only in the activation the record holds, so the resume goes
		// again, and the actor runs once its launcher serves a link of the activation that answer names.
		owner = r.resumeForActivation(ctx, owner)
		if owner.Activation == "" {
			return nil, owner, fmt.Errorf("resume actor %s (uid %s): its launcher serves a link of activation %q, and the record holds no activation after the resume sent again for it",
				owner.Name, owner.UID, link.ActivationUID)
		}
		serving, cancel := context.WithTimeout(ctx, launchBound)
		link, err = r.awaitActivation(serving, owner.UID, owner.Activation)
		cancel()
		if err != nil {
			return nil, owner, fmt.Errorf("wait for the launcher of actor %s in the activation %s its record holds: %w", owner.Name, owner.Activation, err)
		}
	}
	running, err := records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{})
	if err != nil {
		return nil, owner, fmt.Errorf("record actor %s running: %w", owner.Name, err)
	}
	return link, running, nil
}

// awaitActivation waits until the actor's launcher serves a link of activation, and returns it. An empty activation
// takes a link of any activation.
func (r *Runtime) awaitActivation(ctx context.Context, uid, activation string) (*launcherconn.Link, error) {
	for {
		link, err := r.links.Await(ctx, uid, uid)
		if err != nil {
			return nil, err
		}
		if activation == "" || link.ActivationUID == activation {
			return link, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the launcher of actor %s serves a link of activation %q, not %q: %w", uid, link.ActivationUID, activation, ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// resumeForActivation sends ResumeActor again for the owner's actor, whose launcher serves its link while the record
// holds no activation, or another one than the link's, and records what the answer says of the actor (recordAnswer). Agent Substrate answers the
// resume of an actor that runs with no error and the actor as it runs, its activation among it (Resumed false; the
// pinned fork's controlapi ResumeActor, and atefake's lifecycle.go). A refusal, no answer or an answer that names no
// activation leaves the record as it is, so each role's hello is still refused. The caller holds the actor's lock.
func (r *Runtime) resumeForActivation(ctx context.Context, owner Owner) Owner {
	ref := substrate.Ref{Atespace: owner.Atespace, Name: owner.Name, UID: owner.UID}
	var answered substrate.Actor
	err := r.resend(ctx, owner, "ResumeActor", func(ctx context.Context) error {
		actor, err := r.substrate.ResumeActor(ctx, ref)
		answered = actor
		return err
	})
	if err != nil {
		r.log.Warn("actor runtime: the resume sent again for the activation of an actor whose launcher serves its link is refused or unanswered; its roles' hellos stay refused",
			"actor", owner.Name, "uid", owner.UID, "error", err)
		return owner
	}
	recorded, err := r.recordAnswer(ctx, owner, answered)
	if err != nil {
		r.log.Warn("actor runtime: the activation the resume sent again answered cannot be recorded; the actor's roles' hellos stay refused",
			"actor", owner.Name, "uid", owner.UID, "error", err)
		return owner
	}
	if recorded.Activation == "" {
		r.log.Warn("actor runtime: the resume sent again for an actor whose launcher serves its link names no activation; its roles' hellos stay refused",
			"actor", owner.Name, "uid", owner.UID)
	}
	return recorded
}

// activationFor is the owner record of a role hello that found it holding no activation while the actor's launcher
// serves its link, as after a daemon restart that left a resume's answer unrecorded. One such hello at a time, and
// only while no spawn, stop, cleanup or transition holds the actor's lock, sends ResumeActor again and records the
// answer (resumeForActivation); the hellos that wait for it read the record it wrote. An actor whose record is not
// intended running, holds a transition, or has no open launcher link is not resumed: nothing says that it runs.
func (r *Runtime) activationFor(ctx context.Context, owner Owner) (Owner, error) {
	held, _ := r.activations.LoadOrStore(owner.UID, make(chan struct{}, 1))
	gate := held.(chan struct{})
	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return owner, ctx.Err()
	}
	defer func() { <-gate }()
	unlock, locked := r.tryLock(owner.Key)
	if locked {
		defer unlock()
	}
	current, ok, err := r.owners.ByUID(ctx, owner.UID)
	switch {
	case err != nil:
		return owner, err
	case !ok || current.Deleting() || current.Activation != "" || !locked:
		return current, nil
	}
	records, err := r.sleepRecords()
	if err != nil {
		return current, err
	}
	sleep, err := sleepOf(ctx, records, current.UID)
	if err != nil {
		return current, err
	}
	if sleep.Suspended || sleep.Transition != "" || sleep.Phase != "" {
		return current, nil
	}
	if link := r.links.Link(current.UID, current.UID); link == nil || link.Closed() {
		return current, nil
	}
	return r.resumeForActivation(ctx, current), nil
}

// endRescue ends the rescue that the owner's record holds once the removal of its pod is confirmed: the record then
// holds the actor suspended, as before the rescue. Until then it refuses, and the actor does not resume.
func (r *Runtime) endRescue(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep) (Owner, Sleep, error) {
	pod, ok := rescuePodOf(sleep.Transition)
	if !ok {
		return owner, sleep, fmt.Errorf("the record of actor %s holds the rescue %q, which names no rescue pod", owner.Name, sleep.Transition)
	}
	waits := fmt.Sprintf("actor %s waits for the removal of the rescue pod %s/%s, which may mount its work volume", owner.Name, actorrequests.RescueNamespace, pod)
	if r.rescue == nil || r.rescue.RemovePod == nil {
		return owner, sleep, fmt.Errorf("%s, and this daemon has no rescue set up (runtime.actors.operators) to remove it", waits)
	}
	settled, err := r.rescueSettled(sleep)
	if err != nil {
		return owner, sleep, fmt.Errorf("%s: %w", waits, err)
	}
	if wait := settled.Sub(r.now()); wait > 0 {
		if deadline, ok := ctx.Deadline(); ok && deadline.Before(settled) {
			return owner, sleep, fmt.Errorf("%s: a create of the pod may still commit until %s", waits, settled.UTC().Format(time.RFC3339))
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return owner, sleep, fmt.Errorf("%s: a create of the pod may still commit until %s: %w", waits, settled.UTC().Format(time.RFC3339), ctx.Err())
		case <-timer.C:
		}
	}
	gone, err := r.rescue.RemovePod(ctx, pod)
	switch {
	case err != nil:
		return owner, sleep, fmt.Errorf("%s: %w", waits, err)
	case !gone:
		return owner, sleep, errors.New(waits)
	}
	done := Sleep{Suspended: true, Deadline: sleep.Deadline}
	ended, err := records.RecordSleep(ctx, owner.UID, owner.Revision, done)
	if err != nil {
		return owner, sleep, fmt.Errorf("record the end of the rescue of actor %s: %w", owner.Name, err)
	}
	r.rescueCreates.Delete(sleep.Transition)
	return ended, done, nil
}

// rescueSettled is when no create of the pod of the rescue that sleep holds can still commit, so that a NotFound read
// taken from then on confirms the pod absent. This daemon knows it for a rescue it ran (rescueCreates): now, once the
// create answered or was refused, or rescueCreateSettled from the rescue's start when it got no answer. For another
// rescue, as one that a daemon before a restart ran, it is rescueCreateSettled from the time the record took the
// rescue (Sleep.Since), which is no earlier than the start that rescue's copy counted from.
func (r *Runtime) rescueSettled(sleep Sleep) (time.Time, error) {
	if known, ok := r.rescueCreates.Load(sleep.Transition); ok {
		return known.(time.Time), nil
	}
	if sleep.Since.IsZero() {
		return time.Time{}, errors.New("the record holds no time it took the rescue, so when no create of the pod can still commit is unknown")
	}
	return r.rescueCreateSettled(sleep.Since), nil
}

// rescueCreateTimeout is the server-side timeout each create of a rescue pod carries (Rescue.CreateTimeout).
func (r *Runtime) rescueCreateTimeout() time.Duration {
	if r.rescue != nil && r.rescue.CreateTimeout > 0 {
		return r.rescue.CreateTimeout
	}
	return actorrequests.RescueCreateTimeout
}

// rescueCreateSettled is when no create of a rescue pod whose copy counted from start can still commit: the copy sends
// the create only before start plus the create's server-side timeout (its send-by), the API server ends the create
// within that timeout of its arrival, and a third timeout covers the request's latency and the skew of the clocks.
func (r *Runtime) rescueCreateSettled(start time.Time) time.Time {
	return start.Add(3 * r.rescueCreateTimeout())
}

// recordAnswer writes what a lifecycle answer said of the owner's actor into its record (Answer): the UID of its
// activation, empty once the actor is suspended or crashed, the names of its volumes, and the WorkerPool of its worker.
// Agent Substrate names an actor's volumes at its first resume and keeps them until its delete, so an answer that
// names none keeps the volumes the record holds; an answer that names no worker, as a suspend's, keeps the pool of the
// last worker the actor ran on. The owner reads them from its record, never from Agent Substrate. A record that holds
// them already is not written.
func (r *Runtime) recordAnswer(ctx context.Context, owner Owner, actor substrate.Actor) (Owner, error) {
	answer := Answer{Activation: actor.ActivationUID, Volumes: actor.Volumes, WorkerPool: actor.WorkerPool}
	if len(answer.Volumes) == 0 {
		answer.Volumes = owner.Volumes
	}
	if answer.WorkerPool == "" {
		answer.WorkerPool = owner.WorkerPool
	}
	if owner.Activation == answer.Activation && slices.Equal(owner.Volumes, answer.Volumes) && owner.WorkerPool == answer.WorkerPool {
		return owner, nil
	}
	recorded, err := r.owners.RecordActor(ctx, owner.UID, owner.Revision, answer)
	if err != nil {
		return owner, fmt.Errorf("record what Agent Substrate answered of actor %s (uid %s): %w", owner.Name, owner.UID, err)
	}
	r.keep(recorded)
	return recorded, nil
}

// dropLinks ends the daemon's launcher links from the actor uid, its actor link and each role's, with the state they
// told. The actor's launchers connect again, on new links, once it resumes.
func (r *Runtime) dropLinks(uid string) {
	if link := r.links.Link(uid, uid); link != nil {
		link.Close()
	}
	for _, session := range r.launchers.Sessions() {
		if session.PodUID == uid {
			session.Close()
		}
	}
}

// ReplayTransitions finishes, once the daemon serves its worker endpoint and beside its other work, each create,
// delete and transition that an earlier daemon recorded and did not end: a create that got no response is sent
// again, with its recorded request ID, until Agent Substrate answers (createRecorded); the delete of a record
// intended deleted is sent again, guarded by the record's UID, until Agent Substrate answers, and the record closes
// once it succeeded or answered NotFound for that UID; a suspend or a resume is sent again until Agent Substrate
// answers; and a rescue ends once its pod's removal is confirmed. Each record takes its actor's lock and at most
// bound. A create, delete or transition left stays in its record, and is logged and returned; every later step of
// its actor settles it first.
func (r *Runtime) ReplayTransitions(ctx context.Context, bound time.Duration) error {
	records, err := r.sleepRecords()
	if err != nil {
		return err
	}
	owners, err := r.owners.List(ctx)
	if err != nil {
		return fmt.Errorf("read the owner records: %w", err)
	}
	var errs []error
	for _, owner := range owners {
		switch {
		case owner.UID != "" && owner.Deleting():
			if err := r.replayDelete(ctx, owner, bound); err != nil {
				r.log.Warn("actor runtime: a delete an earlier daemon recorded is not finished; the actor's next delete sends it again",
					"key", owner.Key, "actor", owner.Name, "uid", owner.UID, "error", err)
				errs = append(errs, err)
			}
		case owner.UID == "" && !owner.Deleting():
			if err := r.replayCreate(ctx, owner, bound); err != nil {
				r.log.Warn("actor runtime: a create an earlier daemon sent got no response; the actor's next step sends it again",
					"key", owner.Key, "actor", owner.Name, "requestID", owner.RequestID, "error", err)
				errs = append(errs, err)
			}
		}
	}
	sleeps, err := records.Sleeps(ctx)
	if err != nil {
		return errors.Join(append(errs, fmt.Errorf("read the transitions of the owner records: %w", err))...)
	}
	for _, sleep := range sleeps {
		if sleep.Sleep.Transition == "" {
			continue
		}
		if err := r.replay(ctx, records, sleep.Owner, bound); err != nil {
			r.log.Warn("actor runtime: a transition an earlier daemon recorded is not finished; the actor's next step finishes it",
				"key", sleep.Owner.Key, "actor", sleep.Owner.Name, "uid", sleep.Owner.UID, "transition", sleep.Sleep.Transition, "error", err)
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (r *Runtime) replay(ctx context.Context, records SleepRecords, owner Owner, bound time.Duration) error {
	defer r.lock(owner.Key)()
	current, ok, err := r.owners.ByUID(ctx, owner.UID)
	switch {
	case err != nil:
		return fmt.Errorf("read the owner record of actor %s: %w", owner.UID, err)
	case !ok || current.Deleting():
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	_, _, err = r.settle(bounded, records, current)
	return err
}

// replayCreate sends again, under the owner's key lock, the create of a live record that holds no UID. A create that
// Agent Substrate refuses closes the record with no actor, and is no error here: the owner's next spawn records a new
// name.
func (r *Runtime) replayCreate(ctx context.Context, owner Owner, bound time.Duration) error {
	defer r.lock(owner.Key)()
	current, ok, err := r.owners.Live(ctx, owner.Kind, owner.Key)
	switch {
	case err != nil:
		return fmt.Errorf("read the owner record of %s: %w", owner.Key, err)
	case !ok || current.Name != owner.Name || current.UID != "":
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	created, err := r.createRecorded(bounded, current)
	switch {
	case errors.Is(err, errCreateAborted):
		r.log.Info("actor runtime: a create an earlier daemon sent is refused; its record is closed with no actor",
			"key", owner.Key, "actor", owner.Name, "error", err)
		return nil
	case err != nil:
		return err
	}
	r.keep(created)
	return nil
}

// replayDelete sends again, under the owner's key lock, the delete of a live record intended deleted, guarded by the
// record's UID, until Agent Substrate answers, and closes the record once the delete succeeded or answered NotFound
// for that UID. The record was intended deleted before the earlier daemon sent DeleteActor, so that call may have
// started: only the same call again settles it.
func (r *Runtime) replayDelete(ctx context.Context, owner Owner, bound time.Duration) error {
	defer r.lock(owner.Key)()
	current, ok, err := r.owners.Live(ctx, owner.Kind, owner.Key)
	switch {
	case err != nil:
		return fmt.Errorf("read the owner record of %s: %w", owner.Key, err)
	case !ok || current.UID != owner.UID || !current.Deleting():
		// Closed meanwhile, as by a delete of the actor's own.
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	return r.finishDelete(bounded, current, true)
}
