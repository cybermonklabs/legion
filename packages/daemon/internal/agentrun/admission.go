package agentrun

import (
	"errors"

	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

// ErrAdmissionClosed refuses the start of a turn while turn admission is closed. What asked for the
// turn keeps it: a request on the agent's socket gets no answer and asks again, an item or a new try
// waits, and a client's message is refused with acphub.AdmissionClosed, so that its client sends it
// again.
var ErrAdmissionClosed = errors.New("turn admission is closed")

// Admission is what the runner says of its turn admission and of what runs.
//
// TurnRuns says that a turn runs that the runner started. ProgramTurnRuns says that a turn runs, or waits
// for the journal, that the program started by itself (journal.KindProgram); the runner cannot refuse
// such a turn, only stop it. BackgroundJobs counts the program's jobs that run on after their turn, as
// Program.Jobs counts them. InputSinceClose says that since the close something asked for a turn: a
// client's new message, a request on the agent's socket, the end of a job, a new try, interrupted work,
// a compaction, or a turn of the program's own.
type Admission struct {
	Closed          bool
	TurnRuns        bool
	ProgramTurnRuns bool
	BackgroundJobs  int
	InputSinceClose bool
}

// TurnAdmission is the gate of the turns of a running agent. Legion's daemon closes it before it suspends
// the agent's actor, and opens it after the resume, or when it calls the suspend off.
//
// While it is closed no turn starts, no new message of a client goes in, and nothing is steered into the
// turn that runs. A turn that runs at the close runs on, and a stop still ends it. A message that went in
// before the close gets the answer it would get while the gate is open. Nothing that waits is lost: the
// items, the new try, the interrupted work and the turn for a message that the last turn did not read go
// on at the open, and a request on the agent's socket and a client's message go in when they are asked
// for again, each after its own wait. CloseAdmission, OpenAdmission and AdmissionStatus return
// the Admission after their change.
//
// CheckAdmission is for the handler of input that would go into the conversation or run something in the
// agent, such as a client's message, a side question or a person's command: it returns
// ErrAdmissionClosed while admission is closed, and notes that input came, so the handler refuses the
// input (a client with acphub.AdmissionClosed); it returns nil while admission is open.
type TurnAdmission interface {
	CloseAdmission() Admission
	OpenAdmission() Admission
	AdmissionStatus() Admission
	CheckAdmission() error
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

func (r *runner) CheckAdmission() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.admits() {
		return ErrAdmissionClosed
	}
	return nil
}

func (r *runner) admission(change func()) Admission {
	r.reading.Lock()
	defer r.reading.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	change()
	t := r.turn
	return Admission{
		Closed:          r.gate.closed,
		TurnRuns:        t != nil && t.kind != journal.KindProgram,
		ProgramTurnRuns: (t != nil && t.kind == journal.KindProgram) || len(r.queue) > 0,
		BackgroundJobs:  r.program.Jobs(),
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

func (r *runner) untilOpen() {
	for {
		r.mu.Lock()
		open, changed := !r.gate.closed, r.changed
		r.mu.Unlock()
		if open {
			return
		}
		select {
		case <-changed:
		case <-r.life.Done():
			return
		}
	}
}
