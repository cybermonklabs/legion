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
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The phases of a transition that the owner record holds. Each is recorded before its step starts. The owner finishes
// a recorded transition before the actor's next one, under the actor's lock, and at the daemon's start (settle,
// ReplayTransitions): a call that may have started is sent again until Agent Substrate answers it.
const (
	// SleepClosing: a quiet suspend closes the turn admission of the actor's agents and releases their roles and
	// registration, under the actor's lock. A settle of a record left in it aborts the suspend: the actor runs, and
	// the agents that Opens names owe an open (SleepOpening).
	SleepClosing = "closing"
	// SleepSuspending: the daemon calls SuspendActor.
	SleepSuspending = "suspending"
	// SleepResuming: the daemon calls ResumeActor, and waits until the actor's launcher serves its link.
	SleepResuming = "resuming"
	// SleepRescuing: a rescue pod, which the transition names, may mount the suspended actor's work volume. The actor
	// resumes only once the pod's removal is confirmed.
	SleepRescuing = "rescuing"
	// SleepOpening: the actor runs, after a resume or an aborted suspend, and each agent that Opens names owes an open
	// of its turn admission, which also starts the programs beside it again. The record says that the actor runs only
	// once each launcher has confirmed its open.
	SleepOpening = "opening"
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
	// Opens names the agents (their claim tokens) whose turn admission a quiet suspend closed and whose roles it
	// released. The record keeps them from the close through the sleep, and each owes an open once the actor runs
	// again (SleepOpening).
	Opens []string
	// ResumeOwed says that a wake came while the actor was intended suspended or in a transition: the owner resumes
	// the actor once the transition ends, if it sleeps then. The daemon writes it in the wake's own transaction.
	ResumeOwed bool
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
	case sleep.Phase == SleepClosing:
		return r.abort(ctx, records, owner, sleep)
	case sleep.Phase == SleepOpening:
		return r.open(ctx, records, owner, sleep)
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
// suspended, and then holds the actor suspended, with the opens its agents owe and a resume that a wake owes. A
// refusal aborts: the actor runs, and the record says so once its agents' opens are confirmed (abort).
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
		running, now, abortErr := r.abort(ctx, records, owner, sleep)
		if abortErr != nil {
			return running, now, errors.Join(refused, abortErr)
		}
		return running, now, refused
	}
	r.dropLinks(owner.UID)
	var done Sleep
	suspended, err := r.inTransition(ctx, records, owner, sleep, func(owner Owner, now Sleep) (Owner, error) {
		owner, err := r.recordAnswer(ctx, owner, answered)
		if err != nil {
			return owner, err
		}
		done = Sleep{Suspended: true, Deadline: now.Deadline, Opens: now.Opens, ResumeOwed: now.ResumeOwed}
		recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, done)
		if err != nil {
			return owner, fmt.Errorf("record actor %s suspended: %w", owner.Name, err)
		}
		return recorded, nil
	})
	if err != nil {
		return suspended, sleep, err
	}
	return suspended, done, nil
}

// abort ends a transition whose actor runs: a quiet suspend called off before its call, a closing that a settle
// finds, or a suspend that Agent Substrate refused. The agents that the transition closed (Opens) owe an open, so the
// record takes the phase opening with them and says that the actor runs once each launcher has confirmed it (open).
// A resume that a wake owed is not owed any more: the actor runs.
func (r *Runtime) abort(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep) (Owner, Sleep, error) {
	next := Sleep{}
	if len(sleep.Opens) > 0 {
		next = Sleep{Transition: sleep.Transition, Phase: SleepOpening, Opens: sleep.Opens}
	}
	recorded, err := r.inTransition(ctx, records, owner, sleep, func(owner Owner, _ Sleep) (Owner, error) {
		return records.RecordSleep(ctx, owner.UID, owner.Revision, next)
	})
	if err != nil {
		return recorded, sleep, fmt.Errorf("record that actor %s runs again: %w", owner.Name, err)
	}
	if next.Phase != SleepOpening {
		return recorded, next, nil
	}
	return r.open(ctx, records, recorded, next)
}

// open sends each open that the record owes (Opens) until the agent's launcher confirms it, and then records that the
// actor runs. A ctx that ends first leaves the record in the phase opening, so the next settle sends the opens again.
func (r *Runtime) open(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep) (Owner, Sleep, error) {
	for _, token := range sleep.Opens {
		if err := r.openAgent(ctx, owner, claim.Token(token)); err != nil {
			return owner, sleep, err
		}
	}
	running, err := r.inTransition(ctx, records, owner, sleep, func(owner Owner, _ Sleep) (Owner, error) {
		return records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{})
	})
	if err != nil {
		return running, sleep, fmt.Errorf("record actor %s running after its opens: %w", owner.Name, err)
	}
	return running, Sleep{}, nil
}

// openBound bounds one open of an agent's turn admission.
const openBound = 2 * time.Minute

// openAgent opens the turn admission of the agent token in the owner's actor, and tries again until its launcher
// confirms the open or ctx ends. A launcher that runs no agent, or whose agent run does not take admission orders,
// has no gate to open: a new run starts with its gate open, and a launcher that does not take the release was never
// closed by a suspend. A launcher that is not connected yet, as after a resume, is waited for.
func (r *Runtime) openAgent(ctx context.Context, owner Owner, token claim.Token) error {
	for failures := 0; ; failures++ {
		err := r.openOnce(ctx, owner.UID, token)
		if err == nil {
			return nil
		}
		wait := min(time.Second<<min(failures, 5), suspendRetryLongest)
		r.log.Info("actor runtime: the open of an agent's turn admission is not confirmed yet; it goes again",
			"actor", owner.Name, "uid", owner.UID, "agent", token, "in", wait, "error", err)
		select {
		case <-ctx.Done():
			return fmt.Errorf("open the turn admission of %s in actor %s: %w", token, owner.Name, errors.Join(errNoAnswer, ctx.Err(), err))
		case <-time.After(wait):
		}
	}
}

func (r *Runtime) openOnce(ctx context.Context, uid string, token claim.Token) error {
	state, connected := r.launchers.State(token, uid)
	switch {
	case !connected:
		return fmt.Errorf("the launcher of %s is not connected", token)
	case state.Child == nil || state.Child.Generation == 0:
		return nil
	}
	bounded, cancel := context.WithTimeout(ctx, openBound)
	defer cancel()
	_, err := r.launchers.Agents().AgentAdmission(bounded, token, uid, state.Child.Generation, shimwire.AdmissionOpOpen)
	if errors.Is(err, runtime.ErrOrderNotTaken) {
		return nil
	}
	return err
}

// inTransition runs write on the owner's record, and once more on the record read anew when the record changed since
// it was read (ErrOwnerChanged) and still holds the same transition in the same phase: a wake's OweActorResume changes
// only whether a resume is owed, and the revision. write gets the record and what it holds of a suspend.
func (r *Runtime) inTransition(ctx context.Context, records SleepRecords, owner Owner, sleep Sleep, write func(Owner, Sleep) (Owner, error)) (Owner, error) {
	for attempt := 1; ; attempt++ {
		written, err := write(owner, sleep)
		if err == nil || !errors.Is(err, ErrOwnerChanged) || attempt == 3 {
			return written, err
		}
		current, ok, readErr := r.owners.ByUID(ctx, owner.UID)
		if readErr != nil || !ok || current.Deleting() {
			return written, errors.Join(err, readErr)
		}
		now, readErr := sleepOf(ctx, records, owner.UID)
		if readErr != nil {
			return written, errors.Join(err, readErr)
		}
		if now.Transition != sleep.Transition || now.Phase != sleep.Phase || now.Suspended != sleep.Suspended {
			return written, err
		}
		owner, sleep = current, now
	}
}

// resume resumes the owner's actor and returns the launcher link that its connection serves. The record takes the
// resume before the call, unless prior is that record already; the call goes until Agent Substrate answers; the
// record takes what the answer said of the actor (recordAnswer), its new activation and its volumes, before the
// launcher's link; a link that comes while the record holds no activation, as after a refused resume of an actor that
// ran already, has the resume sent again for it (resumeForActivation); and the record says the actor runs only once its
// launcher serves the link and each agent that a quiet suspend closed (Opens) has confirmed its open (SleepOpening). A
// resume of an actor that runs can be refused while its launcher reconnects, so a refusal counts only when no link
// comes within launchBound: the transition then ends, and the record holds what prior held, also a resume that a wake
// owes. A launcher that does not connect after a resume leaves the transition recorded, so the next settle sends the
// resume again. A wake that writes the record during the call changes only its revision and the resume it owes, so
// each write reads the record again then (inTransition).
func (r *Runtime) resume(ctx context.Context, records SleepRecords, owner Owner, prior Sleep) (*launcherconn.Link, Owner, error) {
	resuming := prior
	if prior.Phase != SleepResuming {
		resuming = Sleep{Transition: transitionID("resume"), Phase: SleepResuming, Opens: prior.Opens}
		recorded, err := r.inTransition(ctx, records, owner, prior, func(owner Owner, now Sleep) (Owner, error) {
			prior = now
			return records.RecordSleep(ctx, owner.UID, owner.Revision, resuming)
		})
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
		recorded, err := r.inTransition(ctx, records, owner, resuming, func(owner Owner, _ Sleep) (Owner, error) {
			return r.recordAnswer(ctx, owner, answered)
		})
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
	link, err := r.links.Await(wait, owner.UID, owner.UID)
	switch {
	case err != nil && resumeErr == nil:
		return nil, owner, fmt.Errorf("wait for the launcher of actor %s: %w", owner.Name, err)
	case err != nil:
		refused := fmt.Errorf("resume actor %s (uid %s): %w: %w", owner.Name, owner.UID, actorrequests.ErrRefused, resumeErr)
		back := Sleep{Suspended: prior.Suspended, Deadline: prior.Deadline, Opens: prior.Opens, ResumeOwed: prior.ResumeOwed}
		ended, recordErr := r.inTransition(ctx, records, owner, resuming, func(owner Owner, _ Sleep) (Owner, error) {
			return records.RecordSleep(ctx, owner.UID, owner.Revision, back)
		})
		if recordErr != nil {
			return nil, owner, errors.Join(refused, fmt.Errorf("record the end of the resume of actor %s: %w", owner.Name, recordErr))
		}
		return nil, ended, refused
	}
	if owner.Activation == "" {
		// The link came with no activation in the record, as after a refused resume of an actor that ran already:
		// each role's hello is admitted only in the activation the record holds, so the resume goes again.
		owner = r.resumeForActivation(ctx, owner)
	}
	if len(resuming.Opens) > 0 {
		opening := Sleep{Transition: resuming.Transition, Phase: SleepOpening, Opens: resuming.Opens}
		recorded, err := r.inTransition(ctx, records, owner, resuming, func(owner Owner, _ Sleep) (Owner, error) {
			return records.RecordSleep(ctx, owner.UID, owner.Revision, opening)
		})
		if err != nil {
			return nil, owner, fmt.Errorf("record the opens that the agents of actor %s owe: %w", owner.Name, err)
		}
		running, _, err := r.open(ctx, records, recorded, opening)
		if err != nil {
			return nil, running, err
		}
		return link, running, nil
	}
	running, err := r.inTransition(ctx, records, owner, resuming, func(owner Owner, _ Sleep) (Owner, error) {
		return records.RecordSleep(ctx, owner.UID, owner.Revision, Sleep{})
	})
	if err != nil {
		return nil, owner, fmt.Errorf("record actor %s running: %w", owner.Name, err)
	}
	return link, running, nil
}

// resumeForActivation sends ResumeActor again for the owner's actor, whose launcher serves its link while the record
// holds no activation, and records what the answer says of the actor (recordAnswer). Agent Substrate answers the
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
	gone, err := r.rescue.RemovePod(ctx, pod)
	switch {
	case err != nil:
		return owner, sleep, fmt.Errorf("%s: %w", waits, err)
	case !gone:
		return owner, sleep, errors.New(waits)
	}
	var done Sleep
	ended, err := r.inTransition(ctx, records, owner, sleep, func(owner Owner, now Sleep) (Owner, error) {
		done = Sleep{Suspended: true, Deadline: now.Deadline, Opens: now.Opens, ResumeOwed: now.ResumeOwed}
		return records.RecordSleep(ctx, owner.UID, owner.Revision, done)
	})
	if err != nil {
		return owner, sleep, fmt.Errorf("record the end of the rescue of actor %s: %w", owner.Name, err)
	}
	return ended, done, nil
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

// ReplayTransitions finishes, at the daemon's start, each create and each transition that an earlier daemon recorded
// and did not end: a create that got no response is sent again, with its recorded request ID, until Agent Substrate
// answers (createRecorded); a suspend or a resume is sent again until Agent Substrate answers; and a rescue ends once
// its pod's removal is confirmed. Each record takes its actor's lock and at most bound. A create or a transition left
// is logged and returned; every later step of its actor settles it first.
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
		if owner.UID != "" || owner.Deleting() {
			continue
		}
		if err := r.replayCreate(ctx, owner, bound); err != nil {
			r.log.Warn("actor runtime: a create an earlier daemon sent got no response; the actor's next step sends it again",
				"key", owner.Key, "actor", owner.Name, "requestID", owner.RequestID, "error", err)
			errs = append(errs, err)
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
