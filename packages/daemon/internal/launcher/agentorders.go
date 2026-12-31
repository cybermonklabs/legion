package launcher

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var controllerOrders = []string{shimwire.LauncherOrderCancelTurn, shimwire.LauncherOrderCompact}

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

func (m *manager) ordersOf(generation uint64) agentrun.Orders {
	orders, of := m.orders()
	if of != generation {
		return noAgent{}
	}
	return orders
}

func (m *manager) orders() (orders agentrun.Orders, generation uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil || m.child.orders == nil {
		return noAgent{}, 0
	}
	return m.child.orders, m.child.generation
}

type noAgent struct{}

func (noAgent) CancelTurn(context.Context, string, string) (bool, error) {
	return false, agentrun.ErrStale
}

func (noAgent) Compact(context.Context, string, string) (agentrun.Compaction, error) {
	return agentrun.Compaction{}, agentrun.ErrStale
}

func (noAgent) Connected() {}
