package leancopy_test

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

type manualRecord struct {
	seq, request      int64
	at                int
	terminal, success bool
}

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
func (g *gen) finishAutomatic() {
	i := slices.IndexFunc(g.owed, func(e agentsession.Effect) bool {
		_, ok := e.(agentsession.Compact)
		return ok
	})
	if i >= 0 {
		e := g.owed[i]
		g.owed = slices.Delete(slices.Clone(g.owed), i, i+1)
		g.answer(e)
	} else if g.s.Compacting {
		g.nextSeq()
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
