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

	mu       sync.Mutex
	slot     *launchreport.Message
	later    []launchreport.Message
	refused  []string
	ended    error
	running  bool
	closed   bool
	done     chan struct{}
	stopping chan struct{}
}

func newLaunchReceiver(generation uint64, file *os.File, started int, direct bool, gate func(uint64)) *launchReceiver {
	return &launchReceiver{generation: generation, file: file, started: started, direct: direct, gate: gate,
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
		r.take(message)
	}
}

func (r *launchReceiver) end(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended == nil {
		r.ended = err
	}
}

func (r *launchReceiver) refuse(message launchreport.Message, err error) {
	if message.Process != nil {
		_ = message.Process.Close()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refused = append(r.refused, fmt.Sprintf("kind %d from pid %d: %v", message.Kind, message.Sender.PID, err))
}

// take keeps a report in order. A slot must come once, from the generation's shim, and name a live
// child of it. Admission checks the later phases, which wait here in order.
func (r *launchReceiver) take(message launchreport.Message) {
	if message.Kind != launchreport.Slot {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.slot == nil {
			r.refused = append(r.refused, fmt.Sprintf("kind %d from pid %d before any slot", message.Kind, message.Sender.PID))
			if message.Process != nil {
				_ = message.Process.Close()
			}
			return
		}
		r.later = append(r.later, message)
		return
	}
	r.mu.Lock()
	second := r.slot != nil
	r.mu.Unlock()
	if second {
		r.refuse(message, errors.New("a second slot"))
		return
	}
	if err := r.checkSlot(message); err != nil {
		r.refuse(message, err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.slot = &message
}

// checkSlot requires the kernel's sender to be the generation's shim and the descriptor to name a
// live direct child of it, whose number in the sender's view is the one the slot names.
func (r *launchReceiver) checkSlot(message launchreport.Message) error {
	sender := message.Sender.PID
	if r.direct {
		if sender != r.started {
			return fmt.Errorf("pid %d sent the slot, and the generation's shim is pid %d", sender, r.started)
		}
	} else {
		_, parent, _, _, ok, err := readStat("/proc", sender)
		if err != nil || !ok || parent != r.started {
			return fmt.Errorf("pid %d sent the slot, and it is no child of role-init %d", sender, r.started)
		}
	}
	identity, err := launchreport.IdentifyProcess(message.Process)
	if err != nil {
		return fmt.Errorf("identify the slot: %w", err)
	}
	_, parent, _, _, ok, err := readStat("/proc", identity.PID)
	if err != nil || !ok || parent != sender {
		return fmt.Errorf("the slot %d is no child of its sender %d", identity.PID, sender)
	}
	if len(identity.NamespacePIDs) == 0 || identity.NamespacePIDs[len(identity.NamespacePIDs)-1] != int(message.Value) {
		return fmt.Errorf("the slot names pid %d, and its descriptor names %v", message.Value, identity.NamespacePIDs)
	}
	return nil
}

// reported returns the accepted slot's sender and slot identity, the kinds read after it, and the
// refusals so far.
func (r *launchReceiver) reported() (slot *launchreport.Message, later []launchreport.Kind, refused []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, message := range r.later {
		later = append(later, message.Kind)
	}
	return r.slot, later, slices.Clone(r.refused)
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
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.slot != nil && r.slot.Process != nil {
		_ = r.slot.Process.Close()
	}
	for _, message := range r.later {
		if message.Process != nil {
			_ = message.Process.Close()
		}
	}
}
