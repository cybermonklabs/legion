package driver

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func TestReplayRefusesUnknownEvent(t *testing.T) {
	s := &session{}
	if _, err := s.translate(event.Event{Kind: "future_session_event", Seq: 1, Body: []byte(`{}`)}, event.RefusalStreak{}); err == nil {
		t.Fatal("replay silently accepted an unknown event kind")
	}
}

func FuzzReplayStoredEvents(f *testing.F) {
	f.Add([]byte(`[{"Kind":"input","Body":{"wake":true}},{"Kind":"turn_started","Body":{"turn":1}}]`))
	f.Add([]byte(`[{"Kind":"tool_started","Body":{"call_id":"unplanned","executor_id":"x"}}]`))
	f.Add([]byte(`[{"Kind":"checkpoint","Body":{"covers_to_seq":0,"core_state":"AA=="}}]`))
	f.Add([]byte(`[{"Kind":"input","Version":1,"Body":{}}]`))
	f.Add([]byte(`[{"Kind":"future_event","Body":null}]`))
	registry, err := tools.NewRegistry()
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, wire []byte) {
		var tail []event.Event
		if len(wire) > 64<<10 || json.Unmarshal(wire, &tail) != nil {
			return
		}
		var snap sessionlog.Snapshot
		for i := range tail {
			ev := &tail[i]
			body, err := event.ValidBody(ev.Body)
			if err != nil {
				return // These bytes cannot be stored through the log.
			}
			ev.Body, ev.Seq = body, int64(i+1)
			if ev.Kind == event.KindCheckpoint {
				snap.Checkpoint = ev
			}
		}
		snap.Tail = tail
		s := &session{
			d: &Driver{live: noLive{}, tools: registry}, lease: &lease{epoch: -1},
			planned: map[core.CallID]event.ToolPlanned{}, replyCalls: map[core.CallID]event.Item{},
			startedOn: map[core.CallID]string{},
		}
		err := s.restoreReplay(snap)
		if err == nil {
			err = s.replay(snap)
		}
		for _, ev := range tail {
			if (ev.Version != 0 || !ev.Kind.Valid() || ev.Kind == event.KindOutputChunk) && err == nil {
				t.Fatalf("replay accepted unsupported seq %d kind %q version %d", ev.Seq, ev.Kind, ev.Version)
			}
		}
	})
}
