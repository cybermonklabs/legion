package agentrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const (
	deadlineGrace = 5 * time.Minute
	treeTimeout   = 5 * time.Second
	argumentRunes = 512
)

var errNotCancelled = errors.New("it did not end the turn of an overdue call")

func (t *ToolCall) add(facts ToolCall) {
	if facts.Name != "" {
		t.Name = facts.Name
	}
	if facts.Deadline != 0 {
		t.Deadline = facts.Deadline
	}
	t.Waits, t.Beside = t.Waits || facts.Waits, t.Beside || facts.Beside
	if facts.arguments != "" {
		t.arguments = facts.arguments
	}
}

func argumentsOf(update acpclient.Update) string {
	if update.Kind != "tool_call" && update.Kind != "tool_call_update" {
		return ""
	}
	var params struct {
		Update struct {
			Input json.RawMessage `json:"rawInput"`
		} `json:"update"`
	}
	_ = json.Unmarshal(update.Raw, &params)
	input := json.NewDecoder(bytes.NewReader(params.Update.Input))
	input.UseNumber()
	if open, err := input.Token(); err != nil || open != json.Delim('{') {
		return ""
	}
	var said strings.Builder
	encoder := json.NewEncoder(&said)
	encoder.SetEscapeHTML(false)
	for input.More() {
		name, err := input.Token()
		if err != nil {
			break
		}
		var value any
		if err := input.Decode(&value); err != nil {
			break
		}
		fmt.Fprintf(&said, "%s=", name)
		if err := encoder.Encode(value); err != nil {
			break
		}
	}
	return redact.Runes(strings.Join(strings.Fields(said.String()), " "), argumentRunes)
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
	facts := r.program.Call(update)
	facts.arguments = argumentsOf(update)
	ended := r.calls.read(update, r.session == nil, facts)
	if ended || moves(update) {
		r.moved = time.Now()
	}
	if t := r.turn; t != nil && t.overdue != nil && !t.replied {
		t.replied = r.replied(t.overdue.ID, update)
	}
}

func (r *runner) nextDue() (first journal.Overdue, due time.Time) {
	t := r.turn
	if t == nil || t.ending != nil || t.resulted || t.stopped || t.overdue != nil || r.closing || !t.sent && t.kind != journal.KindProgram {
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
			earlier(journal.Overdue{ID: string(known.id), Name: known.name(), Title: known.title, Since: known.since, Limit: r.settings.Limits.of(known.facts), Arguments: known.facts.arguments})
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
		wait := shortest
		if call, due := r.nextDue(); !due.IsZero() {
			wait = min(time.Until(due), shortest)
			if wait <= 0 {
				process := r.process
				r.mu.Unlock()
				tree := treeOf(ctx, process)
				r.mu.Lock()
				wait = 0
				if still, due := r.nextDue(); still.ID == call.ID && still.Since.Equal(call.Since) && time.Until(due) <= 0 {
					wait, still.Tree = retryDelay, tree
					r.cancelCall(still)
				}
			}
		}
		changed := r.changed
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-time.After(wait):
		}
	}
}

func treeOf(ctx context.Context, process Process) *journal.ProcessTree {
	if process == nil {
		return &journal.ProcessTree{Unread: "the agent program does not run"}
	}
	read := make(chan journal.ProcessTree, 1)
	go func() {
		tree, err := process.Tree()
		if err != nil {
			tree = journal.ProcessTree{Unread: err.Error()}
		}
		read <- tree
	}()
	select {
	case tree := <-read:
		return &tree
	case <-time.After(treeTimeout):
		return &journal.ProcessTree{Unread: fmt.Sprintf("the launcher could not read them within %s", treeTimeout)}
	case <-ctx.Done():
		return &journal.ProcessTree{Unread: "the run of the agent ended"}
	}
}

func (r *runner) replied(overdue string, update acpclient.Update) bool {
	if overdue == journal.ModelCall {
		return update.Kind != "usage_update" && update.Kind != "compaction_update" && moves(update)
	}
	return slices.ContainsFunc(r.calls, func(known call) bool { return string(known.id) == overdue && known.closed })
}

func (r *runner) cancelCall(call journal.Overdue) {
	t := r.turn
	call.Since = call.Since.UTC().Round(0)
	log := r.log.With("turn", t.id, "call", call.ID, "name", call.Name, "since", call.Since, "limit", call.Limit)
	if err := r.failure(r.journal.Cancel(t.id, call, r.calls.open()...)); err != nil {
		log.Error("the cancel of a call that did not end is not saved, so the turn goes on", "error", err)
		return
	}
	log.Warn("a call did not end within its limit, so its turn is cancelled and a new one names it")
	t.overdue = &call
	session := r.session
	r.watchers.Go(func() { r.cancel(session, t) })
	r.watchers.Go(func() {
		if t.lasts(r.life, cancelTimeout) {
			r.gone(errNotCancelled)
		}
	})
	r.notify()
}
