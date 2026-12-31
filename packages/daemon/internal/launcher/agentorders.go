package launcher

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var controllerOrders = []string{shimwire.LauncherOrderCancelTurn, shimwire.LauncherOrderCompact, shimwire.LauncherOrderAdmission}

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

// turnOrders are the orders of the controller that name a conversation.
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

// admission closes, opens or reads the turn admission of the agent of its generation. The loop of
// commands answers it itself, so that a close, a status and an open keep their order; none of them
// waits. A child of the old way has no runner that could close admission, so it is unsupported.
func (m *manager) admission(order shimwire.LauncherAdmission) shimwire.LauncherAdmissionAnswer {
	gate, refused := m.admissionOf(order)
	if gate == nil {
		return refused
	}
	var status agentrun.Admission
	var err error
	switch order.Op {
	case shimwire.AdmissionOpClose:
		status, err = gate.CloseAdmission()
	case shimwire.AdmissionOpOpen:
		status, err = gate.OpenAdmission()
	default:
		status, err = gate.AdmissionStatus()
	}
	if err != nil {
		return shimwire.LauncherAdmissionAnswer{ID: order.ID, Error: &shimwire.LauncherOrderError{Code: shimwire.OrderNotKnown, Message: err.Error()}}
	}
	return shimwire.LauncherAdmissionAnswer{ID: order.ID, Status: &shimwire.LauncherAdmissionStatus{
		Closed: status.Closed, TurnRuns: status.TurnRuns, ProgramTurnRuns: status.ProgramTurnRuns,
		BackgroundJobs: status.BackgroundJobs, DeclaredWaits: status.DeclaredWaits, InputSinceClose: status.InputSinceClose,
	}}
}

// admissionOf gives the turn admission of the order's agent, or else the answer to the order.
func (m *manager) admissionOf(order shimwire.LauncherAdmission) (agentrun.TurnAdmission, shimwire.LauncherAdmissionAnswer) {
	stale := func(message string) shimwire.LauncherAdmissionAnswer {
		return shimwire.LauncherAdmissionAnswer{ID: order.ID, Error: &shimwire.LauncherOrderError{Code: shimwire.OrderStale, Message: message}}
	}
	if err := order.Validate(); err != nil {
		return nil, stale(err.Error())
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch active := m.child; {
	case active == nil || active.generation != order.Generation:
		return nil, stale(fmt.Sprintf("Generation %d does not run.", order.Generation))
	case active.runEnded == nil:
		return nil, shimwire.LauncherAdmissionAnswer{ID: order.ID, Unsupported: true}
	case active.orders == nil:
		return nil, stale(fmt.Sprintf("The agent of generation %d has not opened its conversation.", order.Generation))
	default:
		return active.orders, shimwire.LauncherAdmissionAnswer{}
	}
}
