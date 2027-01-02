package quiettest

import (
	"context"
	"fmt"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Launchers plays the launcher of each agent as it answers admission orders: each agent has a gate that a close
// closes and an open opens, a release that needs a closed gate, and what the runner says it still has to do.
type Launchers struct {
	mu      sync.Mutex
	agents  map[claim.Token]*shimwire.LauncherAdmissionStatus
	orders  []Order
	onOrder func(Order)
	fail    map[Order]error
	refuses map[claim.Token]bool
}

// Order is one admission order that an agent's launcher got.
type Order struct {
	Token claim.Token
	Op    shimwire.AdmissionOp
}

func (o Order) String() string { return string(o.Token) + " " + string(o.Op) }

func (l *Launchers) agent(token claim.Token) *shimwire.LauncherAdmissionStatus {
	if l.agents == nil {
		l.agents = map[claim.Token]*shimwire.LauncherAdmissionStatus{}
	}
	if l.agents[token] == nil {
		l.agents[token] = &shimwire.LauncherAdmissionStatus{}
	}
	return l.agents[token]
}

// Set changes what the agent's runner says.
func (l *Launchers) Set(token claim.Token, change func(*shimwire.LauncherAdmissionStatus)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	change(l.agent(token))
}

// Status is what the agent's launcher would answer now.
func (l *Launchers) Status(token claim.Token) shimwire.LauncherAdmissionStatus {
	l.mu.Lock()
	defer l.mu.Unlock()
	return *l.agent(token)
}

// OnOrder runs each order through on before the launcher answers it.
func (l *Launchers) OnOrder(on func(Order)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onOrder = on
}

// Fail makes the agent's launcher answer err to each order of op.
func (l *Launchers) Fail(token claim.Token, op shimwire.AdmissionOp, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail == nil {
		l.fail = map[Order]error{}
	}
	l.fail[Order{token, op}] = err
}

// RefuseRelease makes the agent's launcher one that does not take the orders of a suspend: it takes no release.
func (l *Launchers) RefuseRelease(token claim.Token) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refuses == nil {
		l.refuses = map[claim.Token]bool{}
	}
	l.refuses[token] = true
}

// TakesRelease says whether the agent's launcher takes the orders of a suspend.
func (l *Launchers) TakesRelease(token claim.Token, _ string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.refuses[token]
}

// Orders are the orders that the launchers got, in their order.
func (l *Launchers) Orders() []Order {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Order(nil), l.orders...)
}

func (l *Launchers) AgentAdmission(_ context.Context, token claim.Token, _ string, _ uint64, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error) {
	order := Order{token, op}
	l.mu.Lock()
	l.orders = append(l.orders, order)
	on := l.onOrder
	l.mu.Unlock()
	if on != nil {
		on(order)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.fail[order]; err != nil {
		return shimwire.LauncherAdmissionStatus{}, err
	}
	status := l.agent(token)
	switch op {
	case shimwire.AdmissionOpClose:
		status.Closed, status.InputSinceClose = true, false
	case shimwire.AdmissionOpOpen:
		status.Closed, status.InputSinceClose, status.Released = false, false, false
	case shimwire.AdmissionOpRelease:
		if !status.Closed {
			return shimwire.LauncherAdmissionStatus{}, &shimwire.LauncherOrderError{Code: shimwire.OrderMalformed, Message: fmt.Sprintf("the gate of %s is open", token)}
		}
		status.Released = true
	}
	return *status, nil
}
