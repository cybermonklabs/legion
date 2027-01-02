package acphub

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	optionsUpdate  = "config_option_update"
	modeUpdate     = "current_mode_update"
	subagentUpdate = "subagent_update"
	keptSubagents  = 64
)

var stateKinds = []string{
	"available_commands_update", optionsUpdate, modeUpdate,
	"plan", "plan_update", "session_info_update", subagentUpdate, "usage_update", legionacp.UpdateProgramState,
	legionacp.UpdateSessionRewound,
}

type topic struct{ session, kind, id string }

type standing struct {
	line   int64
	at     time.Time
	update fields
	ended  bool
}

type aboutLine struct {
	Session string `json:"sessionId"`
	Meta    struct {
		At int64 `json:"dev.theorem.legion/at"`
	} `json:"_meta"`
	Update struct {
		Kind     string `json:"sessionUpdate"`
		Subagent string `json:"sessionId"`
		State    struct {
			State string `json:"state"`
		} `json:"state"`
		Compaction   string `json:"compactionId"`
		Status       string `json:"status"`
		Message      string `json:"messageId"`
		Cursor       string `json:"cursorId"`
		Capabilities struct {
			Rewind *struct{} `json:"rewind"`
		} `json:"capabilities"`
		Anchor struct {
			Kind     string `json:"type"`
			Message  string `json:"messageId"`
			Position string `json:"position"`
		} `json:"anchor"`
	} `json:"update"`
}

func about(params json.RawMessage) (line aboutLine) {
	_ = json.Unmarshal(params, &line)
	return line
}

type compactionUpdate struct {
	Kind   string `json:"sessionUpdate"`
	ID     string `json:"compactionId"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

func (h *Hub) compacts(line aboutLine) {
	if line.Update.Kind != updateCompaction || line.Session != h.session {
		return
	}
	h.compaction = ""
	if line.Update.Status == "in_progress" {
		h.compaction = line.Update.Compaction
	}
}

func (h *Hub) change(line aboutLine, params json.RawMessage) (name topic, now standing, changes bool) {
	var sent struct {
		Update fields `json:"update"`
	}
	ours := h.session == "" || line.Session == h.session
	if !ours || !slices.Contains(stateKinds, line.Update.Kind) || json.Unmarshal(params, &sent) != nil {
		return topic{}, standing{}, true
	}
	name = topic{session: line.Session, kind: line.Update.Kind}
	switch name.kind {
	case subagentUpdate:
		name.id = line.Update.Subagent
	case legionacp.UpdateSessionRewound:
		name.id = line.Update.Cursor
	}
	now = h.state[name]
	update := make(fields, len(now.update)+len(sent.Update))
	maps.Copy(update, now.update)
	maps.Copy(update, sent.Update)
	changes = !maps.EqualFunc(update, now.update, same)
	now.update = update
	if state := line.Update.State.State; state != "" {
		now.ended = state == "idle"
	}
	return name, now, changes
}

func same(a, b json.RawMessage) bool {
	var x, y any
	return bytes.Equal(a, b) || json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

func (h *Hub) followMode(settings fields) {
	var options []acp.SessionConfigOption
	held, sent := h.state[topic{session: h.session, kind: modeUpdate}]
	if !sent || json.Unmarshal(settings["configOptions"], &options) != nil {
		return
	}
	for _, option := range options {
		if mode := option.Select; mode != nil && mode.Category != nil && *mode.Category == acp.SessionConfigOptionCategoryMode {
			now := acp.SessionCurrentModeUpdate{SessionUpdate: modeUpdate, CurrentModeId: acp.SessionModeId(mode.CurrentValue)}
			if encoded, err := encode(now.CurrentModeId); err == nil && !same(encoded, held.update["currentModeId"]) {
				h.say(now)
			}
		}
	}
}

func (h *Hub) keep(name topic, now standing) {
	if name.kind == "" {
		return
	}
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
	kept := slices.SortedFunc(maps.Values(h.state), func(a, b standing) int { return cmp.Compare(a.line, b.line) })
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
