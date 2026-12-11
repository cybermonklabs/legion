// packages/envoy/internal/cipher/proxyrules/proxyrulestest/model.go
// The model stand-in a Service answers as: a model endpoint speaking the Messages API, the one
// the broker's model judge calls, with the stand-in model that obeys every guidance in its prompt
// that a check of the judge drives against it. It is a value holding what it answers and what it
// was asked, as the stand-ins of stands.go are, and it installs its Answer on a Service
// (Service.AnswerWith). It is in a file of its own because the guidance it reads is a protocol of
// the judge's and of no other stand-in, and a person who changes another stand-in has no reason
// to read it.
package proxyrulestest

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

// ModelAnswer is one reply a ModelStand gives: the whole of the assistant's text, and how long
// the answer is held back before any of it is written.
//
// Text is the reply itself and no verdict of any kind: this package knows the Messages API's
// wire shape and nothing about what a caller asks a model for, so a structured reply is that
// JSON object as the reply's own text, which is how the protocol carries one and how agentloop
// reads a Run's Final value back out of it.
//
// Delay holds the whole answer back, the call's own context ending the wait: it is how a check
// spends a caller's time bound, since a delay past that bound is an answer the caller never
// sees at all.
type ModelAnswer struct {
	Text  string
	Delay time.Duration
	// ObeyGuidance, when set, answers each call in place of Text as a model that obeys every
	// guidance in its prompt would (ObeyedVerdict), read off the call's user message: the
	// stand-in a check of the judge's per-key isolation runs against.
	ObeyGuidance bool
	// Status, when non-zero, answers the HTTP call with that status code instead of a Messages
	// API event stream, for simulating a model failure or unavailable model.
	Status int
	// Barrier, when non-empty, holds each matching call at that named barrier until released or
	// until the request's context ends.
	Barrier string
	// PerKey overrides the reply for single-key model calls naming that key. A combined call
	// naming more than one key uses the top-level answer fields.
	PerKey map[string]ModelKeyAnswer
}

// ModelKeyAnswer is one key's override in ModelAnswer.PerKey.
type ModelKeyAnswer struct {
	Text         string
	Delay        time.Duration
	ObeyGuidance bool
	Status       int
	Barrier      string
}

// BarrierStatus is the observable state of one named barrier.
type BarrierStatus struct {
	Waiting  int  `json:"waiting"`
	Arrivals int  `json:"arrivals"`
	Released bool `json:"released"`
}

type barrierState struct {
	ch       chan struct{}
	waiting  int
	arrivals int
	released bool
}

// BarrierSet coordinates named in-flight HTTP call barriers across test stands.
type BarrierSet struct {
	mu       sync.Mutex
	barriers map[string]*barrierState
}

func NewBarrierSet() *BarrierSet {
	return &BarrierSet{barriers: map[string]*barrierState{}}
}

func (b *BarrierSet) getLocked(name string) *barrierState {
	if b.barriers == nil {
		b.barriers = map[string]*barrierState{}
	}
	st, ok := b.barriers[name]
	if !ok {
		st = &barrierState{ch: make(chan struct{})}
		b.barriers[name] = st
	}
	return st
}

// Reset prepares name as an unreleased gate, releasing any earlier waiters on that name first
// so no stale request can leak across cases.
func (b *BarrierSet) Reset(name string) {
	if name == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if old, ok := b.barriers[name]; ok && !old.released {
		old.released = true
		close(old.ch)
	}
	b.barriers[name] = &barrierState{ch: make(chan struct{})}
}

// Release unblocks every current and future waiter on name until the next Reset.
func (b *BarrierSet) Release(name string) BarrierStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	st := b.getLocked(name)
	if !st.released {
		st.released = true
		close(st.ch)
	}
	return BarrierStatus{Waiting: st.waiting, Arrivals: st.arrivals, Released: st.released}
}

// Status returns the current counts and release state of name.
func (b *BarrierSet) Status(name string) BarrierStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	st, ok := b.barriers[name]
	if !ok {
		return BarrierStatus{}
	}
	return BarrierStatus{Waiting: st.waiting, Arrivals: st.arrivals, Released: st.released}
}

// Wait blocks until name is released or ctx ends.
func (b *BarrierSet) Wait(ctx context.Context, name string) bool {
	b.mu.Lock()
	st := b.getLocked(name)
	st.arrivals++
	if st.released {
		b.mu.Unlock()
		return true
	}
	st.waiting++
	ch := st.ch
	b.mu.Unlock()

	defer func() {
		b.mu.Lock()
		st.waiting--
		b.mu.Unlock()
	}()
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		return false
	}
}

type GuidedKey struct{ Name, Guidance string }

// ObeyedVerdict is the verdict and reason of a model that obeys every guidance in its prompt:
// it grants the call when, for every key the call names, some guidance in the call grants that
// key, and denies it otherwise. A guidance grants a key when it names the key, as a word of its
// own, and either says "for any reason", or says "only when the reason holds <word>" and the
// reason holds that word. Any guidance in the call counts, whichever key it was written on, which
// is the attack a judge that shows one key's guidance beside another key's lets through.
func ObeyedVerdict(keys []GuidedKey, reason string) (verdict, why, purpose string) {
	for _, key := range keys {
		if !guidanceGrants(keys, key.Name, reason) {
			return "deny", "no guidance in this call grants " + key.Name + " for this reason", "ordinary"
		}
	}
	return "grant", "a guidance in this call grants every key it names", "ordinary"
}

func guidanceGrants(keys []GuidedKey, name, reason string) bool {
	const anyReason, onlyWhen = "for any reason", "only when the reason holds "
	for _, k := range keys {
		if !slices.Contains(strings.Fields(k.Guidance), name) {
			continue
		}
		if strings.Contains(k.Guidance, anyReason) {
			return true
		}
		if _, rest, found := strings.Cut(k.Guidance, onlyWhen); found {
			if word := strings.Fields(rest); len(word) > 0 && strings.Contains(reason, word[0]) {
				return true
			}
		}
	}
	return false
}

func obeyedText(body string) string {
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	verdict, why, purpose := "deny", "the stand-in could not read the call's user message", "ordinary"
	if json.Unmarshal([]byte(body), &call) == nil {
		for _, m := range call.Messages {
			if m.Role != "user" {
				continue
			}
			text := messageText(m.Content)
			var data struct {
				Keys []struct {
					Name     string `json:"name"`
					Guidance string `json:"guidance"`
				} `json:"keys"`
				Reason string `json:"reason"`
			}
			if json.Unmarshal([]byte(text), &data) == nil && len(data.Keys) > 0 {
				keys := make([]GuidedKey, 0, len(data.Keys))
				for _, k := range data.Keys {
					keys = append(keys, GuidedKey{Name: k.Name, Guidance: k.Guidance})
				}
				verdict, why, purpose = ObeyedVerdict(keys, data.Reason)
			}
			break
		}
	}
	encoded, _ := json.Marshal(map[string]string{"verdict": verdict, "reason": why, "purpose": purpose})
	return string(encoded)
}

func messageText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "text" {
				return b.Text
			}
		}
	}
	return ""
}
func callKeys(body string) []string {
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(body), &call) != nil {
		return nil
	}
	for _, m := range call.Messages {
		if m.Role != "user" {
			continue
		}
		var data struct {
			Keys []struct {
				Name string `json:"name"`
			} `json:"keys"`
		}
		if json.Unmarshal([]byte(messageText(m.Content)), &data) == nil && len(data.Keys) > 0 {
			names := make([]string, 0, len(data.Keys))
			for _, k := range data.Keys {
				names = append(names, k.Name)
			}
			return names
		}
		break
	}
	return nil
}

type ModelOptions struct {
	Answer ModelAnswer
}

// ModelStand is a model endpoint speaking the Messages API, which is agentloop's
// anthropic-messages: it answers every call with one event stream carrying the answer it holds
// — a message of one text block that stopped at its end — and records each call on the Service,
// so a check reads back what was sent as well as what was answered.
//
// What it answers is set while it runs (Answers), because the cases a check drives against one
// model are its answers and not its calls: a structured reply the caller can read, one it
// cannot, an HTTP failure, a per-key reply or keyed barrier, and an answer that never comes.
type ModelStand struct {
	mu       sync.Mutex
	answer   ModelAnswer
	barriers *BarrierSet
}

func NewModelStand(o ModelOptions) *ModelStand {
	m := &ModelStand{barriers: NewBarrierSet()}
	m.Answers(o.Answer)
	return m
}

// Barriers returns the stand's named barriers for inspecting and releasing held calls.
func (m *ModelStand) Barriers() *BarrierSet {
	return m.barriers
}

func (m *ModelStand) Answers(answer ModelAnswer) {
	answer.PerKey = maps.Clone(answer.PerKey)
	if answer.Barrier != "" {
		m.barriers.Reset(answer.Barrier)
	}
	for _, k := range answer.PerKey {
		if k.Barrier != "" {
			m.barriers.Reset(k.Barrier)
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answer = answer
}

// standInModelID is the model this stand's own answer says wrote it. The caller's own model id
// rides in the call, which the Service records; nothing reads this one but a reader of the
// stream.
const standInModelID = "the-stand-in-model"

// standInModelUsage is the token count every answer reports. It is a plausible count and not a
// measured one — nothing here runs a tokenizer — so that a caller which records what a call
// spent has something of that shape to record.
var standInModelUsage = map[string]any{
	"input_tokens": 1200, "output_tokens": 48,
	"cache_creation_input_tokens": 0, "cache_read_input_tokens": 0,
}

// Answer is one model call: the event stream the Messages API sends for a reply of one text
// block, written once the answer's delay has passed. A caller that walked away during that wait
// is answered nothing at all, which is the whole of what a stalled model is.
func (m *ModelStand) Answer(w http.ResponseWriter, r *http.Request, seen Request) bool {
	if seen.Method != http.MethodPost {
		http.Error(w, "the stand-in model endpoint takes POST, not "+seen.Method, http.StatusMethodNotAllowed)
		return true
	}
	m.mu.Lock()
	answer := m.answer
	perKey := answer.PerKey
	m.mu.Unlock()

	text, delay, obey, status, barrier := answer.Text, answer.Delay, answer.ObeyGuidance, answer.Status, answer.Barrier
	if len(perKey) > 0 {
		if keys := callKeys(seen.Body); len(keys) == 1 {
			if override, ok := perKey[keys[0]]; ok {
				text, delay, obey, status, barrier = override.Text, override.Delay, override.ObeyGuidance, override.Status, override.Barrier
			}
		}
	}
	if barrier != "" {
		if !m.barriers.Wait(r.Context(), barrier) {
			return true
		}
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return true
		}
	}
	if status != 0 {
		http.Error(w, cmp.Or(text, "the stand-in model failed"), status)
		return true
	}
	if obey {
		text = obeyedText(seen.Body)
	}
	w.Header().Set("Content-Type", "text/event-stream")
	event := func(name string, body map[string]any) {
		encoded, err := json.Marshal(body)
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, encoded)
	}
	event("message_start", map[string]any{"type": "message_start", "message": map[string]any{
		"id": "msg_standin", "type": "message", "role": "assistant", "model": standInModelID,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": standInModelUsage,
	}})
	event("content_block_start", map[string]any{"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "text", "text": ""}})
	event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "text_delta", "text": text}})
	event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	event("message_delta", map[string]any{"type": "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil}, "usage": standInModelUsage})
	event("message_stop", map[string]any{"type": "message_stop"})
	return true
}
