package admit

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/backoff"
)

// answeredReadRetryFirst is the wait before admission owes another pass for an answered root whose
// Dispatch read failed twice in a row. Each further failure doubles the wait (backoff.Wait), so a
// board that keeps failing is read at most once per 32 of these waits, not once per owed-pass rest.
const answeredReadRetryFirst = 2 * time.Second

func afterFunc(wait time.Duration, fn func()) { time.AfterFunc(wait, fn) }

func taskAdmissionReadOf(ctx context.Context, key string) (taskAdmissionRead, bool) {
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	read, found := readings[key]
	return read, found
}

// oweAnsweredRead owes the pass that reads an answered root again. The first failed read owes it at
// once. When the read fails again, the pass is owed only after a backoff. A pass that has no read of
// the root leaves the work to a retry that is already armed.
func (a *operation) oweAnsweredRead(ctx context.Context, issue string, failed bool) {
	a.mu.Lock()
	failures, armed := a.answeredReadFailures[issue], a.answeredReadArmed
	a.mu.Unlock()
	if failed {
		failures++
		afterCommitBeforeNextFact(ctx, func() { a.answeredReadFailed(issue, failures) })
	}
	switch {
	case failures <= 1 || !failed && !armed:
		a.fact.owes = true
	case !armed:
		wait := backoff.Wait(answeredReadRetryFirst, failures-1)
		afterCommit(ctx, func() { a.armAnsweredRead(issue, failures, wait) })
	}
}

func (a *Admission) answeredReadFailed(issue string, failures int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.answeredReadFailures == nil {
		a.answeredReadFailures = make(map[string]int)
	}
	a.answeredReadFailures[issue] = failures
}

func (a *Admission) armAnsweredRead(issue string, failures int, wait time.Duration) {
	a.mu.Lock()
	if a.answeredReadArmed {
		a.mu.Unlock()
		return
	}
	a.answeredReadArmed = true
	after := a.answeredReadAfter
	a.mu.Unlock()
	if after == nil {
		after = afterFunc
	}
	a.log.Info("admission: Dispatch failed the read of an answered root again; the pass that reads it waits",
		"issue", issue, "failures", failures, "wait", wait)
	after(wait, func() {
		a.mu.Lock()
		a.answeredReadArmed = false
		a.mu.Unlock()
		a.owe(false)
	})
}

// answeredReadServed ends the failure count of an issue whose Dispatch read answered.
func (a *Admission) answeredReadServed(issue string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.answeredReadFailures, issue)
}
