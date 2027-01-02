//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

const (
	AnswersSession = "session-answers"
	AnswersOther   = "session-other"
)

func AnswersActor(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
}

type UnclaimedRoles struct{ roleresolution.Windows }

func (UnclaimedRoles) RoleClaim(context.Context, string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{}, nil
}

// Holder is read only for a claimed role, so here it answers that no record stands.
func (UnclaimedRoles) Holder(context.Context, string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{}, natsgo.ErrKeyNotFound
}

func (UnclaimedRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

// HeldRoles resolves each role to the session that Hold gave it last, and every other role as one that nobody claims.
type HeldRoles struct {
	roleresolution.Windows
	mu      sync.Mutex
	holders map[string]string
	silent  map[string]int64
}

func (h *HeldRoles) Hold(role, session string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.holders == nil {
		h.holders = map[string]string{}
	}
	h.holders[role] = session
}

// Silence makes session a holder that does not answer, last seen at lastSeen, or one that no record dates where that is 0.
func (h *HeldRoles) Silence(session string, lastSeen int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.silent == nil {
		h.silent = map[string]int64{}
	}
	h.silent[session] = lastSeen
}

func (h *HeldRoles) Of(role string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.holders[role]
}

func (h *HeldRoles) RoleClaim(_ context.Context, role string) (roleresolution.RoleClaim, error) {
	return roleresolution.RoleClaim{HolderSessionID: h.Of(role)}, nil
}

func (h *HeldRoles) Holder(_ context.Context, id string) (roleresolution.SessionEntry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	lastSeen, silent := h.silent[id]
	if !silent {
		lastSeen = time.Now().UnixMilli()
	}
	return roleresolution.SessionEntry{SessionID: id, UpdatedAt: lastSeen}, nil
}

func (*HeldRoles) LastSeenEntry(context.Context, string) roleresolution.SessionEntry {
	return roleresolution.SessionEntry{}
}

func (p *RecordingOutboxPublisher) CopiesOf(t *testing.T, eventType, id string) map[string]contracts.Envelope {
	t.Helper()
	p.Mu.Lock()
	defer p.Mu.Unlock()
	copies := map[string]contracts.Envelope{}
	for _, item := range p.Items {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				ID any `json:"id"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope handed on %s: %v", item.Topic, err)
		}
		if event.Type != eventType || event.Payload.ID != id {
			continue
		}
		if _, twice := copies[item.Topic]; twice {
			t.Fatalf("the %s about %s was handed on %s twice", eventType, id, item.Topic)
		}
		copies[item.Topic] = item
	}
	return copies
}

func (p *RecordingOutboxPublisher) HandedOn(topic string) []contracts.Envelope {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	var handed []contracts.Envelope
	for _, item := range p.Items {
		if item.Topic == topic {
			handed = append(handed, item)
		}
	}
	return handed
}

var askReplyVarying = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})` +
	`|(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2}))` +
	`|"issued_at": (\d+)` +
	`|dispatch-(\d+)|"source_event_id": "(\d+)"|\\"id\\":(\d+)` +
	`|\\"seq\\":(\d+)`)

var askReplyVaryingKinds = []string{1: "uuid", 2: "time", 3: "millis", 4: "event", 5: "event", 6: "event", 7: "seq"}

func NormalizeAskReplyFixture(encoded []byte) []byte {
	epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	placeholders := map[string]string{}
	counts := map[string]int{}
	placeholder := func(kind, value string) string {
		if known, ok := placeholders[kind+" "+value]; ok {
			return known
		}
		counter := kind
		if kind == "millis" {
			counter = "time"
		}
		counts[counter]++
		n := counts[counter]
		var stand string
		switch kind {
		case "uuid":
			stand = fmt.Sprintf("00000000-0000-4000-8000-%012d", n)
		case "time":
			stand = epoch.Add(time.Duration(n) * time.Second).Format(time.RFC3339)
		case "millis":
			stand = strconv.FormatInt(epoch.Add(time.Duration(n)*time.Second).UnixMilli(), 10)
		default:
			stand = strconv.Itoa(n)
		}
		placeholders[kind+" "+value] = stand
		return stand
	}
	var normalized []byte
	last := 0
	for _, match := range askReplyVarying.FindAllSubmatchIndex(encoded, -1) {
		for group := 1; group < len(askReplyVaryingKinds); group++ {
			start, end := match[2*group], match[2*group+1]
			if start < 0 {
				continue
			}
			normalized = append(normalized, encoded[last:start]...)
			normalized = append(normalized, placeholder(askReplyVaryingKinds[group], string(encoded[start:end]))...)
			last = end
			break
		}
	}
	return append(normalized, encoded[last:]...)
}
