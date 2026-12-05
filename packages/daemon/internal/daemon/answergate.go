package daemon

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type answerEnder interface{ End(session string) bool }

// answerGate serializes writes for a claim and ends a write before its agent starts.
// It reads the machine's published view without taking the machine's decision lock.
type answerGate struct {
	supervise.Store
	view    func(claim.Token) (supervise.ClaimView, bool)
	machine func(claim.Token) (*supervise.Machine, bool)

	mu     sync.Mutex
	engine answerEnder // attached before supervision starts
	tokens map[claim.Token]*answerGateState
}

type answerGateState struct {
	write     *answerWrite
	checks    int
	started   bool
	gen       uint64
	decisions uint64
}

type answerWrite struct {
	session string
	done    chan struct{}
}

func newAnswerGate(store supervise.Store, view func(claim.Token) (supervise.ClaimView, bool)) *answerGate {
	return &answerGate{Store: store, view: view, tokens: map[claim.Token]*answerGateState{}}
}

func (g *answerGate) state(token claim.Token) *answerGateState {
	st := g.tokens[token]
	if st == nil {
		st = &answerGateState{}
		g.tokens[token] = st
	}
	return st
}

// CheckLaunch blocks new writes before ending the active one. The store only sees the
// check once the writer has left the gate. A passed check holds the gate until the view
// shows a later generation or publishes the end of the decision that made the check.
func (g *answerGate) CheckLaunch(ctx context.Context, c supervise.Claim) (err error) {
	g.mu.Lock()
	st := g.state(c.Token)
	st.checks++
	writing := st.write
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		st.checks--
		if err == nil {
			view, ok := g.view(c.Token)
			st.started, st.gen, st.decisions = ok, c.Generation, view.Decisions
		}
		g.mu.Unlock()
	}()

	if writing != nil {
		if err := g.endWrite(ctx, writing); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return g.Store.CheckLaunch(ctx, c)
}

// End can miss a write that entered the gate before the engine registered its answer.
// Retry until it registers or the writer leaves. Never let a launch pass a live writer.
func (g *answerGate) endWrite(ctx context.Context, w *answerWrite) error {
	var tick <-chan time.Time
	if g.engine != nil {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		select {
		case <-w.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		if g.engine != nil && g.engine.End(w.session) {
			tick = nil
		}
		select {
		case <-w.done:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		case <-tick:
		}
	}
}

func (g *answerGate) Running(token claim.Token, session string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.runningLocked(token, session)
}

func (g *answerGate) Released(token claim.Token, session string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	view, ok := g.view(token)
	return ok && session != "" && view.Session == session && !g.runsLocked(token, view) && view.Released()
}

func (g *answerGate) HeldForCyberPolicy(token claim.Token, session string) bool {
	view, ok := g.view(token)
	return ok && view.SessionHeldForCyberPolicy(session)
}

func (g *answerGate) CyberPolicyRefused(ctx context.Context, token claim.Token, session string) error {
	if g.machine != nil {
		if m, ok := g.machine(token); ok {
			return m.CyberPolicyRefused(ctx, session)
		}
	}
	return fmt.Errorf("record cyber-policy refusal: no claim machine holds %s", token)
}

func (g *answerGate) runningLocked(token claim.Token, session string) bool {
	view, ok := g.view(token)
	return ok && session != "" && view.Session == session && g.runsLocked(token, view)
}

func (g *answerGate) runsLocked(token claim.Token, view supervise.ClaimView) bool {
	if st := g.tokens[token]; st != nil {
		if st.checks != 0 {
			return true
		}
		if st.started {
			if view.Generation <= st.gen && view.Decisions == st.decisions {
				return true
			}
			st.started = false
		}
	}
	return !view.RunsNothing()
}

// Write takes a turn with all sessions of the claim. A running agent only excludes
// writes to its current session. A start in CheckLaunch excludes all new writes.
func (g *answerGate) Write(token claim.Token, session string, write func() error) (bool, error) {
	g.mu.Lock()
	st := g.state(token)
	for st.checks == 0 && st.write != nil {
		done := st.write.done
		g.mu.Unlock()
		<-done
		g.mu.Lock()
	}
	if st.checks != 0 || g.runningLocked(token, session) {
		g.mu.Unlock()
		return false, nil
	}
	w := &answerWrite{session: session, done: make(chan struct{})}
	st.write = w
	g.mu.Unlock()
	defer func() {
		g.mu.Lock()
		st.write = nil
		close(w.done)
		g.mu.Unlock()
	}()
	return true, write()
}
