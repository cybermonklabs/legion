package daemon

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type durableReport struct {
	claim supervise.Claim
	state supervise.ClaimState
}

type earlyMachines struct {
	mu      sync.Mutex
	waiting map[claim.Token]bool
	tell    func(supervise.Claim, supervise.ClaimState)
	untold  []durableReport
}

func (e *earlyMachines) mark(token claim.Token, waiting bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.waiting == nil {
		e.waiting = map[claim.Token]bool{}
	}
	e.waiting[token] = waiting
}

func (e *earlyMachines) has(token claim.Token) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, early := e.waiting[token]
	return early
}

func (e *earlyMachines) untaken(token claim.Token) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.waiting[token]
}

func (e *earlyMachines) report(c supervise.Claim, state supervise.ClaimState) {
	e.mu.Lock()
	tell := e.tell
	if tell == nil {
		e.untold = append(e.untold, durableReport{claim: c, state: state})
	}
	e.mu.Unlock()
	if tell != nil {
		tell(c, state)
	}
}

func (e *earlyMachines) tellTo(tell func(supervise.Claim, supervise.ClaimState)) {
	for {
		e.mu.Lock()
		untold := e.untold
		e.untold = nil
		if len(untold) == 0 {
			e.tell = tell
			e.mu.Unlock()
			return
		}
		e.mu.Unlock()
		for _, report := range untold {
			tell(report.claim, report.state)
		}
	}
}
