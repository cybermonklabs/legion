package leancopy_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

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

const (
	seedBase  uint64 = 9156
	seedCount        = 600
	runLength        = 80
)

func seeded(seed uint64) source { return randSource{rand.New(rand.NewPCG(seed, 9156))} }

type run struct {
	start  agentsession.State
	events []agentsession.Event
	logged []bool
}

func (r run) isLogged(i int) bool {
	if r.logged != nil {
		return r.logged[i]
	}
	return isLogEvent(r.events[i])
}

func generate(src source, length int) run {
	return draw(&gen{src: src}, length)
}

func generateValid(src source, length int) run {
	return draw(&gen{src: src, valid: true}, length)
}

func TestValidGeneratorRewinds(t *testing.T) {
	copies := 0
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		run := generateValid(seeded(seed), runLength)
		var lastCheckpoint int64
		for i, e := range run.events {
			r, ok := e.(agentsession.Rewound)
			if !ok || r.Seq <= lastCheckpoint {
				continue
			}
			lastCheckpoint = r.Seq
			for j, seq := range r.Reappended {
				copies++
				if i+1+j >= len(run.events) || run.events[i+1+j] != (agentsession.Input{Seq: seq, Wake: true}) {
					t.Fatalf("seed %d: checkpoint %d has no contiguous wake copy %d", seed, r.Seq, seq)
				}
			}
		}
	}
	if copies == 0 {
		t.Fatal("no generated valid rewind reappended an input")
	}
	t.Logf("checked %d copies committed with their rewind checkpoint", copies)
}

func draw(g *gen, length int) run {
	if g.src.intn(3) == 0 {
		g.add(agentsession.Opened{Parent: g.pick("", "parent-1", "père")})
	}
	for len(g.events) < length && !g.src.done() && !g.stopped {
		g.next()
	}
	return run{start: g.start, events: g.events, logged: g.logged}
}

type gen struct {
	src         source
	valid       bool
	stopped     bool
	start       agentsession.State
	s           agentsession.State
	seq         int64
	calls       int
	owed        []agentsession.Effect
	afterCopies []agentsession.Effect
	events      []agentsession.Event
	logged      []bool
	// asked is the newest seq when Step asked for each model call; its request holds that much at
	// least, and whatever the driver fed before it built the request.
	asked map[agentsession.CallModel]int64
}

func isLogEvent(e agentsession.Event) bool {
	switch e.(type) {
	case agentsession.Opened, agentsession.LeaseLost, agentsession.LimitReached, agentsession.ContextFull,
		agentsession.Recovered:
		return false
	}
	return true
}

func (g *gen) closed(id agentsession.CallID) bool {
	for _, c := range g.s.Calls {
		if c.ID == id {
			return c.Status == agentsession.Done
		}
	}
	return true
}

func (g *gen) pick(options ...string) string { return options[g.src.intn(len(options))] }

func (g *gen) nextSeq() int64 {
	g.seq++
	return g.seq
}

func (g *gen) add(e agentsession.Event) {
	g.feed(e, isLogEvent(e))
}

func (g *gen) feed(e agentsession.Event, logged bool) {
	g.events = append(g.events, e)
	g.logged = append(g.logged, logged)
	next, effects := agentsession.Step(g.s, e)
	g.s = next
	if g.valid && g.s.Seq < g.seq {
		g.afterCopies = append(g.afterCopies, effects...)
		return
	}
	if len(g.afterCopies) != 0 {
		effects = append(g.afterCopies, effects...)
		g.afterCopies = nil
	}
	for _, effect := range effects {
		if call, ok := effect.(agentsession.CallModel); ok {
			if g.asked == nil {
				g.asked = map[agentsession.CallModel]int64{}
			}
			g.asked[call] = g.seq
		}
		if g.valid && synchronous(effect) {
			switch g.src.intn(12) {
			case 0, 1:
				g.gatewayInput()
			case 2, 3:
				g.executorResult()
			}
			g.answer(effect)
			continue
		}
		g.owed = append(g.owed, effect)
	}
}

func (g *gen) gatewayInput() {
	switch g.src.intn(12) {
	case 0, 1, 2:
		g.feed(agentsession.ContextFull{Method: g.pick("shake", "soft")}, true)
	case 3:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case 4:
		g.add(agentsession.CloseRequested{Seq: g.nextSeq()})
	default:
		if len(g.s.Rewinds) == 0 {
			g.add(agentsession.Input{Seq: g.nextSeq(), Wake: g.src.intn(4) != 0})
		}
	}
}

func (g *gen) executorResult() {
	var waiting []int
	for i, e := range g.owed {
		switch e.(type) {
		case agentsession.Attach, agentsession.KillTool:
			waiting = append(waiting, i)
		}
	}
	if len(waiting) == 0 {
		return
	}
	i := waiting[g.src.intn(len(waiting))]
	e := g.owed[i]
	g.owed = slices.Delete(slices.Clone(g.owed), i, i+1)
	g.answer(e)
}

func synchronous(e agentsession.Effect) bool {
	switch e.(type) {
	case agentsession.CallModel, agentsession.Attach, agentsession.KillTool, agentsession.Compact,
		agentsession.CompactSkipped:
		return false
	}
	return true
}

func (g *gen) callID() agentsession.CallID {
	if !g.valid && g.calls > 0 && g.src.intn(20) == 0 {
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
		if !g.valid || len(g.s.Rewinds) == 0 {
			g.add(agentsession.Input{Seq: g.nextSeq(), Wake: g.src.intn(4) != 0})
		}
	case choice == 13 && g.src.intn(4) == 0:
		g.add(agentsession.LimitReached{Turn: g.s.Turn})
	case choice == 13 && g.src.intn(12) == 0:
		g.add(agentsession.CloseRequested{Seq: g.nextSeq()})
	case choice == 13:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case choice == 14:
		g.restart()
	case choice == 15 && !g.valid && g.src.intn(3) == 0:
		g.add(agentsession.CompactFailed{HistoryRefused: g.src.intn(2) == 0})
	case choice == 15:
		g.add(agentsession.ContextFull{Method: g.pick("shake", "soft")})
	case choice == 16 && len(g.events) > 0:
		if e := g.events[g.src.intn(len(g.events))]; !g.valid || isLogEvent(e) {
			g.add(e)
		}
	case choice == 17 && !g.valid:
		g.junk()
	case choice == 18 && g.src.intn(8) == 0:
		g.add(agentsession.LeaseLost{})
		g.stopped = g.valid
	case choice == 19 && (!g.valid || (g.s.Seq > 0 && g.s.Session == agentsession.SessionOpen &&
		g.s.Parent == "" && !g.s.OneTurn)):
		g.add(agentsession.RewindRequested{Seq: g.nextSeq(), To: g.s.Seq})
	default:
		if !g.valid || len(g.s.Rewinds) == 0 {
			g.add(agentsession.Input{Seq: g.nextSeq(), Wake: true})
		}
	}
}

func (g *gen) answer(e agentsession.Effect) {
	switch e := e.(type) {
	case agentsession.StartTurn:
		g.add(agentsession.TurnStarted{Seq: g.nextSeq(), Turn: e.Turn})
	case agentsession.CallModel:
		if g.valid && !(g.s.Phase == agentsession.Running && g.s.Calling && g.s.Turn == e.Turn && g.s.Step == e.Step) {
			return
		}
		from, seq := g.asked[e], g.nextSeq()
		r := agentsession.Reply{Seq: seq, Turn: e.Turn, Step: e.Step, RequestSeq: from + int64(g.src.intn(int(seq-from)))}
		switch g.src.intn(8) {
		case 0:
			r.Fault = agentsession.FaultCostLimit + agentsession.Fault(g.src.intn(int(agentsession.FaultHistoryRefused-agentsession.FaultCostLimit)+1))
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
		if g.valid && g.closed(e.Call) {
			return
		}
		if g.src.intn(6) == 0 {
			g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call, Status: agentsession.ResultNotStarted})
			return
		}
		g.add(agentsession.ToolStarted{Seq: g.nextSeq(), Call: e.Call})
		if g.src.intn(4) != 0 {
			g.owed = append(g.owed, agentsession.Attach{Call: e.Call})
		}
	case agentsession.Attach:
		if !g.valid || !g.closed(e.Call) {
			g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call,
				Status: agentsession.ResultStatus(g.src.intn(int(agentsession.ResultTimeout) + 1))})
		}
	case agentsession.KillTool:
		if !g.valid || !g.closed(e.Call) {
			g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call, Status: agentsession.ResultCancelled})
		}
	case agentsession.ApplyCancel:
		g.add(agentsession.CancelApplied{Seq: g.nextSeq(), Turn: e.Turn, Code: e.Code})
	case agentsession.MarkMayHaveRun:
		if !g.valid || !g.closed(e.Call) {
			g.add(agentsession.ToolResult{Seq: g.nextSeq(), Call: e.Call, Status: agentsession.ResultMayHaveRun})
		}
	case agentsession.EndTurn:
		g.add(agentsession.TurnEnded{Seq: g.nextSeq(), Turn: g.s.Turn, Code: e.Code})
	case agentsession.Compact:
		if g.valid && g.src.intn(4) == 0 {
			// No method produced a checkpoint: the driver writes compaction_failed, which names the
			// refused reply when the compaction was the repair of a refused history.
			g.add(agentsession.CompactFailed{HistoryRefused: g.src.intn(2) == 0})
			return
		}
		g.add(agentsession.Checkpoint{Seq: g.nextSeq(), CoversTo: e.CoversTo})
	case agentsession.Rewind:
		if g.valid && (!g.s.RewindWriting || len(g.s.Rewinds) == 0 || g.s.Rewinds[0].Seq != e.Request) {
			return
		}
		checkpoint := agentsession.Rewound{Seq: g.nextSeq(), Request: e.Request, CoversTo: g.s.Seq,
			Cleared: e.Cleared}
		if g.valid {
			// The log writes the copies in the checkpoint transaction, before any other writer.
			for range e.Cleared {
				checkpoint.Reappended = append(checkpoint.Reappended, g.nextSeq())
			}
		}
		g.add(checkpoint)
		for _, seq := range checkpoint.Reappended {
			g.add(agentsession.Input{Seq: seq, Wake: true})
		}
	case agentsession.EndSession:
		g.add(agentsession.SessionEnded{Seq: g.nextSeq(), Code: e.Code})
	case agentsession.PublishChildEnd:
		g.add(agentsession.ChildEndPublished{Seq: g.nextSeq()})
	}
}

func (g *gen) restart() {
	g.owed = nil
	var r agentsession.Recovered
	for _, c := range g.s.Calls {
		if c.Status == agentsession.Done || (g.valid && c.Status != agentsession.Started) {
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

func (g *gen) junk() {
	seq := g.nextSeq()
	if g.src.intn(3) == 0 {
		seq = int64(g.src.intn(int(g.seq) + 1))
	}
	id := g.callID()
	switch g.src.intn(10) {
	case 0:
		g.add(agentsession.ToolStarted{Seq: seq, Call: id})
	case 1:
		g.add(agentsession.ToolResult{Seq: seq, Call: id, Status: agentsession.ResultError})
	case 2:
		g.add(agentsession.ToolPlanned{Seq: seq, Call: id})
	case 3:
		g.add(agentsession.TurnStarted{Seq: seq, Turn: g.s.Turn + int64(g.src.intn(3)) - 1})
	case 4:
		g.add(agentsession.Reply{Seq: seq, Turn: g.s.Turn, Step: g.s.Step, RequestSeq: int64(g.src.intn(int(seq) + 1)), Final: true})
	case 5:
		g.add(agentsession.CancelApplied{Seq: seq, Turn: g.s.Turn, Code: g.turnCode()})
	case 6:
		g.add(agentsession.TurnEnded{Seq: seq, Turn: g.s.Turn, Code: g.turnCode()})
	case 7:
		g.add(agentsession.Checkpoint{Seq: seq, CoversTo: int64(g.src.intn(int(g.seq) + 1))})
	case 8:
		g.add(agentsession.Rewound{Seq: seq, Request: seq - 1, CoversTo: seq - 1,
			Cleared: []int64{seq - 2}, Reappended: []int64{seq + 1}})
	default:
		g.add(agentsession.SessionEnded{Seq: seq, Code: agentsession.CodeDone})
	}
}

func (g *gen) turnCode() agentsession.TurnCode {
	const first = agentsession.CodeCostLimit
	n := g.src.intn(2 + int(agentsession.CodeHistoryRefused-first) + 1)
	if n < 2 {
		return agentsession.TurnCode(n)
	}
	return first + agentsession.TurnCode(n-2)
}
