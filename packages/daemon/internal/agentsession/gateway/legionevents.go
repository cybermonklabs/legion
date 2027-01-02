package gateway

import (
	"fmt"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

type projectionCaps struct {
	compaction bool
	notices    bool
	subagents  bool
}

func (c *conn) projectionCaps() projectionCaps {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.caps
}

func projectInput(ev event.Event, in event.Input, rich bool) []acp.SessionUpdate {
	updates := inputUpdates(in.Items)
	var label string
	sender := string(in.Source)
	if ev.Actor.Kind != "" {
		sender = ev.Actor.String()
	}
	switch in.Source {
	case event.SourceEnvoy:
		label = "Envoy message from " + sender
	case event.SourceDispatch:
		label = "Dispatch message from " + sender
	case event.SourceChildEnd:
		label = "Result of subagent " + ev.Actor.ID
	default:
		return updates
	}
	if rich && (in.Source == event.SourceEnvoy || in.Source == event.SourceChildEnd) {
		id := acp.MessageId(fmt.Sprintf("input-%d", ev.Seq))
		base := &acp.SessionUpdateSessionMessage{MessageId: id, SessionUpdate: "session_message"}
		if ev.Actor.Kind == event.ActorSession {
			base.SenderSessionId = acp.PatchSet(acp.SessionId(ev.Actor.ID))
		}
		out := make([]acp.SessionUpdate, 1, 1+len(updates))
		out[0] = acp.SessionUpdate{SessionMessage: base}
		for _, u := range updates {
			block := u.UserMessageChunk.Content
			if block.Text == nil {
				out = append(out, sessionMessageChunk(id, block))
				continue
			}
			for piece := range textChunks(block.Text.Text) {
				out = append(out, sessionMessageChunk(id, acp.TextBlock(piece)))
			}
		}
		return out
	}
	prefix := "[" + label + "]\n"
	if len(updates) > 0 && updates[0].UserMessageChunk.Content.Text != nil {
		updates[0].UserMessageChunk.Content.Text.Text = prefix + updates[0].UserMessageChunk.Content.Text.Text
		return updates
	}
	return append([]acp.SessionUpdate{acp.UpdateUserMessage(acp.TextBlock(prefix))}, updates...)
}

func sessionMessageChunk(id acp.MessageId, block acp.ContentBlock) acp.SessionUpdate {
	return acp.SessionUpdate{SessionMessageChunk: &acp.SessionUpdateSessionMessageChunk{
		MessageId: id, Content: block, SessionUpdate: "session_message_chunk",
	}}
}

func projectWarning(code event.TurnCode, rich bool) (acp.SessionUpdate, bool) {
	switch string(code) {
	case "cost_limit", "provider_error", "refused_loop", "context_overflow":
		title := "Turn ended: " + string(code)
		if rich {
			return acp.SessionUpdate{Notice: &acp.SessionUpdateNotice{SessionUpdate: "notice", Title: title, Severity: acp.NoticeSeverityWarning}}, true
		}
		return acp.UpdateAgentMessageText(title), true
	}
	return acp.SessionUpdate{}, false
}

func projectCompaction(ev event.Event, caps projectionCaps) (acp.SessionUpdate, bool) {
	switch ev.Kind {
	case event.KindCheckpoint:
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil || cp.Method == event.MethodOpen || cp.Method == event.MethodFork || cp.Method == event.MethodRewind || !caps.compaction {
			return acp.SessionUpdate{}, false
		}
		u := &acp.SessionCompactionUpdate{
			SessionUpdate: "compaction_update", CompactionId: acp.CompactionId(fmt.Sprintf("ckpt-%d", ev.Seq)), Status: acp.CompactionStatusCompleted,
		}
		if (cp.Method == event.MethodSoft || cp.Method == event.MethodHandoff) && len(cp.WindowItems) > 0 {
			var summary []acp.ContentBlock
			for _, part := range cp.WindowItems[0].Content {
				if text := partText(part); text != "" {
					summary = append(summary, acp.TextBlock(text))
				}
			}
			if len(summary) != 0 {
				u.Summary = acp.PatchSet(summary)
			}
		}
		return acp.SessionUpdate{CompactionUpdate: u}, true
	case event.KindCompactionFailed:
		failure, err := event.Decode[event.CompactionFailed](ev.Body)
		if err != nil {
			return acp.SessionUpdate{}, false
		}
		text := failure.Reason
		if len(failure.Order) == 1 {
			text = string(failure.Order[0]) + ": " + text
		}
		if caps.compaction {
			return acp.SessionUpdate{CompactionUpdate: &acp.SessionCompactionUpdate{
				SessionUpdate: "compaction_update", CompactionId: acp.CompactionId(fmt.Sprintf("cfail-%d", ev.Seq)), Status: acp.CompactionStatusFailed, Error: acp.PatchSet(text),
			}}, true
		}
		return acp.UpdateAgentMessageText("Compaction failed: " + text), true
	}
	return acp.SessionUpdate{}, false
}

const maxChunkBytes = 64 << 10

func textChunks(text string) func(func(string) bool) {
	return func(yield func(string) bool) {
		for len(text) != 0 {
			n, _ := textWirePrefix(text, maxChunkBytes)
			if !yield(text[:n]) {
				return
			}
			text = text[n:]
		}
	}
}

// JSON escapes control characters, HTML-sensitive characters and Unicode line separators.
// Count their encoded size without allocating another copy of the text.
func textWirePrefix(text string, budget int) (int, int) {
	encoded := 0
	for offset, r := range text {
		size := 1
		switch {
		case r == '"' || r == '\\' || r == '\n' || r == '\r' || r == '\t' || r == '\b' || r == '\f':
			size = 2
		case r < 0x20 || r == '<' || r == '>' || r == '&' || r == '\u2028' || r == '\u2029':
			size = 6
		case r >= 0x10000:
			size = 4
		case r >= 0x800:
			size = 3
		case r >= 0x80:
			size = 2
		}
		if encoded+size > budget {
			return offset, encoded
		}
		encoded += size
	}
	return len(text), encoded
}
