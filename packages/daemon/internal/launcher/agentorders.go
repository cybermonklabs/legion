package launcher

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var controllerOrders = []string{shimwire.LauncherOrderCancelTurn, shimwire.LauncherOrderCompact, shimwire.LauncherOrderAdmission,
	shimwire.LauncherOrderRelease}

// controllerOrder gives an order of the controller to the agent of its generation, and answers it. It
// runs beside the loop of commands: a compaction can take minutes, and a stop must not wait for it.
func (m *manager) controllerOrder(ctx context.Context, writer *shimwire.Writer, command shimwire.Frame) {
	var answer shimwire.Frame
	switch order := command.(type) {
	case shimwire.LauncherCancelTurn:
		cancelled, err := m.ordersOf(order.Generation).CancelTurn(ctx, order.Session, order.Turn)
		if refusal := orderRefusal(err); refusal != nil {
			answer = shimwire.LauncherCancelTurnAnswer{ID: order.ID, Error: refusal}
		} else {
			answer = shimwire.LauncherCancelTurnAnswer{ID: order.ID, Cancelled: &cancelled}
		}
	case shimwire.LauncherCompact:
		compaction, err := m.ordersOf(order.Generation).Compact(ctx, order.Session, order.Instructions)
		switch refusal := orderRefusal(err); {
		case refusal != nil:
			answer = shimwire.LauncherCompactAnswer{ID: order.ID, Error: refusal}
		case err != nil:
			answer = shimwire.LauncherCompactAnswer{ID: order.ID, Compacted: new(false), Reason: err.Error()}
		default:
			answer = shimwire.LauncherCompactAnswer{ID: order.ID, Compacted: &compaction.Done, Reason: compaction.Reason}
		}
	}
	if err := writer.WriteFrame(answer); err != nil {
		m.logf("launcher: answer %T: %v", answer, err)
	}
}

func orderRefusal(err error) *shimwire.LauncherOrderError {
	for code, known := range map[shimwire.LauncherOrderErrorCode]error{
		shimwire.OrderStale:    agentrun.ErrStale,
		shimwire.OrderBusy:     agentrun.ErrBusy,
		shimwire.OrderNotKnown: agentrun.ErrNotKnown,
	} {
		if errors.Is(err, known) {
			return &shimwire.LauncherOrderError{Code: code, Message: err.Error()}
		}
	}
	return nil
}

type turnOrders interface {
	CancelTurn(ctx context.Context, conversation, turn string) (bool, error)
	Compact(ctx context.Context, conversation, instructions string) (agentrun.Compaction, error)
}

func (m *manager) ordersOf(generation uint64) turnOrders {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil || m.child.generation != generation || m.child.orders == nil {
		return noAgent{}
	}
	return m.child.orders
}

type noAgent struct{}

func (noAgent) CancelTurn(context.Context, string, string) (bool, error) {
	return false, agentrun.ErrStale
}

func (noAgent) Compact(context.Context, string, string) (agentrun.Compaction, error) {
	return agentrun.Compaction{}, agentrun.ErrStale
}

type admissions struct {
	mu     sync.Mutex
	more   sync.Cond
	orders []shimwire.LauncherAdmission
	ended  bool
	// gate is the manager's admitting lock. An order applies under it when the line has not ended, and end takes it
	// after it ends the line, so an order that next handed out just before its connection ended cannot apply after
	// an order of the next connection.
	gate *sync.Mutex
}

func (m *manager) answerAdmissions(writer *shimwire.Writer) *admissions {
	line := &admissions{gate: &m.admitting}
	line.more.L = &line.mu
	go func() {
		for {
			order, ok := line.next()
			if !ok {
				return
			}
			if order.ID == "" {
				m.logf("launcher: an admission order of generation %d carries no id, so no answer can name it", order.Generation)
				continue
			}
			answer, applied := line.apply(func() shimwire.LauncherAdmissionAnswer { return m.admission(order) })
			if !applied {
				m.logf("launcher: the connection of admission order %s (%s) ended before it applied, so it changes nothing", order.ID, order.Op)
				return
			}
			if err := writer.WriteFrame(answer); err != nil {
				m.logf("launcher: answer %T: %v", answer, err)
			}
		}
	}()
	return line
}

func (a *admissions) take(order shimwire.LauncherAdmission) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.orders = append(a.orders, order)
	a.more.Signal()
}

// stop ends the line, and takes no lock but the line's own: an order that waits for the gate, or that next hands out
// later, does not apply. It does not wait for an order that applies now; end does.
func (a *admissions) stop() {
	a.mu.Lock()
	a.ended = true
	a.more.Signal()
	a.mu.Unlock()
}

// end ends the line. No order of the line applies after it, also not one that waits for the gate now, and it waits
// for an order that applies now.
func (a *admissions) end() {
	a.stop()
	a.gate.Lock()
	defer a.gate.Unlock()
}

func (a *admissions) next() (shimwire.LauncherAdmission, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for len(a.orders) == 0 && !a.ended {
		a.more.Wait()
	}
	if a.ended {
		return shimwire.LauncherAdmission{}, false
	}
	order := a.orders[0]
	a.orders = a.orders[1:]
	return order, true
}

// apply runs order under the gate's lock, and refuses it, running nothing, once the line has ended.
func (a *admissions) apply(order func() shimwire.LauncherAdmissionAnswer) (shimwire.LauncherAdmissionAnswer, bool) {
	a.gate.Lock()
	defer a.gate.Unlock()
	a.mu.Lock()
	ended := a.ended
	a.mu.Unlock()
	if ended {
		return shimwire.LauncherAdmissionAnswer{}, false
	}
	return order(), true
}

// besideReleaseBound bounds a release: envoy-agent gives back the agent's roles and registration in less, or
// the release is not confirmed and the daemon calls the suspend off.
const besideReleaseBound = 30 * time.Second

func (m *manager) admission(order shimwire.LauncherAdmission) shimwire.LauncherAdmissionAnswer {
	gate, active, refused := m.admissionOf(order)
	if gate == nil {
		return refused
	}
	refuse := func(code shimwire.LauncherOrderErrorCode, message string) shimwire.LauncherAdmissionAnswer {
		return shimwire.LauncherAdmissionAnswer{ID: order.ID, Error: &shimwire.LauncherOrderError{Code: code, Message: message}}
	}
	var status agentrun.Admission
	switch order.Op {
	case shimwire.AdmissionOpClose:
		status = gate.CloseAdmission()
	case shimwire.AdmissionOpOpen:
		m.mu.Lock()
		beside := active.beside
		active.released = false
		m.mu.Unlock()
		beside.resume()
		status = gate.OpenAdmission()
	case shimwire.AdmissionOpRelease:
		if status = gate.AdmissionStatus(); !status.Closed {
			return refuse(shimwire.OrderMalformed, fmt.Sprintf("A release of generation %d takes a closed gate, and the gate is open.", order.Generation))
		}
		m.mu.Lock()
		beside := active.beside
		m.mu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), besideReleaseBound)
		err := beside.release(ctx)
		cancel()
		if err != nil {
			return refuse(shimwire.OrderNotKnown, fmt.Sprintf("The programs beside the agent of generation %d did not confirm that they gave back its roles and registration: %v", order.Generation, err))
		}
		m.mu.Lock()
		active.released = true
		m.mu.Unlock()
		status = gate.AdmissionStatus()
	default:
		status = gate.AdmissionStatus()
	}
	m.mu.Lock()
	released := active.released
	m.mu.Unlock()
	return shimwire.LauncherAdmissionAnswer{ID: order.ID, Status: &shimwire.LauncherAdmissionStatus{
		Closed: status.Closed, TurnOpen: status.TurnOpen, JobsRunning: status.JobsRunning,
		ResultWaiting: status.ResultWaiting, WorkOwed: status.WorkOwed, InputSinceClose: status.InputSinceClose,
		EndsUnsent: status.EndsUnsent, WaitsUnsent: status.WaitsUnsent, ReportsUnsent: status.ReportsUnsent, Released: released,
		OwnJobWait: status.OwnJobWait, LauncherWork: m.launcherWork(), EarliestDeadline: status.EarliestDeadline,
	}}
}

// launcherWork names work of the launcher itself, in any of its slots, that no agent's turn counts, and is empty when
// there is none: the work of commandWork, or reports that an earlier run of a slot left and that no sender holds yet.
func (m *manager) launcherWork() string {
	if work := m.commandWork(); work != "" {
		return work
	}
	for _, slot := range m.allSlots() {
		slot.mu.Lock()
		reporting := slot.reporting != nil
		slot.mu.Unlock()
		if reporting {
			continue // The runner of its agent counts its reports.
		}
		switch count, _ := slot.countReports(); {
		case count.unknown != "":
			return fmt.Sprintf("role %s cannot read the reports that its last agent left: %s", slot.role, count.unknown)
		case count.unsent > 0:
			return fmt.Sprintf("role %s holds %d report(s) of its last agent that Dispatch has not answered", slot.role, count.unsent)
		}
	}
	return ""
}

// commandWork names the work of the launcher itself, in any of its slots, that it knows with no read of the disk, and
// is empty when there is none: a command that it runs for a role, such as the warming of CodeGraph, also one that
// outlived its end, or the reports that an earlier run of a slot left and that it still sends. Each slot's state
// names it, and is sent again each time it changes (workChanged).
func (m *manager) commandWork() string {
	for _, slot := range m.allSlots() {
		slot.mu.Lock()
		commands, sending := len(slot.roleCommands), slot.sender != nil
		slot.mu.Unlock()
		commands += int(slot.commandsLeft.Load())
		switch {
		case commands > 0:
			return fmt.Sprintf("role %s runs %d command(s) of the launcher, such as the warming of CodeGraph", slot.role, commands)
		case sending:
			return fmt.Sprintf("role %s still sends the reports that its last agent left", slot.role)
		}
	}
	return ""
}

// workChanged sends the state of each slot again, each in a goroutine of its own, since the launcher's own work
// (commandWork) changed: the daemon starts the quiet period of an issue only when the last of that work ends.
func (m *manager) workChanged() {
	for _, slot := range m.allSlots() {
		go func() { _ = slot.state() }()
	}
}

func (m *manager) allSlots() []*manager {
	if len(m.slots) == 0 {
		return []*manager{m}
	}
	return m.slots
}

func (m *manager) admissionOf(order shimwire.LauncherAdmission) (agentrun.TurnAdmission, *child, shimwire.LauncherAdmissionAnswer) {
	refuse := func(code shimwire.LauncherOrderErrorCode, message string) shimwire.LauncherAdmissionAnswer {
		return shimwire.LauncherAdmissionAnswer{ID: order.ID, Error: &shimwire.LauncherOrderError{Code: code, Message: message}}
	}
	if err := order.Validate(); err != nil {
		return nil, nil, refuse(shimwire.OrderMalformed, err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch active := m.child; {
	case active == nil || active.generation != order.Generation:
		return nil, nil, refuse(shimwire.OrderStale, fmt.Sprintf("Generation %d does not run.", order.Generation))
	case active.runEnded == nil:
		return nil, nil, shimwire.LauncherAdmissionAnswer{ID: order.ID, Unsupported: true}
	case ended(active.runEnded):
		return nil, nil, refuse(shimwire.OrderStale, fmt.Sprintf("The agent of generation %d has ended.", order.Generation))
	case active.orders == nil:
		return nil, nil, refuse(shimwire.OrderNotKnown, fmt.Sprintf("The agent of generation %d has not opened its conversation yet.", order.Generation))
	default:
		return active.orders, active, shimwire.LauncherAdmissionAnswer{}
	}
}

func ended(over <-chan struct{}) bool {
	select {
	case <-over:
		return true
	default:
		return false
	}
}
