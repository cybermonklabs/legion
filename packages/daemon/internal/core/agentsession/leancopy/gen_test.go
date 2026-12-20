package leancopy_test

import (
	"fmt"
	"math/rand/v2"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// source draws the generator's choices: from a seeded generator, or from a fuzz input's bytes.
type source interface {
	intn(n int) int
	done() bool
}

type randSource struct{ r *rand.Rand }

func (s randSource) intn(n int) int { return s.r.IntN(n) }
func (s randSource) done() bool     { return false }

type byteSource struct {
	b []byte
	i int
}

func (s *byteSource) intn(n int) int {
	if s.i >= len(s.b) {
		return 0
	}
	v := int(s.b[s.i]) % n
	s.i++
	return v
}

func (s *byteSource) done() bool { return s.i >= len(s.b) }

// The fixed seeds the comparison and the pair check run, so each run sees the same events.
const (
	seedBase  uint64 = 9156
	seedCount        = 600
	runLength        = 80
)

func seeded(seed uint64) source { return randSource{rand.New(rand.NewPCG(seed, 9156))} }

// run is a start state and the events a driver could feed to Step after it.
type run struct {
	start  agentsession.State
	events []agentsession.Event
}

// generate draws a run as a driver and its log would make it: mostly the log events that confirm or
// answer the effects Step asked for, with inputs, cancels, restarts and compactions among them, and
// now and then an event no correct log holds (a repeat, an old seq, an unknown call), since Step
// must agree with its copy on every event.
func generate(src source, length int) run {
	g := &gen{src: src}
	if src.intn(3) == 0 {
		g.add(agentsession.Opened{Parent: g.pick("", "parent-1", "père")})
	}
	for len(g.events) < length && !src.done() {
		g.next()
	}
	return run{start: g.start, events: g.events}
}

type gen struct {
	src    source
	start  agentsession.State
	s      agentsession.State
	seq    int64
	calls  int
	owed   []agentsession.Effect
	events []agentsession.Event
}

func (g *gen) pick(options ...string) string { return options[g.src.intn(len(options))] }

func (g *gen) nextSeq() int64 {
	g.seq++
	return g.seq
}

// add feeds e to Step and keeps each effect a later event may answer.
func (g *gen) add(e agentsession.Event) {
	g.events = append(g.events, e)
	next, effects := agentsession.Step(g.s, e)
	g.s = next
	g.owed = append(g.owed, effects...)
}

func (g *gen) callID() agentsession.CallID {
	if g.calls > 0 && g.src.intn(20) == 0 {
		return agentsession.CallID(fmt.Sprintf("call-%d", g.src.intn(g.calls)+1))
	}
	g.calls++
	if g.src.intn(10) == 0 {
		return agentsession.CallID(fmt.Sprintf("appel-é-%d", g.calls))
	}
	return agentsession.CallID(fmt.Sprintf("call-%d", g.calls))
}

func (g *gen) next() {
	switch choice := g.src.intn(20); {
	case choice < 11 && len(g.owed) > 0:
		i := g.src.intn(len(g.owed))
		e := g.owed[i]
		g.owed = slices.Delete(slices.Clone(g.owed), i, i+1)
		g.answer(e)
	case choice < 13:
		g.add(agentsession.Input{Seq: g.nextSeq(), Wake: g.src.intn(4) != 0})
	case choice == 13 && g.src.intn(4) == 0:
		g.add(agentsession.LimitReached{Turn: g.s.Turn})
	case choice == 13 && g.src.intn(12) == 0:
		g.add(agentsession.CloseRequested{Seq: g.nextSeq()})
	case choice == 13:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case choice == 14:
		g.restart()
	case choice == 15 && g.src.intn(3) == 0:
		g.add(agentsession.CompactFailed{})
	case choice == 15:
		g.add(agentsession.ContextFull{Method: g.pick("shake", "soft")})
	case choice == 16 && len(g.events) > 0:
		// A repeat of an earlier event: a log event at or below the state's seq changes nothing
		// but a call's status.
		g.add(g.events[g.src.intn(len(g.events))])
	case choice == 17:
		g.junk()
	case choice == 18 && g.src.intn(8) == 0:
		g.add(agentsession.LeaseLost{})
	default:
		g.add(agentsession.Input{Seq: g.nextSeq(), Wake: true})
	}
}

// answer adds the log event that answers or confirms an effect, or another the effect allows.
func (g *gen) answer(e agentsession.Effect) {
	switch e := e.(type) {
	case agentsession.StartTurn:
		g.add(agentsession.TurnStarted{Seq: g.nextSeq(), Turn: e.Turn})
	case agentsession.CallModel:
		r := agentsession.Reply{Seq: g.nextSeq(), Turn: e.Turn, Step: e.Step}
		switch g.src.intn(8) {
		case 0:
			r.Fault = agentsession.Fault(1 + g.src.intn(int(agentsession.FaultRefusedLoop)))
		case 1, 2:
			r.Final = true
		case 3:
		default:
			for range 1 + g.src.intn(3) {
				r.Calls = append(r.Calls, agentsession.ToolCall{ID: g.callID(),
					Placement: agentsession.Placement(g.src.intn(2))})
			}
		}
		g.add(r)
	case agentsession.PlanTool:
		g.add(agentsession.ToolPlanned{Seq: g.nextSeq(), Call: e.Call, EndsTurn: g.src.intn(6) == 0})
	case agentsession.RunTool:
		if g.src.intn(6) == 0 {
			// A before-tool hook refused the call: it ends with a result and never starts.
			g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call, Status: agentsession.ResultError})
			return
		}
		g.add(agentsession.ToolStarted{Seq: g.nextSeq(), Call: e.Call})
		if g.src.intn(4) != 0 {
			g.owed = append(g.owed, agentsession.Attach{Call: e.Call})
		}
	case agentsession.Attach:
		g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call,
			Status: agentsession.ResultStatus(g.src.intn(int(agentsession.ResultTimeout) + 1))})
	case agentsession.KillTool:
		g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call, Status: agentsession.ResultCancelled})
	case agentsession.ApplyCancel:
		g.add(agentsession.CancelApplied{Seq: g.nextSeq(), Turn: e.Turn})
	case agentsession.MarkMayHaveRun:
		g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call, Status: agentsession.ResultMayHaveRun})
	case agentsession.EndTurn:
		g.add(agentsession.TurnEnded{Seq: g.nextSeq(), Turn: g.s.Turn, Code: e.Code})
	case agentsession.Compact:
		g.add(agentsession.Checkpoint{Seq: g.nextSeq(), CoversTo: e.CoversTo})
	case agentsession.EndSession:
		g.add(agentsession.SessionEnded{Seq: g.nextSeq(), Code: e.Code})
	case agentsession.PublishChildEnd:
		g.add(agentsession.ChildEndPublished{Seq: g.nextSeq()})
	}
}

// restart drops what the driver owed, as a crash does, and feeds Recovered with each open call
// found live, exited or missing, or left out.
func (g *gen) restart() {
	g.owed = nil
	var r agentsession.Recovered
	for _, c := range g.s.Calls {
		if c.Status == agentsession.Done {
			continue
		}
		switch g.src.intn(4) {
		case 0:
			r.Live = append(r.Live, c.ID)
		case 1:
			r.Exited = append(r.Exited, c.ID)
		case 2:
			r.Missing = append(r.Missing, c.ID)
		}
	}
	g.add(r)
}

// junk adds an event no correct log holds at this point: an unknown call, an old turn, a seq
// below the state's.
func (g *gen) junk() {
	seq := g.nextSeq()
	if g.src.intn(3) == 0 {
		seq = int64(g.src.intn(int(g.seq) + 1))
	}
	id := g.callID()
	switch g.src.intn(9) {
	case 0:
		g.add(agentsession.ToolStarted{Seq: seq, Call: id})
	case 1:
		g.add(agentsession.ToolResult{Seq: seq, Call: id, Status: agentsession.ResultError})
	case 2:
		g.add(agentsession.ToolPlanned{Seq: seq, Call: id})
	case 3:
		g.add(agentsession.TurnStarted{Seq: seq, Turn: g.s.Turn + int64(g.src.intn(3)) - 1})
	case 4:
		g.add(agentsession.Reply{Seq: seq, Turn: g.s.Turn, Step: g.s.Step, Final: true})
	case 5:
		g.add(agentsession.CancelApplied{Seq: seq, Turn: g.s.Turn})
	case 6:
		g.add(agentsession.TurnEnded{Seq: seq, Turn: g.s.Turn, Code: agentsession.TurnCode(g.src.intn(9))})
	case 7:
		g.add(agentsession.Checkpoint{Seq: seq, CoversTo: int64(g.src.intn(int(g.seq) + 1))})
	default:
		g.add(agentsession.SessionEnded{Seq: seq, Code: agentsession.CodeDone})
	}
}
