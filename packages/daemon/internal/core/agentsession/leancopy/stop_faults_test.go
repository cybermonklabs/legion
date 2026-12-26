package leancopy_test

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/agentsession"
	"github.com/sjawhar/legion/daemon/internal/core/agentsession/leancopy"
)

func stepCompleteBeforeChildren(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if c, ok := e.(agentsession.ChildrenStopping); ok && len(c.Children) > 0 && c.Seq > s.Seq && !s.Lost {
		relaxed := s
		relaxed.Awaiting = nil
		withoutChildren := c
		withoutChildren.Children = nil
		next, effects := agentsession.Step(relaxed, withoutChildren)
		next.Awaiting = append(slices.Clone(s.Awaiting), c.Children...)
		return next, effects
	}
	return agentsession.Step(s, e)
}

func stepCompleteUnasked(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	next, effects := agentsession.Step(s, e)
	if _, ok := e.(agentsession.StopRequested); ok && !s.Lost {
		relaxed := next
		relaxed.Stops = slices.Clone(next.Stops)
		for i := range relaxed.Stops {
			relaxed.Stops[i].Asked = true
		}
		started, more := agentsession.Step(relaxed, agentsession.RetryStops{})
		for i := range started.Stops {
			started.Stops[i].Asked = next.Stops[i].Asked
		}
		return started, append(effects, more...)
	}
	return next, effects
}

func stepStartWhileHeld(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if in, ok := e.(agentsession.Input); ok && in.Wake && len(s.Held) > 0 && len(s.Stops) == 0 {
		relaxed := s
		relaxed.Held = nil
		next, effects := agentsession.Step(relaxed, e)
		next.Held = slices.Clone(s.Held)
		return next, effects
	}
	return agentsession.Step(s, e)
}

func stepStaleReportCounts(s agentsession.State, e agentsession.Event) (agentsession.State, []agentsession.Effect) {
	if report, ok := e.(agentsession.ProcessesEnded); ok {
		report.Cutoff = math.MaxInt64
		return agentsession.Step(s, report)
	}
	return agentsession.Step(s, e)
}

func auditStop(step stepFn, name string, r run) []string {
	var faults []string
	s := r.start
	for n, event := range r.events {
		next, effects := step(s, event)
		fail := func(reason string) {
			faults = append(faults, fmt.Sprintf("%s event[%d] %s: %s", name, n, leancopy.FormatEvent(event), reason))
		}
		for _, effect := range effects {
			switch x := effect.(type) {
			case agentsession.CompleteStop:
				if next.Compacting || len(next.Awaiting) != 0 || len(next.AwaitingEvidence) != 0 ||
					slices.ContainsFunc(next.Stops, func(stop agentsession.Stop) bool { return !stop.Asked }) {
					fail("completion before children, evidence or compaction settled")
				}
			case agentsession.StartTurn:
				_, recovered := event.(agentsession.Recovered)
				if (len(next.Stops) != 0 || len(next.Held) != 0) && !(recovered && x.Turn == s.Turn) {
					fail("new turn started while blocked")
				}
			case agentsession.CallModel:
				if len(next.Stops) != 0 || len(next.Held) != 0 {
					fail("model called while blocked")
				}
			}
		}
		if report, ok := event.(agentsession.ProcessesEnded); ok && !s.Lost && report.Seq > s.Seq {
			for _, wait := range s.AwaitingEvidence {
				if wait.Incarnation == report.Incarnation &&
					(report.Cutoff < wait.LastStarted || (wait.Lost && report.Scope != agentsession.ScopeSessionCgroup)) &&
					!slices.ContainsFunc(next.AwaitingEvidence, func(w agentsession.EvidenceWait) bool { return w.Incarnation == wait.Incarnation }) {
					fail("stale or lost evidence cleared an incarnation")
				}
			}
		}
		s = next
	}
	return faults
}

func TestStopWaitsForEvidenceAndHolds(t *testing.T) {
	controls := map[string]stepFn{
		"complete before children": stepCompleteBeforeChildren,
		"complete unasked": stepCompleteUnasked,
		"start while held": stepStartWhileHeld,
		"stale report counts": stepStaleReportCounts,
	}
	counts := make(map[string]int, len(controls))
	var runs int
	check := func(name string, r run) {
		runs++
		for _, failure := range auditStop(agentsession.Step, name, r) {
			t.Error(failure)
		}
		for name, step := range controls {
			counts[name] += len(auditStop(step, name, r))
		}
	}
	for seed := seedBase; seed < seedBase+seedCount; seed++ {
		check(fmt.Sprintf("seed %d", seed), generateValid(seeded(seed), runLength))
	}
	saved := schedules(t)
	for _, name := range slices.Sorted(maps.Keys(saved)) {
		check(name, saved[name])
	}
	if runs == 0 {
		t.Fatal("UNKNOWN: no generated runs or saved schedules")
	}
	for name := range controls {
		if counts[name] == 0 {
			t.Errorf("the planted core (%s) passes the check", name)
		} else {
			t.Logf("the planted core (%s) failed %d times", name, counts[name])
		}
	}
}

func equalInputCounts(a, b []int64) bool {
	counts := make(map[int64]int)
	for _, q := range a {
		counts[q]++
	}
	for _, q := range b {
		counts[q]--
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}
	return true
}

// Partitioning an Init-accepted state must retain every input occurrence, including duplicates.
func TestStopInputAccountingKeepsMultiplicity(t *testing.T) {
	for _, tc := range []struct {
		name       string
		completing bool
		event      agentsession.Event
	}{
		{"retry", false, agentsession.RetryStops{}},
		{"recovered", true, agentsession.Recovered{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := agentsession.State{Stops: []agentsession.Stop{{Seq: 7, Asked: true,
				Completing: tc.completing, Settled: []int64{1, 1, 7, 9}}}, Waiting: []int64{2, 9}}
			before := heldInputs(s)
			next, effects := agentsession.Step(s, tc.event)
			after := heldInputs(next)
			if !equalInputCounts(before, after) {
				t.Fatalf("input occurrences changed: before %v, after %v", before, after)
			}
			if len(effects) != 1 {
				t.Fatalf("got effects %v, want one completion", effects)
			}
			complete, ok := effects[0].(agentsession.CompleteStop)
			if !ok || complete.Request != 7 || slices.ContainsFunc(complete.Settled, func(q int64) bool { return q >= 7 }) {
				t.Fatalf("invalid completion: %v", effects[0])
			}
			if len(after) == 0 {
				t.Fatal("UNKNOWN: the control saw no input occurrences")
			}
			dropped := slices.Clone(after[1:])
			duplicated := append(slices.Clone(after), after[0])
			if equalInputCounts(before, dropped) || equalInputCounts(before, duplicated) {
				t.Fatalf("accounting accepted a loss or a duplicate: before %v, dropped %v, duplicated %v", before, dropped, duplicated)
			}
		})
	}
}

// automaticOverlap finds a model reply or turn end between a driver-local automatic
// compaction's start and its durable terminal outcome.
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

func TestManualCompactionTakeoverBeforeAndAfterTerminal(t *testing.T) {
	r, ok := schedules(t)["stop-compaction-running.sched"]
	if !ok {
		t.Fatal("UNKNOWN: manual compaction takeover schedule missing")
	}
	var manual, terminal int = -1, -1
	for i, e := range r.events {
		if _, ok := e.(agentsession.ContextFull); ok && r.isLogged(i) {
			manual = i
		}
		if f, ok := e.(agentsession.CompactFailed); ok && f.Stopping {
			terminal = i
		}
	}
	if manual < 0 || terminal <= manual {
		t.Fatalf("missing ordered manual request and stopping terminal: manual=%d terminal=%d", manual, terminal)
	}
	before, beforeEffects := acquire(agentsession.Step, r, terminal)
	if !before.Compacting || len(before.Stops) != 1 || before.Stops[0].Completing {
		t.Fatalf("before terminal: compaction or stop guard lost: state %+v effects %v", before, beforeEffects)
	}
	if !slices.ContainsFunc(beforeEffects, func(e agentsession.Effect) bool {
		x, ok := e.(agentsession.CompactSkipped)
		return ok && x.Reason == agentsession.ReasonStopping
	}) {
		t.Fatalf("before terminal: missing stopping outcome effect: %v", beforeEffects)
	}
	after, afterEffects := acquire(agentsession.Step, r, terminal+1)
	if after.Compacting || len(after.Stops) != 1 || !after.Stops[0].Completing {
		t.Fatalf("after terminal: stop not ready: state %+v effects %v", after, afterEffects)
	}
	if !slices.ContainsFunc(afterEffects, func(e agentsession.Effect) bool {
		x, ok := e.(agentsession.CompleteStop)
		return ok && x.Request == after.Stops[0].Seq
	}) {
		t.Fatalf("after terminal: missing recovered completion: %v", afterEffects)
	}
}
