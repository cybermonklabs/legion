package agentrun

import (
	"errors"
	"slices"
	"time"
)

// ErrAdmissionClosed refuses the start of a turn while turn admission is closed. What asked for the
// turn keeps it: a request on the agent's socket gets no answer and asks again, an item or a new try
// waits, and a client's message is refused with acphub.AdmissionClosed, so that its client sends it
// again.
var ErrAdmissionClosed = errors.New("turn admission is closed")

// Admission is what the runner says of its turn admission, and of what the agent has to do.
//
// TurnOpen says that a turn runs or waits for the journal: one that the runner started, or one that the
// program started by itself (journal.KindProgram), which the runner cannot refuse, only stop. JobsRunning
// says that a background job of the program runs: one that Program.Background gives, also one with Blocks,
// whose end no Signal has told yet, or one that only Program.Busy says runs. For Claude Code a job that ended
// counts until the model has its result, and the end of a task that Claude Code told counts until its next idle.
// It also says that the program died with jobs whose end the runner has not yet turned into an item: between the
// death and that item the jobs are in neither. ResultWaiting says that the end of a job, what the agent has to read
// about a cancelled call, or the question about a task that the agent left open, waits to go into the
// conversation; the jobs
// that a person's stop ended, which go in only before the next prompt, do not count. A result that waits
// after a person's stop counts until the journal can tell a
// person's stop from the controller's cancel; then such a result will not hold the actor. A result that only
// the program has (Job.Untold, as Codex gives the end of a subagent) counts until the model has read what the
// runner told of its job: the conversation has that text, and a turn that the model completed came after it.
// A turn that a person stopped does not count. The program then gives the model the result with its next
// input. A suspend that keeps the program's memory loses nothing of it; one that ends the program, as with
// Codex, loses that text, and the agent then gets one turn that names the job. The end of a command that such
// a subagent left running is an ordinary result, and counts until it goes in. WorkOwed says that the runner
// owes a turn: a new try or the rest of the work after a turn that failed, was interrupted, or was cancelled
// because a call in it did not end, or a turn for a message that went in and that the model has not read
// (Journal.Unread) once no turn runs, which Envoy has already settled, so that nothing else wakes the agent for
// it. While a turn runs, that turn may still read it, and TurnOpen holds the actor.
// InputSinceClose says that since the close something asked for a turn: a client's new message, a request
// on the agent's socket, the end of a job that goes in as its result, the death of the program behind the
// adapter, a new try, interrupted or cancelled work, a compaction, or a turn of the program's own.
//
// EndsUnsent, WaitsUnsent and ReportsUnsent say what the runner still has to send out of the actor, which
// nothing sends while the actor is suspended: the end of a turn that the daemon has not confirmed, and a
// declared wait or a report saved on the disk that Dispatch has not answered. A saved wait that no longer
// counts (its time passed, a later request of its launch is saved, its launch is not the agent's, or the agent
// has worked in a later turn) and a report of an earlier launch do not count. When the runner cannot read every
// saved request, it says that both may wait.
//
// OwnJobWait says that a declared wait for the agent's own job stands on the disk, answered or not: its time has
// not passed, nothing later of its launch is saved, its launch is the agent's, and Dispatch did not refuse it. It
// holds the actor from the moment the agent saves the wait, before the daemon's own read of Dispatch has seen it.
// It holds until the daemon has what makes Dispatch end the wait before its time (endedEarly), also after the agent
// has worked in a later turn and the launcher sends the wait no more, and the daemon's read of Dispatch holds the
// actor from then until Dispatch has ended it. EarliestDeadline is the earliest wake time of the declared waits that
// stand and that Dispatch does not end early, and zero when none has one. When the runner cannot read every saved
// request, OwnJobWait is true.
type Admission struct {
	Closed           bool
	TurnOpen         bool
	JobsRunning      bool
	ResultWaiting    bool
	WorkOwed         bool
	InputSinceClose  bool
	EndsUnsent       bool
	WaitsUnsent      bool
	ReportsUnsent    bool
	OwnJobWait       bool
	EarliestDeadline time.Time
}

// TurnAdmission is the gate of the turns of a running agent. Legion's daemon closes it before it suspends
// the agent's actor, and opens it after the resume, or when it calls the suspend off.
//
// While it is closed the runner starts no turn, no new message of a client goes in, and nothing is steered
// into the turn that runs. A turn that the program starts by itself still starts, and counts as input since
// the close. A turn that runs at the close runs on, and a stop still ends it. A message that went in
// before the close gets the answer it would get while the gate is open. Nothing that waits is lost: the
// items, the new try, the interrupted work and the turn for a message that the last turn did not read go
// on at the open, and a request on the agent's socket and a client's message go in when they are asked
// for again, each after its own wait. CloseAdmission, OpenAdmission and AdmissionStatus return
// the Admission after their change.
type TurnAdmission interface {
	CloseAdmission() Admission
	OpenAdmission() Admission
	AdmissionStatus() Admission
}

type gate struct {
	closed bool
	input  bool
}

func (r *runner) CloseAdmission() Admission {
	return r.admission(func() { r.gate.closed = true })
}

func (r *runner) OpenAdmission() Admission {
	return r.admission(func() {
		r.gate = gate{}
		for _, it := range r.items {
			it.held = false
		}
		r.notify()
	})
}

func (r *runner) AdmissionStatus() Admission {
	return r.admission(func() {})
}

// savedHolds is what the saved requests hold back from a suspend.
type savedHolds struct {
	waits, reports, ownJob bool
	deadline               time.Time
}

// savedHolds reads the saved requests: a declared wait or a report that Dispatch has not answered, a wait for the
// agent's own job that stands, and the earliest wake time of the waits that stand. A wait that Dispatch ends before its
// time (endedEarly) holds nothing. When the runner cannot read every saved request, each of the first three may hold.
func (r *runner) savedHolds() savedHolds {
	requests, all := r.savedRequests()
	holds := func(s savedRequest) bool { return s.stands() && !r.endedEarly(s.key) }
	held := savedHolds{
		waits:   !all || slices.ContainsFunc(requests, func(s savedRequest) bool { return s.wait() && s.unsent() }),
		reports: !all || slices.ContainsFunc(requests, func(s savedRequest) bool { return s.report() && s.unsent() }),
		ownJob:  !all || slices.ContainsFunc(requests, func(s savedRequest) bool { return holds(s) && s.ownJob }),
	}
	for _, s := range requests {
		if holds(s) && !s.wakeAt.IsZero() && (held.deadline.IsZero() || s.wakeAt.Before(held.deadline)) {
			held.deadline = s.wakeAt
		}
	}
	return held
}

// runWork is the run's work outside a turn: a job that runs, also one of the program's own or of a program that
// died, a result that the model has not read, and work that the runner owes.
type runWork struct{ jobs, result, owed bool }

// workNow reads the run's work outside a turn. r.mu is held.
func (r *runner) workNow() runWork {
	_, unread := r.journal.Unread()
	return runWork{
		jobs:   len(r.running) > 0 || r.program != nil && r.program.Busy() || r.dead,
		result: slices.ContainsFunc(r.items, func(it *item) bool { return !it.quiet && !(it.told && it.read) }),
		owed:   r.owes() || r.triesAgain() || unread && r.free(),
	}
}

func (r *runner) admission(change func()) Admission {
	held := r.savedHolds()
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
	work := r.workNow()
	return Admission{
		Closed:           r.gate.closed,
		TurnOpen:         !r.free(),
		JobsRunning:      work.jobs,
		ResultWaiting:    work.result,
		WorkOwed:         work.owed,
		InputSinceClose:  r.gate.input,
		EndsUnsent:       len(r.journal.Unconfirmed()) > 0,
		WaitsUnsent:      held.waits,
		ReportsUnsent:    held.reports,
		OwnJobWait:       held.ownJob,
		EarliestDeadline: held.deadline,
	}
}

func (r *runner) admits() bool {
	r.came()
	return !r.gate.closed
}

func (r *runner) came() {
	if r.gate.closed {
		r.gate.input = true
	}
}

func (r *runner) holds(it *item) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.admits() {
		return false
	}
	it.held = true
	return true
}
