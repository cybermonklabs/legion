package acphub

import (
	"context"
	"encoding/json"
	"slices"

	acp "github.com/coder/acp-go-sdk"
)

const maxWaiting = 1 << 20

type waiting struct {
	session string
	params  json.RawMessage
}

func (h *Hub) sort(params json.RawMessage) (public bool) {
	line := about(params)
	owner, private := h.private[line.Session]
	switch {
	case private:
		if owner != nil {
			owner.queue(answer{after: h.lines.last(), text: func() ([]byte, error) {
				return append(append([]byte(head), params...), tail...), nil
			}})
		}
	case h.session != "" && line.Session != "" && !h.public[line.Session]:
		h.wait(waiting{session: line.Session, params: params})
		return false
	default:
		h.add(h.named(params))
		h.public[line.Session] = true
	}
	if child := line.Update.Subagent; line.Update.Kind == subagentUpdate && child != "" && child != line.Session {
		if private {
			h.private[child] = owner
		} else {
			h.public[child] = true
		}
		h.release(child)
	}
	return !private
}

func (h *Hub) wait(line waiting) {
	h.unknown, h.waits = append(h.unknown, line), h.waits+len(line.params)
	for ; h.waits > maxWaiting; h.unknown = h.unknown[1:] {
		oldest := h.unknown[0]
		h.waits -= len(oldest.params)
		if !h.dropped {
			h.log.Error("lines of a session that the program did not name are dropped, and later ones without a word here", "session", oldest.session)
		}
		h.dropped = true
	}
}

func (h *Hub) release(session string) {
	var waited []waiting
	h.unknown = slices.DeleteFunc(h.unknown, func(line waiting) bool {
		if line.session != session {
			return false
		}
		waited, h.waits = append(waited, line), h.waits-len(line.params)
		return true
	})
	for _, line := range waited {
		h.sort(line.params)
	}
}

func (c *client) fork(ctx context.Context, asked request) *acp.RequestError {
	var params struct {
		SessionID string   `json:"sessionId"`
		Cursor    string   `json:"cursorId"`
		Meta      acp.Meta `json:"_meta"`
	}
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		return invalid(err)
	}
	if _, refusal := c.may(params.SessionID, params.Meta); refusal != nil {
		return refusal
	}
	if c.hub.hello().AgentCapabilities.SessionCapabilities.Fork == nil {
		return acp.NewMethodNotFound(asked.Method)
	}
	if params.Cursor != "" {
		return acp.NewInvalidParams(map[string]string{"error": "a copy is of the whole conversation, and takes no cursor"})
	}
	result, refusal := c.hub.agent.Fork(ctx)
	if refusal != nil {
		return refusal
	}
	copied := string(result.SessionId)
	h := c.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	c.copies = append(c.copies, copied)
	h.private[copied] = c
	c.reply(asked, result, nil)
	h.release(copied)
	return nil
}

func (c *client) owns(session string) bool {
	c.hub.mu.Lock()
	defer c.hub.mu.Unlock()
	return session != "" && c.hub.private[session] == c
}

func (c *client) endCopies() {
	h := c.hub
	h.mu.Lock()
	for session, owner := range h.private {
		if owner == c {
			h.private[session] = nil
		}
	}
	copies := c.copies
	h.mu.Unlock()
	for _, copied := range copies {
		h.agent.EndCopy(copied)
	}
}
