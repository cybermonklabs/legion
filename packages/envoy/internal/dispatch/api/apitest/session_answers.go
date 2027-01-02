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

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/presence"
)

const (
	AnswersSession = "session-answers"
	AnswersOther   = "session-other"
)

func AnswersActor(session string) map[string]any {
	return map[string]any{"kind": "session", "id": session}
}

type UnclaimedRoles struct{}

func (UnclaimedRoles) Holder(context.Context, string) (dispatchenvoy.RoleHolder, error) {
	return dispatchenvoy.RoleHolder{}, dispatchenvoy.ErrNoRoleHolder
}

func (UnclaimedRoles) Session(context.Context, string) (dispatchenvoy.Session, error) {
	return dispatchenvoy.Session{}, dispatchenvoy.ErrNotFound
}

// Send answers that the message is kept for the role's next holder.
func (UnclaimedRoles) Send(_ context.Context, request rolesend.Request) rolesend.Answer {
	return rolesend.Answer{Outcome: rolesend.Stored, EventID: request.Envelope.EventID}
}

// HeldRoles resolves each role to the session that Hold gave it last, and every other role as one that nobody claims.
type HeldRoles struct {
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

// Send answers that the role's holder has the message, or that it is kept where no live session holds the role.
func (h *HeldRoles) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	holder := h.Of(request.Role)
	if held, err := h.Session(ctx, holder); holder == "" || err != nil || held.State != dispatchenvoy.StateLive {
		return UnclaimedRoles{}.Send(ctx, request)
	}
	return rolesend.Answer{Outcome: rolesend.Delivered, EventID: request.Envelope.EventID, Holder: holder}
}

func (h *HeldRoles) Of(role string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.holders[role]
}

func (h *HeldRoles) Holder(_ context.Context, role string) (dispatchenvoy.RoleHolder, error) {
	holder := h.Of(role)
	if holder == "" {
		return dispatchenvoy.RoleHolder{}, dispatchenvoy.ErrNoRoleHolder
	}
	return dispatchenvoy.RoleHolder{SessionID: holder}, nil
}

func (h *HeldRoles) Session(_ context.Context, sessionID string) (dispatchenvoy.Session, error) {
	h.mu.Lock()
	lastSeen, silent := h.silent[sessionID]
	h.mu.Unlock()
	if !silent {
		return liveSession(sessionID), nil
	}
	seen := presence.PresenceEntry{StoredAt: time.UnixMilli(lastSeen)}
	state := presence.SessionPresence{Present: true, Entries: []presence.PresenceEntry{seen}}.StateAt(time.Now())
	if state == dispatchenvoy.StateGone {
		return dispatchenvoy.Session{}, dispatchenvoy.ErrNotFound
	}
	return dispatchenvoy.Session{SessionID: sessionID, State: string(state), LastSeen: lastSeen}, nil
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
