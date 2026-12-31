package agentrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

var (
	// ErrAdmissionClosed refuses the start of a turn while turn admission is closed. What asked for the
	// turn keeps it: a request on the agent's socket gets no answer and asks again, an item or a new try
	// waits, and a client's message is refused with acphub.AdmissionClosed, so that its client sends it
	// again.
	ErrAdmissionClosed = errors.New("turn admission is closed")
	// ErrAdmissionUnknown says that the runner cannot read a part of its Admission.
	ErrAdmissionUnknown = errors.New("a part of the admission is not known")
)

// Admission is what the runner says of its turn admission and of what runs.
//
// TurnRuns says that a turn runs that the runner started. ProgramTurnRuns says that a turn runs, or waits
// for the journal, that the program started by itself (journal.KindProgram); the runner cannot refuse
// such a turn, only stop it. BackgroundJobs counts the program's jobs that run on after their turn.
// DeclaredWaits counts the agent's saved waits for a job of its own whose wake has not come.
// InputSinceClose says that since the close something asked for a turn: a client's message, a request
// on the agent's socket, the end of a job, a new try, interrupted work, a compaction, or a turn of the
// program's own.
type Admission struct {
	Closed          bool
	TurnRuns        bool
	ProgramTurnRuns bool
	BackgroundJobs  int
	DeclaredWaits   int
	InputSinceClose bool
}

// TurnAdmission is the gate of the turns of a running agent. Legion's daemon closes it before it suspends
// the agent's actor, and opens it after the resume, or when it calls the suspend off.
//
// While it is closed no turn starts, no client's message goes in, and nothing is steered into the turn
// that runs. Each input stays where it is, and goes in after OpenAdmission in the order that it has now.
// A turn that runs at the close runs on, and the Admission says so. CloseAdmission, OpenAdmission and
// AdmissionStatus return the Admission after their change. An error (ErrAdmissionUnknown) says only that
// a part of the Admission is not known; the change is made all the same.
//
// CheckAdmission is for the handler of input that would go into the conversation or run something in the
// agent, such as a client's message, a side question or a person's command: it returns
// ErrAdmissionClosed while admission is closed, and notes that input came, so the handler refuses the
// input (a client with acphub.AdmissionClosed); it returns nil while admission is open.
type TurnAdmission interface {
	CloseAdmission() (Admission, error)
	OpenAdmission() (Admission, error)
	AdmissionStatus() (Admission, error)
	CheckAdmission() error
}

// gate is the runner's turn admission, under r.mu. input says that something asked for a turn since the
// close.
type gate struct {
	closed bool
	input  bool
}

func (r *runner) CloseAdmission() (Admission, error) {
	return r.admission(func() { r.gate.closed = true })
}

func (r *runner) OpenAdmission() (Admission, error) {
	return r.admission(func() {
		r.gate = gate{}
		for _, it := range r.items {
			it.held = false
		}
		r.notify()
	})
}

func (r *runner) AdmissionStatus() (Admission, error) {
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

func (r *runner) admission(change func()) (Admission, error) {
	r.mu.Lock()
	change()
	r.mu.Unlock()
	waits, err := r.declaredWaits(time.Now())
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.turn
	return Admission{
		Closed:          r.gate.closed,
		TurnRuns:        t != nil && t.kind != journal.KindProgram,
		ProgramTurnRuns: (t != nil && t.kind == journal.KindProgram) || len(r.queue) > 0,
		BackgroundJobs:  len(r.program.Background()),
		DeclaredWaits:   waits,
		InputSinceClose: r.gate.input,
	}, err
}

// admits says whether a turn may start now. While admission is closed it notes that input came, since
// only input asks for a turn. The runner holds r.mu.
func (r *runner) admits() bool {
	r.came()
	return !r.gate.closed
}

// came notes input that came while admission is closed. The runner holds r.mu.
func (r *runner) came() {
	if r.gate.closed {
		r.gate.input = true
	}
}

// holds keeps an item back while admission is closed. OpenAdmission lets it go.
func (r *runner) holds(it *item) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.admits() {
		return false
	}
	it.held = true
	return true
}

// declaredWaits counts the saved waits of the agent for a job of its own whose wake has not come. The
// file of a wait goes once the wait is answered and given and the end of its turn is confirmed, so it
// counts only the waits that the launcher still holds.
func (r *runner) declaredWaits(now time.Time) (int, error) {
	saved, all := r.savedRequests()
	if !all {
		return 0, fmt.Errorf("%w: the saved waits cannot all be read", ErrAdmissionUnknown)
	}
	waits := 0
	for _, request := range saved {
		wait, ok := request.request.(launcherwire.SavedWait)
		if !ok {
			continue
		}
		var body launcherwire.WaitBody
		if err := json.Unmarshal([]byte(wait.Body), &body); err != nil {
			return 0, fmt.Errorf("%w: the saved wait %s cannot be read: %w", ErrAdmissionUnknown, request.key, err)
		}
		if body.OwnJob && body.WakeAt.After(now) {
			waits++
		}
	}
	return waits, nil
}
