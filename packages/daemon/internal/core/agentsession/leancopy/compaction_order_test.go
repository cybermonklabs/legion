package leancopy_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

func automaticOverlap(r run) (starts int, faults []string) {
	s := r.start
	active := false
	for i, e := range r.events {
		if active {
			switch e.(type) {
			case agentsession.Reply, agentsession.TurnEnded:
				faults = append(faults, fmt.Sprintf("event[%d] %s before automatic compaction ended", i, leancopy.FormatEvent(e)))
			case agentsession.Checkpoint, agentsession.CompactFailed:
				active = false
			}
		}
		next, effects := agentsession.Step(s, e)
		if _, ok := e.(agentsession.ContextFull); ok && !r.isLogged(i) && !s.Compacting {
			for _, effect := range effects {
				if _, ok := effect.(agentsession.Compact); ok {
					active = true
					starts++
				}
			}
		}
		s = next
	}
	return starts, faults
}

func TestAutomaticCompactionSerializesModelWork(t *testing.T) {
	starts := 0
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		n, faults := automaticOverlap(generateValid(seeded(seed), runLength))
		starts += n
		for _, fault := range faults {
			t.Errorf("seed %d: %s", seed, fault)
		}
	}
	if starts == 0 {
		t.Fatal("UNKNOWN: no automatic compaction started in the generated runs")
	}
	start := agentsession.State{Seq: 2, Shown: 2, Turn: 1, Step: 2,
		Phase: agentsession.Running, Calling: true}
	illegal := run{start: start, events: []agentsession.Event{
		agentsession.ContextFull{Method: "shake"},
		agentsession.Reply{Seq: 3, Turn: 1, Step: 2, RequestSeq: 2, Final: true},
	}, logged: []bool{false, true}}
	if n, faults := automaticOverlap(illegal); n == 0 || len(faults) == 0 {
		t.Fatalf("the illegal automatic-overlap control was not caught: starts %d, faults %v", n, faults)
	}
	t.Logf("checked %d automatic compactions; the illegal-overlap control was caught", starts)
}

type maximumSource struct{}

func (maximumSource) intn(n int) int { return n - 1 }
func (maximumSource) done() bool     { return false }

func TestManualCompactionOverlappingAutomaticStop(t *testing.T) {
	for _, takeover := range []bool{false, true} {
		t.Run(fmt.Sprintf("takeover=%t", takeover), func(t *testing.T) {
			g := &gen{src: maximumSource{}, valid: true, seq: 4,
				s: agentsession.State{Seq: 4, Shown: 4}}
			g.add(agentsession.ContextFull{Method: "shake"})
			if !g.s.Compacting {
				t.Fatal("UNKNOWN: automatic compaction did not start")
			}
			before := agentsession.EncodeState(g.s)
			coreEvents := len(g.events)
			g.requestManual()
			request := g.manualSeq
			if request == 0 || len(g.events) != coreEvents ||
				!slices.Equal(before, agentsession.EncodeState(g.s)) {
				t.Fatalf("manual request changed core or was not recorded: %+v", g)
			}
			g.stop()
			if !g.s.Compacting {
				t.Fatal("stop aborted the active automatic compaction")
			}
			if takeover {
				g.restart()
				if _, ok := g.events[len(g.events)-1].(agentsession.Recovered); !ok {
					t.Fatalf("the takeover did not end in its recovery: %T", g.events[len(g.events)-1])
				}
				terminal, ok := g.events[len(g.events)-2].(agentsession.CompactFailed)
				if !ok || !terminal.Stopping || terminal.Interrupted {
					t.Fatalf("the blocked takeover did not retire the automatic compaction before recovering: %+v",
						g.events[len(g.events)-2])
				}
				if g.s.Compacting || g.s.Method != "" || g.s.CoversTo != 0 {
					t.Fatalf("the takeover left automatic compaction state behind: %+v", g.s)
				}
				if g.manualSeq != request || len(g.manual) != 1 {
					t.Fatalf("the takeover lost the manual request still pending its own terminal: seq=%d records=%+v",
						g.manualSeq, g.manual)
				}
				if g.s.Stops[0].Completing || slices.ContainsFunc(g.owed, func(e agentsession.Effect) bool {
					_, ok := e.(agentsession.CompleteStop)
					return ok
				}) {
					t.Fatalf("the takeover completed the stop before its children: stops=%+v owed=%v", g.s.Stops, g.owed)
				}
			}
			g.valid = false
			g.finishAutomatic()
			g.valid = true
			if g.manualSeq != 0 || len(g.manual) != 2 || !g.manual[1].terminal ||
				g.manual[1].request != request || g.manual[1].success {
				t.Fatalf("manual request lacks its own correlated failure: %+v", g.manual)
			}
			if len(g.s.Stops) != 1 || !g.s.Stops[0].Completing {
				t.Fatalf("stop was not ready after both outcomes: %+v", g.s.Stops)
			}
			stopRequest := g.s.Stops[0].Seq
			g.valid = false
			g.restart()
			g.valid = true
			if !slices.ContainsFunc(g.owed, func(e agentsession.Effect) bool {
				v, ok := e.(agentsession.CompleteStop)
				return ok && v.Request == stopRequest
			}) {
				t.Fatalf("completion was not recovered after manual terminal: %v", g.owed)
			}
			g.add(agentsession.StopComplete{Seq: g.nextSeq(), Request: stopRequest})
			if g.s.Seq <= g.manual[1].seq || len(g.s.Stops) != 0 {
				t.Fatalf("completion preceded the manual outcome: terminal=%d state=%+v", g.manual[1].seq, g.s)
			}
		})
	}
}

func TestUnblockedTakeoverRetiresAutomaticCompaction(t *testing.T) {
	g := &gen{src: maximumSource{}, valid: true, seq: 4,
		s: agentsession.State{Seq: 4, Shown: 4}}
	g.add(agentsession.ContextFull{Method: "shake"})
	if !g.s.Compacting {
		t.Fatal("UNKNOWN: automatic compaction did not start")
	}
	pending := g.s
	g.restart()
	terminal, ok := g.events[len(g.events)-2].(agentsession.CompactFailed)
	if !ok || !terminal.Interrupted || terminal.Stopping {
		t.Fatalf("the unblocked takeover did not retire the compaction as interrupted: %+v",
			g.events[len(g.events)-2])
	}
	if g.s.Compacting || g.s.Method != "" || g.s.CoversTo != 0 {
		t.Fatalf("the interrupted terminal left automatic compaction state behind: %+v", g.s)
	}
	if len(g.s.Stops) != 0 || len(g.manual) != 0 {
		t.Fatalf("the takeover invented a stop or a manual record: %+v %+v", g.s.Stops, g.manual)
	}
	skipped, effects := agentsession.Step(pending, agentsession.Recovered{})
	if !skipped.Compacting {
		t.Fatalf("the skipped-terminal control cleared the compaction by itself: %+v %v", skipped, effects)
	}
}

func TestStartedManualCompactionFinishesAfterStop(t *testing.T) {
	g := &gen{src: maximumSource{}, valid: true, seq: 4,
		s: agentsession.State{Seq: 4, Shown: 4}}
	g.requestManual()
	request := g.manualSeq
	if request == 0 || !g.manualActive || g.manualCovers != 4 {
		t.Fatalf("manual worker did not start: request=%d active=%v covers=%d", request, g.manualActive, g.manualCovers)
	}
	g.stop()
	if !g.manualActive || len(g.s.Stops) != 1 || g.s.Stops[0].Completing {
		t.Fatalf("stop interrupted the already-started manual worker: state=%+v", g.s)
	}
	g.valid = false
	g.finishManual()
	g.finishChildren()
	g.valid = true
	if g.manualSeq != 0 || len(g.manual) != 2 || !g.manual[1].success || g.manual[1].request != request {
		t.Fatalf("manual terminal was not correlated: %+v", g.manual)
	}
	if g.s.Floor != 4 || len(g.s.Stops) != 1 || !g.s.Stops[0].Completing {
		t.Fatalf("checkpoint did not update the core before stop completion: %+v", g.s)
	}
	stopRequest := g.s.Stops[0].Seq
	g.valid = false
	g.restart()
	g.valid = true
	g.add(agentsession.StopComplete{Seq: g.nextSeq(), Request: stopRequest})
	if len(g.s.Stops) != 0 || g.s.Seq <= g.manual[1].seq {
		t.Fatalf("stop completed before the manual checkpoint: %+v", g.s)
	}
}

func TestManualFailureStaysOutsideCore(t *testing.T) {
	g := &gen{src: maximumSource{}, valid: true, seq: 4,
		s: agentsession.State{Seq: 4, Shown: 4, Held: []string{"parent"}}}
	before := agentsession.EncodeState(g.s)
	g.requestManual()
	if len(g.manual) != 2 || !g.manual[1].terminal || g.manual[1].success ||
		g.manual[1].request != g.manual[0].seq || len(g.events) != 0 ||
		!slices.Equal(before, agentsession.EncodeState(g.s)) {
		t.Fatalf("manual failure changed core or lost correlation: manual=%+v state=%+v", g.manual, g.s)
	}
}

func TestManualAndStopCompactionNegativeControls(t *testing.T) {
	s := agentsession.State{Seq: 4, Shown: 4}
	g := &gen{src: maximumSource{}, valid: true, seq: 4, s: s}
	g.requestManual()
	if len(g.events) != 0 || !slices.Equal(agentsession.EncodeState(s), agentsession.EncodeState(g.s)) {
		t.Fatal("manual request was fed to the core")
	}
	mutant, effects := agentsession.Step(s, agentsession.ContextFull{Method: "shake"})
	if !mutant.Compacting || len(effects) == 0 {
		t.Fatal("the manual-through-core control did not start automatic compaction")
	}
	next, _ := agentsession.Step(mutant, agentsession.StopRequested{Seq: 5})
	if !next.Compacting {
		t.Fatal("stop aborted active compaction")
	}
	aborted := next
	aborted.Compacting = false
	if aborted.Compacting == next.Compacting {
		t.Fatal("the stop-aborts-compaction control escaped detection")
	}
}
