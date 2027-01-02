package agentrun

import (
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/acphub"
)

// Times are the times of a conversation, each under the ID with which the program sends the message, the thought or the
// tool call again.
type Times map[string]Span

// Span is the time of the first row of a message or a tool call, and of its last one. For a tool call the last one is
// that of its result.
type Span struct{ First, Last time.Time }

// Add adds a row with this ID.
func (t Times) Add(id string, at time.Time) {
	if id == "" || at.IsZero() {
		return
	}
	span, found := t[id]
	if !found {
		span.First = at
	}
	span.Last = at
	t[id] = span
}

func (r *runner) timed(update acpclient.Update) acpclient.Update {
	program, reads := r.program.(Dater)
	id, result := idOf(update)
	if !reads || id == "" || !r.loads() {
		return update
	}
	if r.times == nil {
		times, err := program.Times(r.settings.Conversation)
		if err != nil {
			r.log.Error("the clients do not see when the earlier messages came", "error", err)
		}
		r.times = times
		if times == nil {
			r.times = Times{}
		}
	}
	span, found := r.times[id]
	if !found {
		return update
	}
	at := span.First
	if result {
		at = span.Last
	}
	params, err := acphub.Saved(update.Raw, at)
	if err != nil {
		r.log.Error("the clients do not see when an earlier message came", "id", id, "error", err)
		return update
	}
	update.Raw = params
	return update
}

func (r *runner) loads() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.session == nil && r.settings.Conversation != ""
}

func idOf(update acpclient.Update) (id string, result bool) {
	if update.Typed == nil {
		return "", false
	}
	message := func(id *acp.MessageId) string {
		if id == nil {
			return ""
		}
		return string(*id)
	}
	switch said := update.Typed.Update; {
	case said.UserMessageChunk != nil:
		return message(said.UserMessageChunk.MessageId), false
	case said.AgentMessageChunk != nil:
		return message(said.AgentMessageChunk.MessageId), false
	case said.AgentThoughtChunk != nil:
		return message(said.AgentThoughtChunk.MessageId), false
	case said.ToolCall != nil:
		return string(said.ToolCall.ToolCallId), false
	case said.ToolCallUpdate != nil:
		return string(said.ToolCallUpdate.ToolCallId), true
	}
	return "", false
}
