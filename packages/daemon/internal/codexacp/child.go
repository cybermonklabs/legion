package codexacp

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"time"
)

const (
	childStartGrace    = 2 * time.Second
	childCompletedCall = "subagent-completed-"
	childStarting      = "starting"
)

type liveChild struct {
	thread string
	path   string
	turn   string
	mailed time.Time
	ended  map[string]bool
	file   *tail
	unread bool
}

func (c *liveChild) running() bool {
	return c.turn != "" || !c.mailed.IsZero() && time.Since(c.mailed) < childStartGrace
}

func (c *liveChild) stopped(turn string) bool {
	if c.ended[turn] {
		return false
	}
	c.ended[turn] = true
	if c.turn == turn || c.turn == childStarting {
		c.turn = ""
	}
	c.mailed = time.Time{}
	return true
}

func (w *Wakes) readChildren() {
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
		if turn <= child.thread {
			continue
		}
		switch record.Payload.Type {
		case "task_started":
			if !child.ended[turn] {
				child.turn, child.mailed = turn, time.Time{}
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
		w.ended = append(w.ended, endedItem{id: child.path, kind: runningSubagent, name: child.path, state: state})
	}
}
