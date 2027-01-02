package driver

import (
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/tools"
	core "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
)

func TestReplayRefusesUnknownEvent(t *testing.T) {
	s := &session{}
	if _, err := s.translate(replayEvent{Event: event.Event{Kind: "future_session_event", Seq: 1, Body: []byte(`{}`)}}, event.RefusalStreak{}); err == nil {
		t.Fatal("replay silently accepted an unknown event kind")
	}
}

func TestSharedStorePanicIsNotASessionFault(t *testing.T) {
	for _, tc := range []struct {
		site string
		want bool
	}{
		{"github.com/jackc/pgx/v5/pgxpool.(*Pool).Acquire", true},
		{"github.com/sjawhar/legion/daemon/internal/platform/pg.(*Pool).Write", true},
		{"github.com/sjawhar/legion/daemon/internal/agentsession/driver.(*session).feed", false},
	} {
		if got := sharedStorePanic(tc.site); got != tc.want {
			t.Errorf("shared store panic at %q: got %v, want %v", tc.site, got, tc.want)
		}
	}
}

// A panic inside the database pool, here a nil pool's Stat, goes on past the session's boundary,
// so the process stops and no session is charged with it. Control: a boundary that returns it as
// the session's fault leaves the outer recover nothing.
func TestAPanicInThePoolStopsTheProcess(t *testing.T) {
	var outer any
	var charged error
	func() {
		defer func() { outer = recover() }()
		func() {
			defer catchSessionPanic(&charged)
			(*pgxpool.Pool)(nil).Stat()
		}()
	}()
	if _, shared := outer.(sharedPanic); !shared || charged != nil {
		t.Fatalf("a pool panic reached the outer recover as %#v and was charged as %v; want a sharedPanic and no charge", outer, charged)
	}
}

func FuzzReplayStoredEvents(f *testing.F) {
	f.Add([]byte(`[{"Kind":"input","Body":{"wake":true}},{"Kind":"turn_started","Body":{"turn":1}}]`))
	f.Add([]byte(`[{"Kind":"tool_started","Body":{"call_id":"unplanned","executor_id":"x"}}]`))
	f.Add([]byte(`[{"Kind":"checkpoint","Body":{"covers_to_seq":0,"core_state":"AA=="}}]`))
	f.Add([]byte(`[{"Kind":"input","Version":1,"Body":{}}]`))
	f.Add([]byte(`[{"Kind":"future_event","Body":null}]`))
	f.Add([]byte(`[{"Session":"0192de38-43cd-7cda-bfd6-06c742ed6b04","Kind":"tool_planned","Body":{"call_id":"c"}},{"Kind":"input","Body":{"wake":true}}]`))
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
		if len(tail) != 0 {
			snap.Head.Spec.Parent = &tail[0].Session
		}
		snap.Head.State = sessionlog.StateOpen
		if len(wire)%2 != 0 {
			snap.Head.State = sessionlog.StateEnded
		}
		for i := range tail {
			ev := &tail[i]
			body, err := event.ValidBody(ev.Body)
			if err != nil {
				return
			}
			ev.Body, ev.Seq = body, int64(i+1)
			if ev.Kind == event.KindCheckpoint {
				snap.Checkpoint = ev
			}
			if i%2 == 0 && (ev.Kind == event.KindToolPlanned || ev.Kind == event.KindToolStarted) {
				snap.Calls = append(snap.Calls, *ev)
			} else {
				snap.Tail = append(snap.Tail, *ev)
			}
		}
		s := &session{
			d: &Driver{live: noLive{}, tools: registry}, lease: &lease{epoch: -1},
			head:    snap.Head,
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
