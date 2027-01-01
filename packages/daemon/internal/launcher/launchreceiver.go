package launcher

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
)

// launchReceiver is one reporting generation's receive end, which the launcher alone reads. It reads
// the stream in order from after the generation is published until the generation ends. It holds the
// slot it accepts and every later report's descriptor until then, and closes every other descriptor.
type launchReceiver struct {
	generation uint64
	file       *os.File
	// started is the process the launcher started: the controller's shim itself where direct, or
	// role-init, whose child the shim is.
	started int
	direct  bool
	gate    func(generation uint64)
	// taken, where set, runs after each packet read, before the packet is taken.
	taken func(generation uint64, kind launchreport.Kind)
	// state is the generation's decision, which every packet after the slot goes to in order.
	state *launchState

	mu       sync.Mutex
	slot     *launchreport.Message
	later    reportNotes[launchreport.Kind]
	refused  reportNotes[string]
	ended    error
	running  bool
	closed   bool
	done     chan struct{}
	stopping chan struct{}
}

func newLaunchReceiver(generation uint64, file *os.File, started int, direct bool, gate func(uint64), state *launchState) *launchReceiver {
	return &launchReceiver{generation: generation, file: file, started: started, direct: direct, gate: gate, state: state,
		done: make(chan struct{}), stopping: make(chan struct{})}
}

// start begins reading once the generation is published.
func (r *launchReceiver) start() {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.running {
		return
	}
	r.running = true
	go r.run()
}

func (r *launchReceiver) run() {
	defer close(r.done)
	if r.gate != nil {
		r.gate(r.generation)
	}
	for {
		select {
		case <-r.stopping:
			r.end(errors.New("the generation ended"))
			return
		default:
		}
		message, err := launchreport.Receive(r.file, time.Time{})
		if err != nil {
			select {
			case <-r.stopping:
				r.end(errors.New("the generation ended"))
				return
			default:
			}
			if errors.Is(err, launchreport.ErrInvalidMessage) {
				r.refuse(message, err)
				continue
			}
			r.end(err)
			return
		}
		if r.taken != nil {
			r.taken(r.generation, message.Kind)
		}
		r.take(message)
	}
}

func (r *launchReceiver) end(err error) {
	r.mu.Lock()
	first := r.ended == nil
	if first {
		r.ended = err
	}
	r.mu.Unlock()
	if first {
		r.state.end(err.Error())
	}
}

func (r *launchReceiver) refuse(message launchreport.Message, err error) {
	r.mu.Lock()
	r.refused.add(fmt.Sprintf("kind %d from pid %d: %v", message.Kind, message.Sender.PID, err))
	accepted := r.slot != nil
	r.mu.Unlock()
	if accepted && r.state != nil {
		r.state.invalid(message, err)
		return
	}
	if message.Process != nil {
		_ = message.Process.Close()
	}
}

// take keeps a report in order. A slot must come once, from the generation's shim, and name a live
// child of it. Every later phase goes to the generation's state, in order, which owns its descriptor.
func (r *launchReceiver) take(message launchreport.Message) {
	if message.Kind != launchreport.Slot {
		r.mu.Lock()
		if r.slot == nil {
			r.refused.add(fmt.Sprintf("kind %d from pid %d before any slot", message.Kind, message.Sender.PID))
			r.mu.Unlock()
			if message.Process != nil {
				_ = message.Process.Close()
			}
			return
		}
		r.later.add(message.Kind)
		r.mu.Unlock()
		if r.state != nil {
			r.state.observe(message)
		} else if message.Process != nil {
			_ = message.Process.Close()
		}
		return
	}
	r.mu.Lock()
	second := r.slot != nil
	r.mu.Unlock()
	if second {
		r.refuseSlot(message, errors.New("a second slot"))
		return
	}
	identity, err := r.checkSlot(message)
	if err != nil {
		r.refuseSlot(message, err)
		return
	}
	r.mu.Lock()
	r.slot = &message
	r.mu.Unlock()
	r.state.setSlot(message.Process, identity.PID)
}

// refuseSlot refuses a slot packet, which never reaches the state.
func (r *launchReceiver) refuseSlot(message launchreport.Message, err error) {
	if message.Process != nil {
		_ = message.Process.Close()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused.add(fmt.Sprintf("kind %d from pid %d: %v", message.Kind, message.Sender.PID, err))
}

// checkSlot requires the kernel's sender to be the generation's shim and the descriptor to name a
// live direct child of it, whose number in the sender's view is the one the slot names.
func (r *launchReceiver) checkSlot(message launchreport.Message) (launchreport.ProcessIdentity, error) {
	sender := message.Sender.PID
	if r.direct {
		if sender != r.started {
			return launchreport.ProcessIdentity{}, fmt.Errorf("pid %d sent the slot, and the generation's shim is pid %d", sender, r.started)
		}
	} else {
		_, parent, _, _, ok, err := readStat("/proc", sender)
		if err != nil || !ok || parent != r.started {
			return launchreport.ProcessIdentity{}, fmt.Errorf("pid %d sent the slot, and it is no child of role-init %d", sender, r.started)
		}
	}
	identity, err := launchreport.ReportedChild(message)
	if err != nil {
		return launchreport.ProcessIdentity{}, fmt.Errorf("the slot names pid %d in its sender's view, and its descriptor names no such live child of pid %d: %w",
			message.Value, sender, err)
	}
	return identity, nil
}

// reported returns the accepted slot's sender and slot identity, the kinds read after it, and the
// refusals so far, each list bounded by maxReportNotes.
func (r *launchReceiver) reported() (slot *launchreport.Message, later []launchreport.Kind, refused []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.slot, slices.Clone(r.later.first), slices.Clone(r.refused.first)
}

// close ends the receiver: it stops the read, joins the reader, then closes the receive end and every
// held descriptor. It runs on every end of the generation, once the generation is retired.
func (r *launchReceiver) close() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	running := r.running
	close(r.stopping)
	r.mu.Unlock()
	_ = r.file.Close()
	if running {
		<-r.done
	}
	r.state.close()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slot != nil && r.slot.Process != nil {
		_ = r.slot.Process.Close()
	}
}

// maxReportNotes bounds each list of notes a generation's report keeps for its diagnostics: the
// refusals, the kinds read after the slot and the packets set aside. A holder of the sender end can
// send without end, so each list keeps its first maxReportNotes entries and counts the rest.
const maxReportNotes = 64

// reportNotes is one such bounded list.
type reportNotes[T any] struct {
	first   []T
	dropped int
}

func (n *reportNotes[T]) add(note T) {
	if len(n.first) < maxReportNotes {
		n.first = append(n.first, note)
		return
	}
	n.dropped++
}

// shared returns the kept entries without a copy. An entry is only ever appended, never changed, and
// the capacity is cut at the length, so an entry added later never shows through the returned slice.
func (n *reportNotes[T]) shared() []T { return n.first[:len(n.first):len(n.first)] }
