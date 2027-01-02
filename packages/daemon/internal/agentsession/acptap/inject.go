package acptap

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

type Inject struct {
	AfterResponseTo string
	Frames          [][]byte
}

const SessionPlaceholder = "${sessionId}"

func ParseInject(spec string) (Inject, error) {
	rest, ok := strings.CutPrefix(spec, "after-response:")
	method, file, found := strings.Cut(rest, "=")
	if !ok || !found || method == "" || file == "" {
		return Inject{}, fmt.Errorf("inject %q is not after-response:<method>=<file.jsonl>", spec)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return Inject{}, fmt.Errorf("inject %q: %w", spec, err)
	}
	inject := Inject{AfterResponseTo: method}
	n := 0
	for line := range bytes.Lines(data) {
		n++
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			return Inject{}, fmt.Errorf("inject %q: line %d of %s is not JSON", spec, n, file)
		}
		inject.Frames = append(inject.Frames, line)
	}
	if len(inject.Frames) == 0 {
		return Inject{}, fmt.Errorf("inject %q: %s holds no frame", spec, file)
	}
	return inject, nil
}

type pendingInject struct {
	Inject
	id      []byte
	session string
	fired   bool
}

type rpc struct {
	ID     json.RawMessage `json:"id"`
	Method *string         `json:"method"`
	Params json.RawMessage `json:"params"`
}

func (t *tap) noteRequest(frame []byte) {
	t.injMu.Lock()
	defer t.injMu.Unlock()
	var msg *rpc
	for _, inject := range t.injects {
		if inject.id != nil {
			continue
		}
		if msg == nil {
			msg = &rpc{}
			if json.Unmarshal(frame, msg) != nil {
				return
			}
		}
		if msg.Method != nil && *msg.Method == inject.AfterResponseTo && msg.ID != nil {
			var params struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(msg.Params, &params)
			inject.id, inject.session = compact(msg.ID), params.SessionID
		}
	}
}

func (t *tap) firedBy(frame []byte) [][]byte {
	t.injMu.Lock()
	defer t.injMu.Unlock()
	var msg *rpc
	var frames [][]byte
	for _, inject := range t.injects {
		if inject.id == nil || inject.fired {
			continue
		}
		if msg == nil {
			msg = &rpc{}
			if json.Unmarshal(frame, msg) != nil || msg.Method != nil || msg.ID == nil {
				return nil
			}
		}
		if !bytes.Equal(compact(msg.ID), inject.id) {
			continue
		}
		inject.fired = true
		quoted, _ := json.Marshal(inject.session)
		session := quoted[1 : len(quoted)-1]
		for _, f := range inject.Frames {
			frames = append(frames, bytes.ReplaceAll(f, []byte(SessionPlaceholder), session))
		}
	}
	return frames
}

func compact(raw json.RawMessage) []byte {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return raw
	}
	return b.Bytes()
}
