package acphub

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"time"
)

const (
	optionsUpdate  = "config_option_update"
	subagentUpdate = "subagent_update"
	keptSubagents  = 64
)

var stateKinds = []string{
	"available_commands_update", optionsUpdate, "current_mode_update",
	"plan", "plan_update", "session_info_update", subagentUpdate, "usage_update",
}

type topic struct{ session, kind, subagent string }

type standing struct {
	line   int64
	at     time.Time
	update fields
	ended  bool
}

type aboutLine struct {
	Session string `json:"sessionId"`
	Update  struct {
		Kind     string `json:"sessionUpdate"`
		Subagent string `json:"sessionId"`
		State    struct {
			State string `json:"state"`
		} `json:"state"`
	} `json:"update"`
}

func about(params json.RawMessage) (line aboutLine) {
	_ = json.Unmarshal(params, &line)
	return line
}

func (h *Hub) keep(params json.RawMessage, at time.Time) {
	line := about(params)
	if !slices.Contains(stateKinds, line.Update.Kind) {
		return
	}
	name := topic{session: line.Session, kind: line.Update.Kind}
	if name.kind == subagentUpdate {
		name.subagent = line.Update.Subagent
	}
	var held struct {
		Update fields `json:"update"`
	}
	if json.Unmarshal(params, &held) != nil {
		return
	}
	before := h.state[name]
	now := standing{line: h.lines.last(), at: at, update: maps.Clone(before.update), ended: before.ended}
	if state := line.Update.State.State; state != "" {
		now.ended = state == "idle"
	}
	if now.update == nil {
		now.update = make(fields, len(held.Update))
	}
	maps.Copy(now.update, held.Update)
	h.state[name] = now
	if name.kind == subagentUpdate {
		h.dropEndedSubagent(name.session)
	}
}

func (h *Hub) dropEndedSubagent(session string) {
	var oldest topic
	subagents, line := 0, int64(0)
	for name, held := range h.state {
		if name.session != session || name.kind != subagentUpdate {
			continue
		}
		subagents++
		if held.ended && (line == 0 || held.line < line) {
			oldest, line = name, held.line
		}
	}
	if subagents > keptSubagents && line != 0 {
		delete(h.state, oldest)
	}
}

func (h *Hub) standing() []json.RawMessage {
	var kept []standing
	for name, now := range h.state {
		if name.session == h.session {
			kept = append(kept, now)
		}
	}
	slices.SortFunc(kept, func(a, b standing) int { return cmp.Compare(a.line, b.line) })
	updates := make([]json.RawMessage, 0, len(kept))
	for _, now := range kept {
		params, err := encode(notification{h.session, now.update})
		if err == nil {
			params, err = number(params, now.line, now.at)
		}
		if err != nil {
			h.log.Error("a client that joins does not get a part of the state", "error", err)
			continue
		}
		updates = append(updates, params)
	}
	return updates
}
