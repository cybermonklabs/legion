package codexacp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"time"
)

const (
	childStartGrace    = 2 * time.Second
	childCompletedCall = "subagent-completed-"
	childStarting      = "starting"
	childLost          = "lost with the Codex process that ran it"
)

type liveChild struct {
	thread string
	path   string
	after  string
	turn   string
	mailed time.Time
	ended  map[string]bool
	owed   []string
	codex  []int
	file   *tail
	unread bool
}

func turnsSince(at time.Time) string {
	stamp := fmt.Sprintf("%012x", at.UnixMilli())
	return stamp[:8] + "-" + stamp[8:]
}

func (c *liveChild) running() bool {
	return c.turn != "" || time.Since(c.mailed) < childStartGrace
}

func (c *liveChild) stopped(turn string) bool {
	if c.ended[turn] {
		return false
	}
	c.ended[turn] = true
	if c.turn == turn || c.turn == childStarting {
		c.turn = ""
	}
	return true
}

func (w *Wakes) readChildren() {
	if slices.ContainsFunc(w.children, (*liveChild).running) {
		if codex, known := w.codex(); known {
			defer w.loseChildren(codex)
		}
	}
	for _, child := range w.children {
		if child.unread {
			continue
		}
		if err := w.readChild(child); err != nil {
			child.unread = true
			w.log.Warn("codex: a subagent's own thread cannot be read, so only Codex's updates tell its ends",
				"agentPath", child.path, "agentThreadId", child.thread, "error", err)
		}
	}
}

func (w *Wakes) readChild(child *liveChild) error {
	if child.file == nil {
		found, err := filepath.Glob(filepath.Join(w.sessions, "*", "*", "*", "rollout-*-"+child.thread+".jsonl"))
		if err != nil || len(found) == 0 {
			return err
		}
		child.file = &tail{path: found[0]}
	}
	lines, err := child.file.read()
	if err != nil {
		return err
	}
	for line := range bytes.Lines(lines) {
		var record struct {
			Type    string `json:"type"`
			Payload struct {
				Type   string  `json:"type"`
				Turn   string  `json:"turn_id"`
				Answer *string `json:"last_agent_message"`
			} `json:"payload"`
		}
		if !bytes.Contains(line, []byte(`"event_msg"`)) || json.Unmarshal(line, &record) != nil || record.Type != "event_msg" {
			continue
		}
		turn := record.Payload.Turn
		if turn <= child.after {
			continue
		}
		switch record.Payload.Type {
		case "task_started":
			if !child.ended[turn] {
				child.turn = turn
			}
		case "task_complete":
			state := "completed"
			if record.Payload.Answer == nil {
				state = "no answer"
			}
			w.childEnded(child, turn, state)
		case "turn_aborted":
			child.stopped(turn)
		}
	}
	return nil
}

func (w *Wakes) childEnded(child *liveChild, turn, state string) {
	if child.stopped(turn) {
		child.owed = append(child.owed, turn)
		w.ended = append(w.ended, endedItem{id: child.path, turn: turn, kind: runningSubagent, name: child.path, state: state})
	}
}

func (w *Wakes) answered(path string) string {
	for _, child := range w.children {
		if child.path == path && len(child.owed) != 0 {
			first := slices.Min(child.owed)
			child.owed = slices.DeleteFunc(child.owed, func(turn string) bool { return turn == first })
			return first
		}
	}
	return ""
}

func (w *Wakes) loseChildren(codex []int) {
	for _, child := range w.children {
		if len(child.codex) == 0 || !child.running() ||
			slices.ContainsFunc(child.codex, func(pid int) bool { return slices.Contains(codex, pid) }) {
			continue
		}
		child.turn, child.mailed, child.owed = "", time.Time{}, nil
		w.ended = append(w.ended, endedItem{id: child.path, turn: childLost, kind: runningSubagent, name: child.path, state: childLost})
	}
}
