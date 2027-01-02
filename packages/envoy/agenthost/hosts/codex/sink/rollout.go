package sink

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

type rollout struct {
	path    string
	dev     uint64
	ino     uint64
	offset  int64
	partial []byte
	running bool
	inputs  []shownInput
	bySum   map[[32]byte][]int
	hooks   []string
}

type shownInput struct {
	at      int64
	claimed bool
}

type rolloutRow struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type rolloutPayload struct {
	Type    string          `json:"type"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Meta    struct {
		Kinds json.RawMessage `json:"content_item_kinds"`
	} `json:"internal_chat_message_metadata_passthrough"`
}

func newRollout(path string) *rollout {
	return &rollout{path: path, bySum: map[[32]byte][]int{}}
}

func (v *rollout) reset() {
	v.offset, v.partial, v.running, v.inputs = 0, nil, false, nil
	v.bySum = map[[32]byte][]int{}
}

func (v *rollout) read() {
	info, err := os.Stat(v.path)
	if err != nil {
		return
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && (uint64(stat.Dev) != v.dev || stat.Ino != v.ino) {
		v.reset()
		v.dev, v.ino = uint64(stat.Dev), stat.Ino
	}
	if info.Size() < v.offset {
		v.reset()
	}
	if info.Size() == v.offset {
		return
	}
	file, err := os.Open(v.path)
	if err != nil {
		return
	}
	defer file.Close()
	if _, err := file.Seek(v.offset, io.SeekStart); err != nil {
		return
	}
	chunk, err := io.ReadAll(io.LimitReader(file, info.Size()-v.offset))
	if err != nil {
		return
	}
	v.offset += int64(len(chunk))
	data := append(v.partial, chunk...)
	for {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			break
		}
		v.row(data[:end])
		data = data[end+1:]
	}
	v.partial = append([]byte(nil), data...)
}

func (v *rollout) row(line []byte) {
	var row rolloutRow
	if json.Unmarshal(line, &row) != nil {
		return
	}
	var payload rolloutPayload
	if json.Unmarshal(row.Payload, &payload) != nil {
		return
	}
	switch {
	case row.Type == "event_msg" && payload.Type == "task_started":
		v.running = true
	case row.Type == "event_msg" && (payload.Type == "task_complete" || payload.Type == "turn_aborted"):
		v.running = false
	case row.Type == "response_item" && payload.Type == "message":
		var kinds []any
		if json.Unmarshal(payload.Meta.Kinds, &kinds) != nil {
			kinds = nil
		}
		switch payload.Role {
		case "user":
			if kinds == nil || containsKind(kinds, "user.text") {
				v.addInput(rowTime(row.Timestamp), words(payload.Content, kinds))
			}
		case "developer":
			var parts []struct {
				Text *string `json:"text"`
			}
			if json.Unmarshal(payload.Content, &parts) != nil {
				return
			}
			for index, part := range parts {
				if index < len(kinds) && kinds[index] == "hooks.additional_context" && part.Text != nil {
					v.hooks = append(v.hooks, *part.Text)
				}
			}
		}
	}
}

func containsKind(kinds []any, kind string) bool {
	for _, each := range kinds {
		if each == kind {
			return true
		}
	}
	return false
}

func words(content json.RawMessage, kinds []any) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var parts []struct {
		Text *string `json:"text"`
	}
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var spoken []string
	for index, part := range parts {
		if part.Text != nil && (kinds == nil || index < len(kinds) && kinds[index] == "user.text") {
			spoken = append(spoken, *part.Text)
		}
	}
	return strings.Join(spoken, "\n")
}

func rowTime(stamp string) int64 {
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		return 0
	}
	return at.UnixMilli()
}

func (v *rollout) addInput(at int64, text string) {
	sum := sha256.Sum256([]byte(text))
	v.bySum[sum] = append(v.bySum[sum], len(v.inputs))
	v.inputs = append(v.inputs, shownInput{at: at})
}

func (v *rollout) claim(text string, since int64) bool {
	for _, index := range v.bySum[sha256.Sum256([]byte(text))] {
		if input := &v.inputs[index]; !input.claimed && input.at >= since {
			input.claimed = true
			return true
		}
	}
	return false
}

func (v *rollout) takeHooks() []string {
	hooks := v.hooks
	v.hooks = nil
	return hooks
}
