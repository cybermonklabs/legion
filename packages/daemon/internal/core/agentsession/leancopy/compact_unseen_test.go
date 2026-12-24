package leancopy_test

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// coversUnseen feeds a run's events to step and checks each Compact against the events alone: no
// CoversTo may pass the request seq of the newest answered model reply (one with no fault, cut at
// its output limit, or at the tool-refusal limit), since the model has read nothing after it.
// checked counts the Compacts; past counts those asked for while the log held an event after that
// request seq, the case the rule decides.
func coversUnseen(step stepFn, name string, r run) (checked, past int, faults []string) {
	s := r.start
	shown := r.start.Shown
	for i, e := range r.events {
		if reply, ok := e.(agentsession.Reply); ok && (reply.Fault == agentsession.FaultNone ||
			reply.Fault == agentsession.FaultOutputLimit || reply.Fault == agentsession.FaultRefusedLoop) {
			shown = max(shown, reply.RequestSeq)
		}
		next, effects := step(s, e)
		for _, effect := range effects {
			c, ok := effect.(agentsession.Compact)
			if !ok {
				continue
			}
			checked++
			if s.Seq > shown {
				past++
			}
			if c.CoversTo > shown {
				faults = append(faults, fmt.Sprintf("%s: events[%d] %T: Compact covers %d, above %d, the newest request a reply answered",
					name, i, e, c.CoversTo, shown))
			}
		}
		s = next
	}
	return checked, past, faults
}

// No checkpoint the step asks for covers an event no answered model request held, over the
// generated valid runs and the saved schedules: a result the model has not read (a may_have_run
// warning included) stays after the checkpoint, word for word.
func TestCompactCoversOnlyWhatTheModelRead(t *testing.T) {
	var checked, past int
	check := func(name string, r run) {
		n, p, faults := coversUnseen(agentsession.Step, name, r)
		checked, past = checked+n, past+p
		for _, f := range faults {
			t.Error(f)
		}
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength))
	}
	for name, r := range schedules(t) {
		check("schedule "+name, r)
	}
	if past == 0 {
		t.Fatalf("UNKNOWN: no checkpoint was asked for while the log held an event after the newest answered request (%d asked for), so the check saw nothing", checked)
	}
	t.Logf("checked %d checkpoints asked for, %d of them with events after the newest answered request", checked, past)
}

// A compaction asked for before the model reads a call's result leaves the result out of the
// checkpoint: the reply at 3 answered the request that held seq 2, and the result at 6 (a
// may_have_run warning) comes after it, so the checkpoint covers up to 2, not 6.
func TestCompactLeavesAnUnreadResultAfterTheCheckpoint(t *testing.T) {
	s := agentsession.State{}
	for _, e := range []agentsession.Event{
		agentsession.Input{Seq: 1, Wake: true},
		agentsession.TurnStarted{Seq: 2, Turn: 1},
		agentsession.Reply{Seq: 3, Turn: 1, Step: 1, RequestSeq: 2,
			Calls: []agentsession.ToolCall{{ID: "c1", Placement: agentsession.PlaceExecutor}}},
		agentsession.ToolPlanned{Seq: 4, Call: "c1"},
		agentsession.ToolStarted{Seq: 5, Call: "c1"},
		agentsession.ToolResult{Seq: 6, Call: "c1", Status: agentsession.ResultMayHaveRun},
	} {
		s, _ = agentsession.Step(s, e)
	}
	if !s.Calling || s.Step != 2 {
		t.Fatalf("after the result the state is %+v; want step 2's model call open", s)
	}
	_, effects := agentsession.Step(s, agentsession.ContextFull{Method: "shake"})
	want := agentsession.Compact{Method: "shake", CoversTo: 2}
	if len(effects) != 1 || effects[0] != want {
		t.Fatalf("ContextFull asks for %v; want [%+v], which leaves the unread result at 6 after the checkpoint", effects, want)
	}
}
