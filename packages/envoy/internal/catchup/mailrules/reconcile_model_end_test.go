package mailrules

import "testing"

func recoveryStart(s listModel) listModel {
	s.programs, s.flights, s.flightCount = [2]modelProgram{}, [4]modelFlight{}, 0
	s.requests, s.requestCount = [2]modelRequest{}, 0
	s.previous, s.previousKnown, s.fanoutSeen = modelCopy{}, false, 0
	s.changes, s.begun, s.sends = 0, 0, 0
	s.logLosses, s.recordLosses, s.restores = 0, 0, 0
	s.mixed, s.bothLost, s.unseenLoss = false, false, false
	return s
}

func modelRecoveryFault(state listModel, mode int) string {
	state = recoveryStart(state)
	writesAfterTwenty := 0
	for round := range 40 {
		state.next++
		if state.copy.pending.id != 0 {
			decision := state.sendDecision(false)
			if decision.Recover {
				if next, moved := state.repair(0); moved {
					state = next
				}
			}
			if decision.NoteGap {
				state = state.noteGap(0)
			}
			if decision.Send {
				state.gap = state.gap || decision.NoteGap
				attempt := modelAttemptFromRule(decision.Write, state.copy.pending.lost)
				found := state.last()
				if attempt.after == found.number {
					if int(state.length) == len(state.log) {
						return "settlement outgrew the bounded log"
					}
					found = modelEntry{generation: state.generation, number: state.next, id: attempt.id, count: attempt.count, beforeID: attempt.beforeID, before: attempt.after}
					state.log[state.length] = found
					state.length++
					state.next++
					if round >= 20 {
						writesAfterTwenty++
					}
				}
				if ListWriteLanded(attempt.rule(), modelRuleEntry(found)) {
					state = state.take(0, found)
				} else if next, moved := state.repair(0); moved {
					state = next
				}
			}
		} else if state.copy.finished.generation != state.generation {
			if next, moved := state.repair(0); moved {
				state = next
			}
		} else if next, moved := state.reconcile(0); moved {
			state = next
		} else if state.last() != state.copy.finished {
			if next, moved := state.repair(0); moved {
				state = next
			}
		}
		if mode == 0 || (mode == 1 && round%2 == 1) {
			for state.fanout < state.next-1 {
				state.advanceFanout()
			}
		}
	}
	if state.regressed {
		return "settlement replaced a newer finished list without a gap"
	}
	if state.copy.pending.id != 0 || state.copy.finished.generation != state.generation || state.last() != state.copy.finished {
		return "one program did not settle the list with other mail continuing"
	}
	if state.copy.finished.id < state.top && !state.gap {
		return "settlement left an older list without telling the session"
	}
	if writesAfterTwenty != 0 {
		return "the list kept being rewritten after settlement"
	}
	return ""
}

func TestListRecoveryLossBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name              string
		finished, landing ListEntry
		passed, row       uint64
		rowID             string
		logLast           uint64
		writeID           string
		behind            uint64
	}{
		{"records lost once", ListEntry{LogID: "l", Number: 9, WriteID: "C", Count: 1}, ListEntry{LogID: "l", Number: 3, WriteID: "P", Count: 2}, 0, 0, "", 9, "P", 0},
		{"log lost twice", ListEntry{LogID: "l", Number: 9, WriteID: "P", Count: 2}, ListEntry{LogID: "l", Number: 10, WriteID: "C", Count: 1}, 0, 0, "", 10, "P", 0},
		{"one loss in each", ListEntry{LogID: "l", Number: 9, WriteID: "C", Count: 1}, ListEntry{LogID: "l", Number: 1, WriteID: "P", Count: 2}, 0, 0, "", 1, "P", 8},
		{"same identity skipped by fanout", ListEntry{LogID: "l", Number: 9, WriteID: "P", Count: 2}, ListEntry{LogID: "l", Number: 11, WriteID: "P", Count: 2}, 11, 9, "C", 11, "P", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: tc.finished, Landing: &tc.landing, Fanout: LogPosition{"l", tc.passed}, Row: LogPosition{"l", tc.row}, RowID: tc.rowID, LogLast: tc.logLast})
			if got.Take != nil || got.Writing.Entry.WriteID != tc.writeID || got.Writing.Entry.BeforeID != tc.landing.WriteID || got.LogBehind != tc.behind || (got.Rewrite != nil) != (tc.behind == 0) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestALateReplayAfterBothStoresLoseTheNewestListSettlesWithAGap(t *testing.T) {
	first := modelEntry{generation: 1, number: 1, id: 1, count: 1}
	finished := modelEntry{generation: 1, number: 2, id: 2, count: 2, beforeID: 1, before: 1}
	lost := modelEntry{generation: 1, number: 3, id: 3, count: 3, beforeID: 2, before: 2}
	replayed := finished
	replayed.number = 4
	state := listModel{
		log:        [8]modelEntry{first, replayed},
		length:     2,
		next:       5,
		generation: 1,
		fanout:     3,
		row:        lost,
		fanoutSeen: 3,
		copy: modelCopy{
			finished: finished,
			before:   first,
			pending:  modelAttempt{generation: 1, id: 3, after: 2, above: 2, count: 3, beforeID: 2},
		},
		top:      3,
		mixed:    true,
		bothLost: true,
	}
	for mode := range 3 {
		if fault := modelRecoveryFault(state, mode); fault != "" {
			t.Fatalf("fan-out mode %d: %s", mode, fault)
		}
	}
}

func TestALateBaseDoesNotFitTheOlderListRewrittenAtItsNumber(t *testing.T) {
	first := modelEntry{generation: 1, number: 1, id: 1, count: 1}
	rewritten := first
	rewritten.number = 2
	state := listModel{
		log:          [8]modelEntry{rewritten},
		length:       1,
		next:         3,
		generation:   1,
		fanout:       1,
		row:          first,
		fanoutSeen:   1,
		copy:         modelCopy{finished: rewritten, before: first},
		requests:     [2]modelRequest{{generation: 1, base: 2, id: 2}},
		requestCount: 1,
		changes:      2,
		begun:        1,
		sends:        3,
		top:          1,
		mixed:        true,
		gap:          true,
		bothLost:     true,
		unseenLoss:   true,
	}
	next, _ := state.successors()
	answered := 0
	for _, found := range next {
		if found.requestCount != 0 {
			continue
		}
		answered++
		if found.baseFault || found.copy.pending.id != 0 || found.begun != 1 || found.copy.finished != rewritten {
			t.Fatalf("a late base for B@2 changed rewritten A@2: %+v", found)
		}
	}
	if answered != 2 {
		t.Fatalf("both programs must be able to answer the request, got %d", answered)
	}
}
