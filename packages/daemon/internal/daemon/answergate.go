package daemon

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type answerEnder interface{ End(session string) bool }

// answerGate serializes writes for a claim and ends a write before its agent starts.
// It reads the machine's published view without taking the machine's decision lock.
type answerGate struct {
	supervise.Store
	view          func(claim.Token) (supervise.ClaimView, bool)
	exits         runnerWriteStore
	remoteAnswers bool

	mu     sync.Mutex
	engine answerEnder // attached before supervision starts
	tokens map[claim.Token]*answerGateState
}

type runnerWriteStore interface {
	BeginRunnerWrite(context.Context, claim.Token) (bool, error)
	RunnerWritePending(context.Context, claim.Token) (bool, error)
	FinishRunnerWrite(context.Context, claim.Token) error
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
	if g.exits != nil {
		pending, err := g.exits.RunnerWritePending(ctx, c.Token)
		if err != nil {
			return err
		}
		if pending {
			return answer.ErrRunnerExitUnknown
		}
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
func (g *answerGate) Write(token claim.Token, session string, write func() error) (ran bool, err error) {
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
	if g.remoteAnswers {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		reserved, err := g.exits.BeginRunnerWrite(ctx, token)
		cancel()
		if err != nil {
			g.mu.Unlock()
			return false, err
		}
		if !reserved {
			g.mu.Unlock()
			return false, answer.ErrRunnerExitUnknown
		}
	} else if g.exits != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		pending, err := g.exits.RunnerWritePending(ctx, token)
		cancel()
		if err != nil {
			g.mu.Unlock()
			return false, err
		}
		if pending {
			g.mu.Unlock()
			return false, answer.ErrRunnerExitUnknown
		}
	}
	w := &answerWrite{session: session, done: make(chan struct{})}
	st.write = w
	g.mu.Unlock()
	finished := false
	defer func() {
		g.mu.Lock()
		// Commit the fence change before releasing CheckLaunch. An incomplete remote exit leaves
		// the database reservation in place across both a later launch and a daemon restart.
		if g.remoteAnswers && finished && !errors.Is(err, answer.ErrRunnerExitUnknown) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err = errors.Join(err, g.exits.FinishRunnerWrite(ctx, token))
			cancel()
		}
		st.write = nil
		close(w.done)
		g.mu.Unlock()
	}()
	err = write()
	finished = true
	return true, err
}

// ClearRunnerWriteForControllerResume is called only for an authorized explicit controller
// resume. The resume that first encounters a live writer cannot clear the fence it may create.
func (g *answerGate) ClearRunnerWriteForControllerResume(ctx context.Context, token claim.Token) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.exits == nil || g.state(token).write != nil {
		return nil
	}
	return g.exits.FinishRunnerWrite(ctx, token)
}
