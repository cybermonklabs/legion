package e2e

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestG12NewWindowAfterRewind(t *testing.T) {
	forEachMode(t, checkG12NewWindowAfterRewind)
}

func checkG12NewWindowAfterRewind(t *testing.T, m mode) {
	const kept = "G12-KEPT-NOTES"
	const abandoned = "G12-ABANDONED-NOTES"
	const branch = "G12-ABANDONED-FACT"
	const waiting = "G12-UNREAD-AFTER-REWIND"
	const inFlight = "g12 answer without seeing the new input"
	const recall = "g12 reopen and read the new window"
	notes := func(rule, prompt, text string) mockFields {
		return compactionRule(rule, prompt, mockFields{"calls": []mockFields{{"name": "notes", "input": mockFields{"text": text}}}}, mockFields{"text": "notes saved"})
	}
	r, c, sid := startCompactionCase(t, m, "anthropic-messages", false, nil, []mockFields{
		notes("g12-kept", "save retained notes", kept),
		notes("g12-abandoned", branch, abandoned),
		compactionRule("g12-inflight", inFlight, mockFields{"text": "first reply after the rewind", "delay_ms": 2000}),
	})
	compactionPrompt(t, c, sid, "save retained notes")
	point := r.forkTurnEnd(sid, 1).Seq
	compactionPrompt(t, c, sid, branch)
	before := r.events(sid)
	if !slices.ContainsFunc(before, func(ev event.Event) bool {
		return ev.Kind == event.KindDocRevision && ev.Seq < point && bytes.Contains(ev.Body, []byte(kept))
	}) || !slices.ContainsFunc(before, func(ev event.Event) bool {
		return ev.Kind == event.KindDocRevision && ev.Seq > point && bytes.Contains(ev.Body, []byte(abandoned))
	}) {
		t.Fatal("fixture did not commit a note revision on each side of the cut")
	}
	head := r.forkState(c, sid).HeadSeq
	if got := forkExtension[legionacp.RewindResult](r, c, legionacp.MethodRewind, rewindParams(sid, point, head)); !got.Rewound {
		t.Fatalf("rewind did not commit: %+v", got)
	}
	turn := c.prompt(sid, inFlight, "g12-in-flight")
	r.waitModelStart(inFlight)
	unread := g12QuietInput(t, r, sid, waiting)
	if end, err := turn.end(time.Minute); err != nil || end.Code != string(event.CodeDone) {
		t.Fatalf("first post-rewind turn failed: %+v, %v", end, err)
	}
	if !slices.ContainsFunc(r.events(sid), func(ev event.Event) bool {
		if ev.Seq <= unread || ev.Kind != event.KindModelReply {
			return false
		}
		reply := decode[event.ModelReply](t, ev)
		return reply.Fault == nil && reply.RequestSeq > head && reply.RequestSeq < unread
	}) {
		t.Fatal("fixture did not commit the unread input after request assembly and before its reply")
	}
	cp, _ := mustCompact(t, r, sid, "new_window", event.MethodNewWindow, r.events(sid))
	if cp.CoversToSeq >= unread {
		t.Fatalf("new window covered the unread event %d at %d", unread, cp.CoversToSeq)
	}
	compactionPrompt(t, c, sid, recall)
	wire := readBTWWire(t, g12ModelRequest(t, r, recall, "d8-model", ""))
	count := func(text string) int {
		n := 0
		for _, items := range [...][]json.RawMessage{wire.Messages, wire.Input} {
			for _, item := range items {
				n += bytes.Count(item, []byte(text))
			}
		}
		return n
	}
	if count(abandoned) != 0 || count(branch) != 0 {
		t.Fatal("new-window request replayed an abandoned branch fact")
	}
	if n := count(kept); n != 1 {
		t.Fatalf("new-window request carried retained notes %d times, want once", n)
	}
	if n := count(waiting); n != 1 {
		t.Fatalf("new-window request carried the unread input %d times, want once", n)
	}
}

func g12QuietInput(t *testing.T, r *rig, sid uuid.UUID, text string) int64 {
	t.Helper()
	in, err := event.New(event.KindInput, event.AuthorGateway, event.Input{
		Source: event.SourceACP, DeliveryID: text, Items: []event.Item{event.Text(event.RoleUser, text)},
	})
	if err != nil {
		t.Fatal(err)
	}
	seq, _, err := r.log.AppendInput(r.ctx, sid, event.Person("e2e-owner@example.com"), in, sessionlog.AppendOpts{})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}
