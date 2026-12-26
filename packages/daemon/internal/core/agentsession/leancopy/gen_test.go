package leancopy_test

import (
	"fmt"
	"math/rand/v2"
	"slices"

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

// manualRecord is a gateway request or its correlated terminal log record. Manual failure
// records do not feed the core; a successful terminal checkpoint does.
type manualRecord struct {
	seq, request int64
	at int
	terminal, success bool
}

type run struct {
	start  agentsession.State
	events []agentsession.Event
	logged []bool
	manual []manualRecord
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

func draw(g *gen, length int) run {
	if g.src.intn(3) == 0 {
		g.add(agentsession.Opened{Parent: g.pick("", "parent-1", "père")})
	}
	for len(g.events) < length && !g.src.done() && !g.stopped {
		g.next()
	}
	return run{start: g.start, events: g.events, logged: g.logged, manual: g.manual}
}

type gen struct {
	src     source
	valid   bool
	stopped bool
	start   agentsession.State
	s       agentsession.State
	seq     int64
	calls   int
	owed    []agentsession.Effect
	events  []agentsession.Event
	logged  []bool
	asked   map[agentsession.CallModel]int64
	manual []manualRecord
	manualSeq int64
	manualActive bool
	manualCovers int64
	pendingChildren []int64
	autoTried map[agentsession.CallModel]bool
}

func isLogEvent(e agentsession.Event) bool {
	switch e.(type) {
	case agentsession.Opened, agentsession.LeaseLost, agentsession.LimitReached, agentsession.ContextFull,
		agentsession.Recovered, agentsession.CompleteRefused, agentsession.RetryStops:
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
	for _, effect := range effects {
		if call, ok := effect.(agentsession.CallModel); ok {
			if g.asked == nil {
				g.asked = map[agentsession.CallModel]int64{}
			}
			g.asked[call] = g.seq
		}
		if g.valid && !g.s.Compacting && !g.manualActive && synchronous(effect) {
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
		g.requestManual()
	case 3:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case 4:
		g.stop()
	default:
		g.add(agentsession.Input{Seq: g.nextSeq(), Wake: g.src.intn(4) != 0})
	}
}

func (g *gen) stop() {
	request := g.nextSeq()
	g.add(agentsession.StopRequested{Seq: request})
	if g.valid && (g.s.Compacting || g.manualActive) {
		g.pendingChildren = append(g.pendingChildren, request)
	} else {
		g.add(agentsession.ChildrenStopping{Seq: g.nextSeq(), Request: request})
	}
}

// requestManual records a committed request outside the core. A distinct pending request is busy.
func (g *gen) requestManual() {
	if g.manualSeq != 0 {
		return
	}
	g.manualSeq = g.nextSeq()
	g.manual = append(g.manual, manualRecord{seq: g.manualSeq, request: g.manualSeq, at: len(g.events)})
	if !g.s.Compacting && !g.s.Calling {
		g.startManual()
	}
}

// startManual uses the real pure boundary query; it never feeds ContextFull to the core.
func (g *gen) startManual() {
	if g.manualSeq == 0 || g.s.Compacting || g.s.Calling {
		return
	}
	covers, reason := agentsession.CompactionBoundary(g.s)
	if reason != "" {
		g.finishManual()
		return
	}
	g.manualActive = true
	g.manualCovers = covers
}

// A failed manual outcome is outside Step; a successful checkpoint is fed once to Step.
func (g *gen) finishManual() {
	if g.manualSeq == 0 || g.s.Compacting {
		return
	}
	request, covers, success := g.manualSeq, g.manualCovers, g.manualActive
	seq := g.nextSeq()
	g.manual = append(g.manual, manualRecord{seq: seq, request: request, at: len(g.events),
		terminal: true, success: success})
	g.manualSeq, g.manualActive, g.manualCovers = 0, false, 0
	if success {
		g.add(agentsession.Checkpoint{Seq: seq, CoversTo: covers})
	}
}

func (g *gen) finishChildren() {
	pending := g.pendingChildren
	g.pendingChildren = nil
	for _, request := range pending {
		g.add(agentsession.ChildrenStopping{Seq: g.nextSeq(), Request: request})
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


// A compaction worker blocks model/turn effects until its terminal record. Gateway inputs and
// stops may commit meanwhile; the driver's child records and cancel effects follow the outcome.
func (g *gen) finishAutomatic() {
	i := slices.IndexFunc(g.owed, func(e agentsession.Effect) bool {
		_, ok := e.(agentsession.Compact)
		return ok
	})
	if i >= 0 {
		e := g.owed[i]
		g.owed = slices.Delete(slices.Clone(g.owed), i, i+1)
		g.answer(e)
	} else {
		// A takeover during a stop re-emits the automatic stopping terminal.
		g.nextSeq() // The durable automatic compaction_failed record has its own log seq.
		g.add(agentsession.CompactFailed{Stopping: true})
	}
	if g.manualSeq != 0 && !g.manualActive {
		g.startManual()
	}
	if !g.manualActive {
		g.finishChildren()
	}
}

func (g *gen) duringCompact() {
	switch g.src.intn(8) {
	case 0:
		g.add(agentsession.Input{Seq: g.nextSeq(), Wake: g.src.intn(2) == 0})
	case 1:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case 2:
		g.stop()
	case 3:
		g.requestManual()
	case 4:
		g.restart()
	default:
		g.finishAutomatic()
	}
}

// A manual worker is outside Step. It can finish after a stop, but a manual request not yet
// started when the stop is observed gets a correlated failed outcome instead of a provider send.
func (g *gen) duringManual() {
	switch g.src.intn(6) {
	case 0:
		g.add(agentsession.Input{Seq: g.nextSeq(), Wake: g.src.intn(2) == 0})
	case 1:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case 2:
		g.stop()
	case 3:
		g.restart()
	default:
		g.finishManual()
		g.finishChildren()
	}
}
func (g *gen) next() {
	if g.valid && g.s.Compacting {
		g.duringCompact()
		return
	}
	if g.valid && g.manualActive {
		g.duringManual()
		return
	}
	if g.valid && g.manualSeq != 0 && !g.s.Calling {
		g.startManual()
		if !g.manualActive {
			g.finishChildren()
		}
		return
	}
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
		g.stop()
	case choice == 13:
		g.add(agentsession.CancelRequested{Seq: g.nextSeq()})
	case choice == 14:
		g.restart()
	case choice == 15 && !g.valid && g.src.intn(3) == 0:
		g.nextSeq()
		g.add(agentsession.CompactFailed{HistoryRefused: g.src.intn(2) == 0})
	case choice == 15:
		if g.valid {
			g.requestManual()
		} else {
			g.add(agentsession.ContextFull{Method: g.pick("shake", "soft")})
		}
	case choice == 16 && len(g.events) > 0:
		if e := g.events[g.src.intn(len(g.events))]; !g.valid || isLogEvent(e) {
			g.add(e)
		}
	case choice == 17 && !g.valid:
		g.junk()
	case choice == 18 && g.src.intn(8) == 0:
		g.add(agentsession.LeaseLost{})
		g.stopped = g.valid
	default:
		g.add(agentsession.Input{Seq: g.nextSeq(), Wake: true})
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
		if g.valid {
			if g.autoTried == nil {
				g.autoTried = make(map[agentsession.CallModel]bool)
			}
			if !g.autoTried[e] && g.src.intn(8) == 0 {
				g.autoTried[e] = true
				g.add(agentsession.ContextFull{Method: g.pick("shake", "soft")})
				if g.s.Compacting {
					g.owed = append(g.owed, e)
					return
				}
			}
			g.asked[e] = g.seq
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
		g.add(agentsession.ToolStarted{Seq: g.nextSeq(), Call: e.Call,
			Incarnation: agentsession.Incarnation{Executor: "executor", ID: "incarnation"}})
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
			g.nextSeq()
			g.add(agentsession.CompactFailed{HistoryRefused: g.src.intn(2) == 0})
			return
		}
		g.add(agentsession.Checkpoint{Seq: g.nextSeq(), CoversTo: e.CoversTo})
	case agentsession.CompactSkipped:
		if e.Reason == agentsession.ReasonStopping && g.s.Compacting {
			g.nextSeq()
			g.add(agentsession.CompactFailed{Stopping: true})
		}
	case agentsession.EndProcesses:
		g.add(agentsession.EvidenceAsked{Seq: g.nextSeq(), Request: e.Request})
		for _, incarnation := range e.Incarnations {
			g.add(agentsession.ProcessesEnded{Seq: g.nextSeq(), Incarnation: incarnation,
				Generation: 1, Cutoff: g.seq, Scope: agentsession.ScopeSessionCgroup})
		}
	case agentsession.CompleteStop:
		if g.manualSeq != 0 {
			g.finishManual()
		}
		g.add(agentsession.StopComplete{Seq: g.nextSeq(), Request: e.Request})
	}
}

func (g *gen) restart() {
	// A takeover retains the pending manual request but not the old worker.
	g.manualActive = false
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
		g.add(agentsession.Reply{Seq: seq, Turn: g.s.Turn, Step: g.s.Step, RequestSeq: int64(g.src.intn(int(seq) + 1)), Final: true})
	case 5:
		g.add(agentsession.CancelApplied{Seq: seq, Turn: g.s.Turn, Code: g.turnCode()})
	case 6:
		g.add(agentsession.TurnEnded{Seq: seq, Turn: g.s.Turn, Code: g.turnCode()})
	case 7:
		g.add(agentsession.Checkpoint{Seq: seq, CoversTo: int64(g.src.intn(int(g.seq) + 1))})
	default:
		g.add(agentsession.StopRequested{Seq: seq})
	}
}

func (g *gen) turnCode() agentsession.TurnCode {
	codes := [...]agentsession.TurnCode{
		agentsession.CodeDone, agentsession.CodeCancelled, agentsession.CodeCostLimit,
		agentsession.CodeContextOverflow, agentsession.CodeModelRefused, agentsession.CodeProviderError,
		agentsession.CodeRefusedLoop, agentsession.CodeOutputLimit, agentsession.CodeStepLimit,
		agentsession.CodeHistoryRefused,
	}
	return codes[g.src.intn(len(codes))]
}
