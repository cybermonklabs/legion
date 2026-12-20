package stream

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fleetalert"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	LockOutReportAfter  = 5 * time.Minute
	LockOutSilenceAfter = 2 * time.Minute
)

type LockOut struct {
	Claim claim.Token
	Newer uint64
	Older uint64
	Since time.Time
	// Ended is when the claim's last lock-out, of generation Newer, ended; zero while one holds.
	Ended time.Time
}

type Clock interface {
	Now() time.Time
	// The listener arms timers under its lock, so callbacks must run on a separate goroutine.
	AfterFunc(time.Duration, func()) Timer
}

type Timer interface{ Stop() bool }

type wallClock struct{}

func (wallClock) Now() time.Time                            { return time.Now() }
func (wallClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

type lockOut struct {
	newer, older   uint64
	since          time.Time
	told, reported bool
	timer, silence Timer
}

type lockOutEnd struct {
	newer uint64
	at    time.Time
}

// The supervisor holds the newer launch's registration deadline while an older process blocks it,
// and runs it from the lock-out's end after; one read under one lock cannot miss that end. With
// no lock-out it answers false, and the last one's end, if any.
func (l *Listener) LockedOut(token claim.Token) (LockOut, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if o, ok := l.lockOuts[token]; ok {
		return LockOut{Claim: token, Newer: o.newer, Older: o.older, Since: o.since}, true
	}
	if end, ok := l.lockOutEnds[token]; ok {
		return LockOut{Claim: token, Newer: end.newer, Ended: end.at}, false
	}
	return LockOut{}, false
}

// Registration holds l.mu; writes use a separate goroutine so a peer that no longer reads
// cannot hold up unrelated hellos.
func (l *Listener) refuseBound(bound *Conn, token claim.Token, generation uint64) refusal {
	attrs := []any{"claim", token, "generation", generation, "boundGeneration", bound.generation}
	if generation <= bound.generation {
		return because("already bound to a live stream", attrs...)
	}
	o, open := l.lockOuts[token]
	if !open {
		o = &lockOut{older: bound.generation, since: l.clock.Now()}
		l.lockOuts[token] = o
		o.timer = l.clock.AfterFunc(LockOutReportAfter, func() { l.reportLockOut(token, o) })
	}
	o.newer = max(o.newer, generation)
	if !o.told {
		o.told = true
		l.stopOlder(token, o, bound)
	}
	if o.reported && l.alerts != nil {
		l.alerts.Open(fleetalert.NewerProcessRefused, string(token), "generation", o.newer, "boundGeneration", o.older)
	}
	return because("already bound to a live stream of an older generation, which has been told to stop", attrs...)
}

func (l *Listener) stopOlder(token claim.Token, o *lockOut, bound *Conn) {
	newer := o.newer
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		// Include a line that races the stop write rather than ending a peer that is still active.
		mark := bound.heard.Load()
		ctx, cancel := context.WithTimeout(context.Background(), l.timeout)
		err := bound.Shutdown(ctx)
		cancel()
		if err != nil {
			l.log.Warn("worker-stream: could not tell an older generation's connection to stop",
				"claim", token, "generation", newer, "boundGeneration", bound.generation, "error", err)
			return
		}
		l.log.Info("worker-stream: told an older generation's connection to stop",
			"claim", token, "generation", newer, "boundGeneration", bound.generation)
		if l.watchSilence(token, o, bound, mark) {
			l.askState(bound)
		}
	}()
}

func (l *Listener) watchSilence(token claim.Token, o *lockOut, bound *Conn, mark uint64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.lockOuts[token] != o {
		return false
	}
	o.silence = l.clock.AfterFunc(LockOutSilenceAfter, func() { l.endSilentOlder(token, o, bound, mark) })
	return true
}

// Only an answer or the connection's end stops the questions: any other line proves a process,
// but answers nothing.
func (l *Listener) askState(bound *Conn) {
	for {
		if _, err := bound.GetState(context.Background()); !errors.Is(err, runtime.ErrNoAnswer) {
			return
		}
	}
}

// A kernel may acknowledge bytes after its process vanished, so TCP timers cannot free this
// binding. Any line proves the process is still there; ending it then could leave two writers
// of the same session and working copy.
func (l *Listener) endSilentOlder(token claim.Token, o *lockOut, bound *Conn, mark uint64) {
	if bound.heard.Load() != mark {
		return
	}
	l.mu.Lock()
	silent := !l.closed && l.lockOuts[token] == o && l.conns[token] == bound
	if silent {
		_ = bound.nc.Close()
	}
	newer := o.newer
	l.mu.Unlock()
	if silent {
		l.log.Warn("worker-stream: ended an older generation's connection that sent nothing after its stop frame",
			"claim", token, "generation", newer, "boundGeneration", bound.generation, "silent", LockOutSilenceAfter)
	}
}

func (l *Listener) reportLockOut(token claim.Token, expected *lockOut) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || l.lockOuts[token] != expected || expected.reported {
		return
	}
	expected.reported = true
	// Open and Close share l.mu so a late callback cannot reopen an ended lock-out.
	if l.alerts != nil {
		l.alerts.Open(fleetalert.NewerProcessRefused, string(token), "generation", expected.newer, "boundGeneration", expected.older)
	}
}

func (l *Listener) endLockOut(token claim.Token) {
	o, open := l.lockOuts[token]
	if !open {
		return
	}
	delete(l.lockOuts, token)
	l.lockOutEnds[token] = lockOutEnd{newer: o.newer, at: l.clock.Now()}
	if o.timer != nil {
		o.timer.Stop()
	}
	if o.silence != nil {
		o.silence.Stop()
	}
	if o.reported && l.alerts != nil {
		l.alerts.Close(fleetalert.NewerProcessRefused, string(token))
	}
}
