package agentsession

import "slices"

func processesEnded(s State, e ProcessesEnded) (State, []Effect) {
	for i, w := range s.AwaitingEvidence {
		if w.Incarnation != e.Incarnation || e.Cutoff < w.LastStarted {
			continue
		}
		waits := slices.Clone(s.AwaitingEvidence)
		if w.Lost && e.Scope != ScopeSessionCgroup {
			waits[i].Covered = e.Cutoff
		} else {
			waits = slices.Delete(waits, i, i+1)
			if len(waits) == 0 {
				waits = nil
			}
		}
		s.AwaitingEvidence = waits
		break
	}
	return completeReadyStops(s)
}

func withWait(waits []EvidenceWait, inc Incarnation, f func(EvidenceWait) EvidenceWait) []EvidenceWait {
	out := slices.Clone(waits)
	for i, w := range out {
		if w.Incarnation == inc {
			out[i] = f(w)
			return out
		}
	}
	return append(out, f(EvidenceWait{Incarnation: inc}))
}

func withoutWait(waits []EvidenceWait, inc Incarnation) []EvidenceWait {
	out := slices.DeleteFunc(slices.Clone(waits), func(w EvidenceWait) bool { return w.Incarnation == inc })
	if len(out) == 0 {
		return nil
	}
	return out
}

func processesLost(s State, e ProcessesLost) (State, []Effect) {
	s.AwaitingEvidence = withWait(s.AwaitingEvidence, e.Incarnation, func(w EvidenceWait) EvidenceWait {
		w.Lost = true
		return w
	})
	return s, nil
}

func callsFenced(s State, e CallsFenced) (State, []Effect) {
	s.AwaitingEvidence = withoutWait(s.AwaitingEvidence, e.Incarnation)
	return completeReadyStops(s)
}

func launchReserved(s State, e LaunchReserved) (State, []Effect) {
	s.AwaitingEvidence = withWait(s.AwaitingEvidence, e.Incarnation, func(w EvidenceWait) EvidenceWait {
		w.LastStarted = max(w.LastStarted, e.Seq)
		return w
	})
	s.EvidenceRound = 0
	return s, nil
}

func evidenceAsked(s State, e EvidenceAsked) (State, []Effect) {
	if len(s.Stops) > 0 && e.Request == newestStopRequestSeq(s) {
		s.EvidenceRound = e.Request
	}
	return s, nil
}
