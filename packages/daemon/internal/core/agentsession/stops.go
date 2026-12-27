package agentsession

import "slices"

func workBlocked(s State) bool {
	return len(s.Stops) > 0 || len(s.Held) > 0
}

func newestStopRequestSeq(s State) int64 {
	var n int64
	for _, stop := range s.Stops {
		n = max(n, stop.Seq)
	}
	return n
}

func readyForStopEvidence(s State) bool {
	if s.Phase != Idle || anyOpen(s.Calls) || s.Compacting || len(s.Awaiting) > 0 {
		return false
	}
	for _, stop := range s.Stops {
		if !stop.Asked {
			return false
		}
	}
	return true
}

func stopRequested(s State, e StopRequested) (State, []Effect) {
	s.Stops = append(slices.Clone(s.Stops), Stop{Seq: e.Seq})
	s.Held = union(s.Held, e.Origins)
	s, effects := stopTurn(s, CodeCancelled)
	s, more := completeReadyStops(s)
	return s, append(effects, more...)
}

func childrenStopping(s State, e ChildrenStopping) (State, []Effect) {
	s.Stops = mapStop(s.Stops, e.Request, func(stop Stop) Stop {
		stop.Asked = true
		return stop
	})
	for _, a := range e.Children {
		if !slices.Contains(s.Awaiting, a) {
			s.Awaiting = append(slices.Clip(s.Awaiting), a)
		}
	}
	return completeReadyStops(s)
}

func stopComplete(s State, request int64) (State, []Effect) {
	s.Stops = slices.DeleteFunc(slices.Clone(s.Stops), func(stop Stop) bool { return stop.Seq == request })
	if len(s.Stops) == 0 {
		s.Asking = 0
		s.EvidenceRound = 0
	}
	return resumeWaitingTurn(s)
}

func resumeWaitingTurn(s State) (State, []Effect) {
	if workBlocked(s) || s.Phase != Idle || len(s.Waiting) == 0 {
		return s, nil
	}
	return startTurn(s, s.Waiting)
}

func completeRefused(s State, request int64) (State, []Effect) {
	stops := slices.Clone(s.Stops)
	var back []int64
	matched := false
	for i, stop := range stops {
		if stop.Seq != request || !stop.Completing {
			continue
		}
		matched = true
		back = append(back, stop.Settled...)
		stops[i].Completing = false
		stops[i].Settled = nil
	}
	if !matched {
		return s, nil
	}
	s.Stops = stops
	s.Waiting = slices.Concat(s.Waiting, back)
	slices.Sort(s.Waiting)
	if len(s.Waiting) == 0 {
		s.Waiting = nil
	}
	return s, nil
}

func completeReadyStops(s State) (State, []Effect) {
	if len(s.Stops) == 0 || !readyForStopEvidence(s) {
		return s, nil
	}
	if len(s.AwaitingEvidence) > 0 {
		n := newestStopRequestSeq(s)
		if s.EvidenceRound >= n || s.Asking >= n {
			return s, nil
		}
		s.Asking = n
		incarnations := make([]Incarnation, len(s.AwaitingEvidence))
		for i, w := range s.AwaitingEvidence {
			incarnations[i] = w.Incarnation
		}
		return s, []Effect{EndProcesses{Request: n, Incarnations: incarnations}}
	}
	var effects []Effect
	stops := slices.Clone(s.Stops)
	for i, stop := range stops {
		if stop.Completing {
			continue
		}
		settled, waiting := splitInputs(stop.Seq, stop.Settled, s.Waiting)
		s.Waiting = waiting
		stops[i].Completing = true
		stops[i].Settled = settled
		effects = append(effects, CompleteStop{Request: stop.Seq, Settled: settled})
	}
	s.Stops = stops
	return s, effects
}

func splitInputs(request int64, prior, pending []int64) (settled, waiting []int64) {
	for _, inputs := range [2][]int64{prior, pending} {
		for _, q := range inputs {
			if q < request {
				settled = append(settled, q)
			} else {
				waiting = append(waiting, q)
			}
		}
	}
	return settled, waiting
}

func mapStop(stops []Stop, seq int64, f func(Stop) Stop) []Stop {
	out := slices.Clone(stops)
	for i, stop := range out {
		if stop.Seq == seq {
			out[i] = f(stop)
		}
	}
	return out
}

func union[T comparable](xs, ys []T) []T {
	out := slices.Clip(xs)
	for _, y := range ys {
		if !slices.Contains(out, y) {
			out = append(out, y)
		}
	}
	return out
}

func childStopped(s State, e ChildStopped) (State, []Effect) {
	s.Awaiting = slices.DeleteFunc(slices.Clone(s.Awaiting), func(a ChildAsk) bool {
		return a.Child == e.Child && a.Request == e.Request
	})
	return completeReadyStops(s)
}

func holdSet(s State, e HoldSet) (State, []Effect) {
	s.Held = union(s.Held, e.Origins)
	return stopTurn(s, CodeCancelled)
}

func holdReleased(s State, e HoldReleased) (State, []Effect) {
	s.Held = slices.DeleteFunc(slices.Clone(s.Held), func(o string) bool { return o == e.Origin })
	return resumeWaitingTurn(s)
}
