package agentrun

import (
	"errors"
	"slices"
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
// ResultWaiting says that the end of a job, what the agent has to read about a cancelled call, the question
// about a task that the agent left open, or the controller's start, waits to go into the conversation; the jobs
// that a person's stop ended, which go in only before the next prompt, do not count. A result that waits
// after a person's stop counts until the journal can tell a
// person's stop from the controller's cancel; then such a result will not hold the actor. A result that only
// the program has (Job.Untold, as Codex gives the end of a subagent) counts until the model has read what the
// runner told of its job: the conversation has that text, and a turn that the model completed came after it.
// A turn that a person stopped does not count. The program then gives the model the result with its next
// input. A suspend that keeps the program's memory loses nothing of it; one that ends the program, as with
// Codex, loses that text, and the agent then gets one turn that names the job. The end of a command that such
// a subagent left running is an ordinary result, and counts until it goes in. WorkOwed says that the runner
// owes a turn after one that failed, was interrupted, or was cancelled because a call in it did not end: a
// new try, or the rest of the work. InputSinceClose says that since the close something asked for a turn: a
// client's new message, a request on the agent's socket, the end of a job that goes in as its result, the
// death of the program behind the adapter, a new try, interrupted or cancelled work, a compaction, or a turn
// of the program's own.
type Admission struct {
	Closed          bool
	TurnOpen        bool
	JobsRunning     bool
	ResultWaiting   bool
	WorkOwed        bool
	InputSinceClose bool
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

func (r *runner) admission(change func()) Admission {
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
	return Admission{
		Closed:          r.gate.closed,
		TurnOpen:        !r.free(),
		JobsRunning:     len(r.running) > 0 || r.program.Busy(),
		ResultWaiting:   slices.ContainsFunc(r.items, func(it *item) bool { return !it.quiet && !(it.told && it.read) }),
		WorkOwed:        r.owes() || r.triesAgain(),
		InputSinceClose: r.gate.input,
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
