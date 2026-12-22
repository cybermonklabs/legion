package leancopy_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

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

// run is a start state and the events a driver could feed to Step after it. logged, where not nil,
// says which events stand for a log record (a gateway's compact_requested is one, a full window's
// ContextFull is not); where nil, isLogEvent decides by the event's type.
type run struct {
	start  agentsession.State
	events []agentsession.Event
	logged []bool
}

// isLogged says whether a replay feeds events[i] (doc.go, Acquire).
func (r run) isLogged(i int) bool {
	if r.logged != nil {
		return r.logged[i]
	}
	return isLogEvent(r.events[i])
}

// generate draws a run as a driver and its log would make it: mostly the log events that confirm or
// answer the effects Step asked for, with inputs, cancels, restarts and compactions among them, and
// now and then an event no correct log holds (a repeat, an old seq, an unknown call), since Step
// must agree with its copy on every event.
func generate(src source, length int) run {
	return draw(&gen{src: src}, length)
}

// generateValid draws a run whose log the system can write: no event a correct log refuses (no
// junk, no reused call id, no tool_started or result for a call already closed, no second result),
// a compaction_failed only for a compaction that ran, and nothing after the lease is lost.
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
}

// isLogEvent says that an event of e's type stands for a log record, as a replay feeds it; the
// others are the driver's own (doc.go, Acquire). A ContextFull counts as the driver's (a full
// window); a generated run marks a gateway's compact_requested apart.
func isLogEvent(e agentsession.Event) bool {
	switch e.(type) {
	case agentsession.Opened, agentsession.LeaseLost, agentsession.LimitReached, agentsession.ContextFull,
		agentsession.Recovered:
		return false
	}
	return true
}

// closed says that the step's state holds call id as done, or does not hold it.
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

// add feeds e to Step and keeps each effect a later event may answer. In a valid run the driver's
// own writes (and the executor's tool_started, which Run waits for) are answered at once, in
// order, as the driver carries a step's effects out before it reads a later event; only a model
// reply, a tool's result and a compaction wait. The gateway and the executor append on their own,
// so now and then a gateway input or a tool's result commits just before a driver write, and the
// driver feeds it first (seq order): that is how a compact_requested comes between a reply and its
// tool_planned, and a result between a limit and its cancel_applied.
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

// gatewayInput adds an input the gateway commits: a wake or quiet input, a cancel, a compaction
// request (a log record, unlike a full window's ContextFull), or now and then a close.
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

// executorResult commits the result of a running call the driver waits on, as the executor's
// unfenced AppendResult can at any time.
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

// synchronous says that the driver writes the effect's record before it reads a later event.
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
		g.add(agentsession.CompactFailed{})
	case choice == 15:
		g.add(agentsession.ContextFull{Method: g.pick("shake", "soft")})
	case choice == 16 && len(g.events) > 0:
		// A repeat of an earlier event: a log event at or below the state's seq changes nothing
		// but a call's status. A valid log repeats only log records, as a driver feeds its own
		// write and then reads it.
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

// answer adds the log event that answers or confirms an effect, or another the effect allows.
func (g *gen) answer(e agentsession.Effect) {
	switch e := e.(type) {
	case agentsession.StartTurn:
		g.add(agentsession.TurnStarted{Seq: g.nextSeq(), Turn: e.Turn})
	case agentsession.CallModel:
		if g.valid && !(g.s.Phase == agentsession.Running && g.s.Calling && g.s.Turn == e.Turn && g.s.Step == e.Step) {
			// A stop came first (a limit's cancel_applied): the driver aborts the call and writes no
			// model_reply for it.
			return
		}
		r := agentsession.Reply{Seq: g.nextSeq(), Turn: e.Turn, Step: e.Step}
		switch g.src.intn(8) {
		case 0:
			r.Fault = agentsession.FaultCostLimit + agentsession.Fault(g.src.intn(int(agentsession.FaultRefusedLoop-agentsession.FaultCostLimit)+1))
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
			// The call's turn was cancelled or ended first: the log refuses its tool_started.
			return
		}
		if g.src.intn(6) == 0 {
			// A before-tool hook refused the call: it ends with a result and never starts.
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
			// No method produced a checkpoint: the driver writes compaction_failed.
			g.add(agentsession.CompactFailed{})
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

// restart drops what the driver owed, as a crash does, and feeds Recovered with each open call
// found live, exited or missing, or left out. In a valid run the executor finds a process only for
// a call whose tool_started is in.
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

// junk adds an event no correct log holds at this point: an unknown call, an old turn, a seq
// below the state's.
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
		g.add(agentsession.Reply{Seq: seq, Turn: g.s.Turn, Step: g.s.Step, Final: true})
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
	n := g.src.intn(2 + int(agentsession.CodeClosed-first) + 1)
	if n < 2 {
		return agentsession.TurnCode(n)
	}
	return first + agentsession.TurnCode(n-2)
}
