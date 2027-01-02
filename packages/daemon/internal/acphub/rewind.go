package acphub

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

// Rewind is what a client says to take a message back: the cursor before the message, the last line that
// the client had, and who asks. Actor is empty when the client does not say.
type Rewind struct {
	Cursor string
	Head   int64
	Actor  string
}

type spoken struct {
	line                         int64
	session, id, delivery, actor string
}

type asking struct {
	message string
	from    int64
}

// Point is the place of a cursor in the conversation. Message is the ID of the message after it, and is
// empty when the hub does not know that ID. Newer says that a message of somebody else came after the last
// line that the client had.
type Point struct {
	Message string
	Newer   bool
	line    int64
}

// Before gives the place of the cursor. It is not found when the cursor takes nothing back, or does so no
// more.
func (h *Hub) Before(back Rewind) (point Point, found bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	place, found := h.cursors[back.Cursor]
	return Point{Message: place.delivery, line: place.line, Newer: slices.ContainsFunc(h.messages, func(m spoken) bool {
		return m.session == h.session && m.line > back.Head && (m.actor == "" || m.actor != back.Actor)
	})}, found
}

// After gives the IDs of the message after this place and of all that came later.
func (h *Hub) After(point Point) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.after(point.line)
}

func (h *Hub) after(line int64, behind ...string) (messages []string) {
	for _, m := range h.messages {
		if m.session == h.session && m.delivery != "" && (m.line >= line || slices.Contains(behind, m.delivery)) {
			messages = append(messages, m.delivery)
		}
	}
	return messages
}

// Rewound adds that the message after this place, and all that came later, are out of the conversation. It
// gives the IDs of the messages that went.
func (h *Hub) Rewound(back Rewind, point Point, behind ...string) (messages []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	from := point.line
	messages = h.after(from, behind...)
	h.messages = slices.DeleteFunc(h.messages, func(m spoken) bool { return m.line >= from || slices.Contains(behind, m.delivery) })
	maps.DeleteFunc(h.cursors, func(_ string, place spoken) bool { return place.line >= from })
	meta := metaOf(legionacp.KeyFrom, from)
	if len(messages) > 0 {
		maps.Copy(meta, metaOf(legionacp.KeyDeliveryIDs, messages))
	}
	maps.Copy(meta, writtenBy(back.Actor))
	h.say(legionacp.SessionRewound{SessionUpdate: legionacp.UpdateSessionRewound, Cursor: back.Cursor, Meta: meta})
	return messages
}

func (h *Hub) spoke(m spoken) {
	if n := len(h.messages); n > 0 {
		last := h.messages[n-1]
		if last.line = m.line; last == m {
			return
		}
	}
	h.messages = append(h.messages, m)
}

func (h *Hub) named(params json.RawMessage) json.RawMessage {
	line := about(params)
	switch {
	case line.Update.Kind == updateUserMessage:
		h.spoke(spoken{line: h.lines.last() + 1, session: line.Session, id: line.Update.Message})
	case line.Update.Kind == legionacp.UpdateCursor && line.Update.Capabilities.Rewind != nil:
		place, found := h.placeOf(line)
		if !found {
			return params
		}
		h.cursors[line.Update.Cursor] = place
		if place.delivery == "" {
			return params
		}
		known, err := inUpdate(params, metaOf(legionacp.KeyDeliveryID, place.delivery))
		if err != nil {
			h.log.Error("the agent's clients do not see which message can be taken back", "message", place.delivery, "error", err)
			return params
		}
		return known
	}
	return params
}

func (h *Hub) placeOf(line aboutLine) (place spoken, found bool) {
	after := func(m spoken) bool { return m.delivery != "" && m.delivery == h.asking.message }
	if anchor := line.Update.Anchor; anchor.Kind == "user_message" && anchor.Position == "before" {
		after = func(m spoken) bool { return m.id == anchor.Message }
	}
	for _, m := range h.messages {
		if !after(m) {
			continue
		}
		if m.delivery == h.asking.message && h.asking.from > 0 {
			m.line = min(m.line, h.asking.from)
		}
		if !found {
			place, found = m, true
		}
		if m.delivery == "" {
			continue
		}
		if place.delivery = m.delivery; m.actor != legionacp.ActorLegion {
			break
		}
	}
	return place, found
}

func (c *client) rewind(ctx context.Context, asked request) (any, *acp.RequestError) {
	var params legionacp.RewindParams
	if err := json.Unmarshal(asked.Params, &params); err != nil {
		return nil, invalid(err)
	}
	back := Rewind{Cursor: params.Cursor}
	if err := json.Unmarshal(params.Meta[legionacp.KeyHeadSeq], &back.Head); err != nil {
		return nil, invalid(fmt.Errorf("%s: %w", legionacp.KeyHeadSeq, err))
	}
	var refusal *acp.RequestError
	if back.Actor, refusal = c.may(params.SessionID, params.Meta); refusal != nil {
		return nil, refusal
	}
	return c.hub.agent.Rewind(ctx, back)
}
