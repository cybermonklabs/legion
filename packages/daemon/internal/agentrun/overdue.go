package agentrun

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const deadlineGrace = 5 * time.Minute

var errNotCancelled = errors.New("it did not end the turn of an overdue call")

func (t *ToolCall) add(facts ToolCall) {
	if facts.Name != "" {
		t.Name = facts.Name
	}
	if facts.Deadline != 0 {
		t.Deadline = facts.Deadline
	}
	t.Waits, t.Beside = t.Waits || facts.Waits, t.Beside || facts.Beside
}

func (c call) counts() bool { return !c.closed && !c.owed && !c.facts.Beside && c.id != "" }

func (l CallLimits) of(facts ToolCall) time.Duration {
	limit := l.Tool
	if facts.Waits {
		limit = l.Wait
	}
	if limit > 0 && facts.Deadline > 0 {
		limit = max(limit, facts.Deadline+deadlineGrace)
	}
	return limit
}

func (l CallLimits) shortest() (shortest time.Duration) {
	for _, limit := range []time.Duration{l.Tool, l.Wait, l.Model} {
		if limit > 0 && (shortest == 0 || limit < shortest) {
			shortest = limit
		}
	}
	return shortest
}

func moves(update acpclient.Update) bool {
	switch update.Kind {
	case "agent_message_chunk", "agent_thought_chunk", "tool_call", "plan", "usage_update", "compaction_update":
		return true
	}
	return false
}

func (r *runner) readCall(update acpclient.Update) {
	ended := r.calls.read(update, r.session == nil, r.program.Call(update))
	if ended || moves(update) {
		r.moved = time.Now()
	}
	if r.over == (journal.Overdue{}) || r.turn != nil && r.turn.overdue != nil {
		return
	}
	if first, due := r.nextDue(); due.IsZero() || first.ID != r.over.ID || due.After(time.Now()) {
		r.over = journal.Overdue{}
		r.announce()
	}
}

func (r *runner) nextDue() (first journal.Overdue, due time.Time) {
	t := r.turn
	if t == nil || t.ending != nil || t.resulted || t.stopped || !t.sent && t.kind != journal.KindProgram {
		return journal.Overdue{}, time.Time{}
	}
	earlier := func(call journal.Overdue) {
		if at := call.Since.Add(call.Limit); call.Limit > 0 && (due.IsZero() || at.Before(due)) {
			first, due = call, at
		}
	}
	waits := false
	for _, known := range r.calls {
		if known.counts() {
			waits = true
			earlier(journal.Overdue{ID: string(known.id), Name: known.name(), Title: known.title, Since: known.since, Limit: r.settings.Limits.of(known.facts)})
		}
	}
	if !waits {
		earlier(journal.Overdue{ID: journal.ModelCall, Name: journal.ModelCall, Since: r.moved, Limit: r.settings.Limits.Model})
	}
	return first, due
}

func (c call) name() string {
	if c.facts.Name != "" {
		return c.facts.Name
	}
	return "a tool"
}

func (r *runner) watchCalls(ctx context.Context) {
	shortest := r.settings.Limits.shortest()
	if shortest == 0 {
		return
	}
	for {
		r.mu.Lock()
		var look <-chan time.Time
		if first, due := r.nextDue(); !due.IsZero() && r.over == (journal.Overdue{}) {
			if wait := time.Until(due); wait > 0 {
				look = time.After(min(wait, shortest))
			} else {
				first.Since = first.Since.UTC().Round(0)
				r.over = first
				r.announce()
			}
		}
		changed := r.changed
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-look:
		}
	}
}

func (r *runner) CancelCall(ctx context.Context, conversation, turn, call, order string) (bool, error) {
	r.mu.Lock()
	if r.closing || conversation != r.conversation {
		r.mu.Unlock()
		return false, ErrStale
	}
	t := r.turn
	if t == nil || t.id != turn || t.stopped || t.overdue == nil && (t.resulted || t.ending != nil) || r.over == (journal.Overdue{}) || r.over.ID != call {
		r.mu.Unlock()
		return false, nil
	}
	if t.overdue == nil {
		over := r.over
		over.Order = order
		if err := r.failure(r.journal.Cancel(t.id, over)); err != nil {
			r.mu.Unlock()
			r.log.Error("the cancel of an overdue call is not saved, and the turn goes on", "turn", turn, "call", call, "order", order, "error", err)
			return false, ErrNotKnown
		}
		t.overdue, t.open = &over, r.calls.open()
		session := r.session
		r.watchers.Go(func() { r.cancel(session, t) })
		r.watchers.Go(func() {
			if t.lasts(r.life, cancelTimeout) {
				r.gone(errNotCancelled)
			}
		})
		r.notify()
	}
	r.mu.Unlock()
	timeout := time.NewTimer(cancelTimeout)
	defer timeout.Stop()
	select {
	case <-t.done:
		r.mu.Lock()
		defer r.mu.Unlock()
		return !t.stopped && t.ending.Reason == launcherwire.EndReasonInterrupted, nil
	case <-timeout.C:
	case <-ctx.Done():
	}
	return false, ErrNotKnown
}

func (r *runner) asks() (journal.Debt, bool) {
	debt, _ := r.journal.Owed()
	return debt, debt.Overdue != nil && r.owes() && r.allowed != debt.End.Turn
}

func (r *runner) askToGoOn(ctx context.Context) {
	for failures := 0; ; {
		r.mu.Lock()
		changed := r.changed
		debt, asks := r.asks()
		asks = asks && r.session != nil && !r.closing
		r.mu.Unlock()
		if !asks {
			select {
			case <-ctx.Done():
				return
			case <-changed:
			}
			continue
		}
		err := r.askOnce(ctx, debt)
		if err == nil {
			failures = 0
			continue
		}
		failures++
		r.log.Warn("the daemon has not said yet whether the agent may go on after the cancel of an overdue call",
			"turn", debt.End.Turn, "call", debt.Overdue.ID, "order", debt.Overdue.Order, "error", err)
		if backoff.Sleep(ctx, backoff.Wait(retryDelay, failures)) != nil {
			return
		}
	}
}

func (r *runner) askOnce(ctx context.Context, debt journal.Debt) error {
	call, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
	defer done()
	refusal, err := r.daemon.MayGoOn(call, debt.End.Turn, *debt.Overdue)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	said := r.log.With("turn", debt.End.Turn, "call", debt.Overdue.ID, "name", debt.Overdue.Name, "order", debt.Overdue.Order)
	if refusal == "" {
		said.Info("the agent goes on after the cancel of an overdue call")
		r.allowed = debt.End.Turn
		r.notify()
		return nil
	}
	if err := r.failure(r.journal.Waive(debt.End.Turn, refusal)); err != nil && !errors.Is(err, journal.ErrNotOwed) {
		return err
	}
	said.Warn("the agent does not go on after the cancel of an overdue call", "refusal", refusal)
	r.calls = nil
	r.notify()
	return nil
}
