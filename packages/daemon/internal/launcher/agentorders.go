package launcher

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var controllerOrders = []string{shimwire.LauncherOrderCancelTurn, shimwire.LauncherOrderCompact, shimwire.LauncherOrderAdmission,
	shimwire.LauncherOrderTaskWaits}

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
	case shimwire.LauncherTaskWaits:
		launch := journal.Launch{Issue: order.Launch.Issue, Task: order.Launch.Task, Role: order.Launch.Role,
			Attempt: order.Launch.Attempt, Number: order.Launch.Launch, BindingID: order.Launch.BindingID}
		if refusal := orderRefusal(m.ordersOf(order.Generation).TaskWaits(order.Session, launch)); refusal != nil {
			answer = shimwire.LauncherTaskWaitsAnswer{ID: order.ID, Error: refusal}
		} else {
			answer = shimwire.LauncherTaskWaitsAnswer{ID: order.ID, Heard: new(true)}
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
	TaskWaits(conversation string, launch journal.Launch) error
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

func (noAgent) TaskWaits(string, journal.Launch) error { return agentrun.ErrStale }

type admissions struct {
	mu     sync.Mutex
	more   sync.Cond
	orders []shimwire.LauncherAdmission
	ended  bool
}

func (m *manager) answerAdmissions(writer *shimwire.Writer) *admissions {
	line := &admissions{}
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
			answer := m.admission(order)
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

func (a *admissions) end() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.ended = true
	a.more.Signal()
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

func (m *manager) admission(order shimwire.LauncherAdmission) shimwire.LauncherAdmissionAnswer {
	gate, refused := m.admissionOf(order)
	if gate == nil {
		return refused
	}
	var status agentrun.Admission
	switch order.Op {
	case shimwire.AdmissionOpClose:
		status = gate.CloseAdmission()
	case shimwire.AdmissionOpOpen:
		status = gate.OpenAdmission()
	default:
		status = gate.AdmissionStatus()
	}
	return shimwire.LauncherAdmissionAnswer{ID: order.ID, Status: &shimwire.LauncherAdmissionStatus{
		Closed: status.Closed, TurnOpen: status.TurnOpen, JobsRunning: status.JobsRunning,
		ResultWaiting: status.ResultWaiting, WorkOwed: status.WorkOwed, InputSinceClose: status.InputSinceClose,
	}}
}

func (m *manager) admissionOf(order shimwire.LauncherAdmission) (agentrun.TurnAdmission, shimwire.LauncherAdmissionAnswer) {
	refuse := func(code shimwire.LauncherOrderErrorCode, message string) shimwire.LauncherAdmissionAnswer {
		return shimwire.LauncherAdmissionAnswer{ID: order.ID, Error: &shimwire.LauncherOrderError{Code: code, Message: message}}
	}
	if err := order.Validate(); err != nil {
		return nil, refuse(shimwire.OrderMalformed, err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch active := m.child; {
	case active == nil || active.generation != order.Generation:
		return nil, refuse(shimwire.OrderStale, fmt.Sprintf("Generation %d does not run.", order.Generation))
	case active.runEnded == nil:
		return nil, shimwire.LauncherAdmissionAnswer{ID: order.ID, Unsupported: true}
	case ended(active.runEnded):
		return nil, refuse(shimwire.OrderStale, fmt.Sprintf("The agent of generation %d has ended.", order.Generation))
	case active.orders == nil:
		return nil, refuse(shimwire.OrderNotKnown, fmt.Sprintf("The agent of generation %d has not opened its conversation yet.", order.Generation))
	default:
		return active.orders, shimwire.LauncherAdmissionAnswer{}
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
