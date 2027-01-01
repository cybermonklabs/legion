package mailrules

import (
	"cmp"
	"slices"
	"testing"
)

type modelEntry struct {
	generation uint8
	number     uint8
	id         uint8
	count      uint8
	beforeID   uint8
	before     uint8
}

type modelAttempt struct {
	generation uint8
	id         uint8
	after      uint8
	above      uint8
	count      uint8
	beforeID   uint8
	lost       bool
}

type modelCopy struct {
	finished         modelEntry
	before           modelEntry
	pending          modelAttempt
	wanted           bool
	wantedAbove      uint8
	wantedGeneration uint8
	wantedEvery      bool
	noted            bool
}

type modelProgram struct {
	stage    uint8
	attempt  modelAttempt
	revision int8
	found    modelEntry
	read     modelCopy
}

type modelFlight struct {
	attempt modelAttempt
	program int8
}

type modelRequest struct {
	generation uint8
	base       uint8
	id         uint8
}

type listModel struct {
	log           [8]modelEntry
	length        uint8
	next          uint8
	generation    uint8
	fanout        uint8
	row           modelEntry
	fanoutSeen    uint8
	copy          modelCopy
	previous      modelCopy
	previousKnown bool
	programs      [2]modelProgram
	flights       [4]modelFlight
	flightCount   uint8
	requests      [2]modelRequest
	requestCount  uint8
	changes       uint8
	begun         uint8
	sends         uint8
	top           uint8
	logLosses     uint8
	recordLosses  uint8
	restores      uint8
	mixed         bool
	regressed     bool
	baseFault     bool
	gap           bool
	bothLost      bool
	unseenLoss    bool
	rowNoted      uint8
	againNoted    uint8
}

const modelIDs = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"

func modelID(id uint8) string {
	if id == 0 {
		return ""
	}
	return modelIDs[id-1 : id]
}

func modelNumber(id string) uint8 {
	if id == "" {
		return 0
	}
	return id[0] - 'A' + 1
}

func modelRuleEntry(e modelEntry) ListEntry {
	return ListEntry{LogID: modelID(e.generation), Number: uint64(e.number), WriteID: modelID(e.id), Before: uint64(e.before), BeforeID: modelID(e.beforeID), Count: uint64(e.count), Kind: "list"}
}

func modelFromRule(e ListEntry) modelEntry {
	return modelEntry{generation: modelNumber(e.LogID), number: uint8(e.Number), id: modelNumber(e.WriteID), count: uint8(e.Count), beforeID: modelNumber(e.BeforeID), before: uint8(e.Before)}
}

func modelEntryPointer(e modelEntry) *ListEntry {
	if e.id == 0 {
		return nil
	}
	out := modelRuleEntry(e)
	return &out
}

func modelAttemptFromRule(w ListWrite, lost bool) modelAttempt {
	return modelAttempt{generation: modelNumber(w.LogID), id: modelNumber(w.Entry.WriteID), after: uint8(w.After), above: uint8(w.Above), count: uint8(w.Entry.Count), beforeID: modelNumber(w.Entry.BeforeID), lost: lost}
}

func (a modelAttempt) rule() ListWrite {
	return ListWrite{LogID: modelID(a.generation), Entry: ListEntry{LogID: modelID(a.generation), WriteID: modelID(a.id), Count: uint64(a.count), Before: uint64(a.after), BeforeID: modelID(a.beforeID), Kind: "list"}, After: uint64(a.after), Above: uint64(a.above)}
}

func (s *listModel) store(next modelCopy) {
	s.previous, s.previousKnown = s.copy, true
	s.copy = next
	for i := range s.programs {
		if s.programs[i].stage != 0 {
			s.programs[i].revision = max(-3, s.programs[i].revision-1)
		}
	}
	if next.pending.id == 0 {
		s.regressed = s.regressed || (next.finished.id < s.top && !s.gap)
		s.top = max(s.top, next.finished.id)
	}
}

func (s *listModel) lose() {
	standing := s.copy.finished.id
	for _, entry := range s.log[:s.length] {
		standing = max(standing, entry.id)
	}
	if standing < s.top {
		s.bothLost = true
		if s.fanoutSeen < s.top {
			s.unseenLoss = true
			s.top = standing
		}
	}
}

func (s listModel) last() modelEntry {
	if s.length == 0 {
		return modelEntry{}
	}
	return s.log[s.length-1]
}

func (s listModel) at(number uint8) *ListEntry {
	for _, entry := range s.log[:s.length] {
		if entry.number == number {
			out := modelRuleEntry(entry)
			return &out
		}
	}
	return nil
}

func (s *listModel) advanceFanout() {
	s.fanout++
	for _, entry := range s.log[:s.length] {
		if entry.number != s.fanout {
			continue
		}
		if ListPredecessorLost(FanoutRowFacts{RowLogID: modelID(s.row.generation), RowID: modelID(s.row.id), Began: LogPosition{modelID(1), 1}, Next: modelRuleEntry(entry)}) {
			s.gap = true
		}
		s.row = entry
		s.fanoutSeen = max(s.fanoutSeen, entry.id)
	}
}

func (s listModel) take(i int, entry modelEntry) listModel {
	s.programs[i] = modelProgram{}
	mark := s.copy.wanted
	if kept, _ := WholeWantedAfterList(&WholeWanted{}, modelRuleEntry(s.copy.finished), modelRuleEntry(entry), s.copy.pending.id == entry.id && !s.copy.pending.lost); kept == nil {
		mark = false
	}
	next := modelCopy{finished: entry, before: s.copy.finished, wanted: mark}
	if mark {
		next.wantedAbove, next.wantedGeneration, next.wantedEvery = s.copy.wantedAbove, s.copy.wantedGeneration, s.copy.wantedEvery
		if entry.generation != next.wantedGeneration {
			next.wantedAbove, next.wantedGeneration, next.wantedEvery = 0, entry.generation, true
		}
	}
	s.store(next)
	return s
}

func (s listModel) repair(i int) (listModel, bool) {
	finished := modelRuleEntry(s.copy.finished)
	before := modelRuleEntry(s.copy.before)
	facts := LandingFacts{LogID: modelID(s.generation), Finished: finished, Before: &before, LogLast: uint64(s.next - 1), Fanout: LogPosition{modelID(s.generation), uint64(s.fanout)}, Row: LogPosition{modelID(s.row.generation), uint64(s.row.number)}, RowID: modelID(s.row.id), RowLogID: modelID(s.row.generation)}
	if s.copy.pending.lost && s.copy.pending.id != 0 && s.copy.pending.count > s.copy.finished.count {
		recovered := s.copy.pending.rule().Entry
		facts.Recovered = &recovered
	}
	if s.copy.pending.id != 0 {
		facts.Above = &LogPosition{modelID(s.copy.pending.generation), uint64(s.copy.pending.above)}
	}
	if s.length != 0 {
		landing := modelRuleEntry(s.last())
		facts.Landing = &landing
	}
	decision := BeforeListRewrite(facts)
	s.gap = s.gap || decision.Gap
	if decision.Take != nil {
		entry := modelFromRule(*decision.Take)
		if entry == s.copy.finished && s.copy.pending.id == 0 {
			return s, false
		}
		return s.take(i, entry), true
	}
	attempt := modelAttemptFromRule(decision.Writing, true)
	next := modelCopy{finished: s.copy.finished, before: s.copy.before, pending: attempt, wanted: s.copy.wanted, wantedAbove: s.copy.wantedAbove, wantedGeneration: s.copy.wantedGeneration, wantedEvery: s.copy.wantedEvery, noted: s.copy.noted && s.copy.pending == attempt}
	if next == s.copy {
		return s, false
	}
	s.programs[i] = modelProgram{}
	s.store(next)
	return s, true
}

func (s listModel) reconcile(i int) (listModel, bool) {
	finished := modelRuleEntry(s.copy.finished)
	before := modelRuleEntry(s.copy.before)
	facts := ReconcileFacts{LogID: modelID(s.generation), LogLast: uint64(s.next - 1), Finished: &finished, Before: &before, NewestRead: true, AtFinished: s.at(s.copy.finished.number), Row: LogPosition{modelID(s.row.generation), uint64(s.row.number)}, RowID: modelID(s.row.id), RowLogID: modelID(s.row.generation), AtRow: s.at(s.row.number), Fanout: LogPosition{modelID(s.generation), uint64(s.fanout)}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, NotedListLost: uint64(s.rowNoted), NotedListAgain: uint64(s.againNoted)}
	if s.copy.wanted {
		facts.WholeWanted = &WholeWanted{Above: LogPosition{modelID(s.copy.wantedGeneration), uint64(s.copy.wantedAbove)}, Every: s.copy.wantedEvery}
	}
	if s.length != 0 {
		newest := modelRuleEntry(s.last())
		facts.Newest = &newest
	}
	decision := ReconcileList(facts)
	if decision.Gap && decision.Status != "repair" {
		told := s
		told.gap, told.rowNoted, told.againNoted = true, max(s.rowNoted, uint8(decision.NotedListLost)), max(s.againNoted, uint8(decision.NotedListAgain))
		if told != s {
			return told, true
		}
	}
	if decision.WholeWanted != nil && (!s.copy.wanted || s.copy.wantedAbove != uint8(decision.WholeWanted.Above.LogSeq) || s.copy.wantedGeneration != modelNumber(decision.WholeWanted.Above.LogID) || s.copy.wantedEvery != decision.WholeWanted.Every) {
		next := s.copy
		next.wanted, next.wantedAbove, next.wantedGeneration, next.wantedEvery = true, uint8(decision.WholeWanted.Above.LogSeq), modelNumber(decision.WholeWanted.Above.LogID), decision.WholeWanted.Every
		s.store(next)
		return s, true
	}
	switch decision.Status {
	case "repair":
		if decision.Entry.WriteID != finished.WriteID {
			repairFacts := LandingFacts{LogID: modelID(s.generation), Finished: finished, Recovered: decision.Entry, Before: &before, LogLast: uint64(s.next - 1), Above: &decision.Above, Fanout: facts.Fanout, Row: facts.Row, RowID: facts.RowID, RowLogID: facts.RowLogID}
			if s.length != 0 {
				landing := modelRuleEntry(s.last())
				repairFacts.Landing = &landing
			}
			repair := BeforeListRewrite(repairFacts)
			if repair.Take != nil {
				return s.take(i, modelFromRule(*repair.Take)), true
			}
			next := s.copy
			next.pending = modelAttemptFromRule(repair.Writing, true)
			next.noted = s.copy.noted && s.copy.pending == next.pending
			if next == s.copy {
				return s, false
			}
			s.store(next)
			return s, true
		}
		return s.repair(i)
	case "take_over":
		if decision.Entry != nil {
			entry := modelFromRule(*decision.Entry)
			if entry != s.copy.finished {
				s.gap = s.gap || decision.Gap
				return s.take(i, entry), true
			}
		}
	}
	return s, false
}

func (s listModel) sendDecision(takeover bool) ListSendDecision {
	finished, before := modelRuleEntry(s.copy.finished), modelRuleEntry(s.copy.before)
	return BeforeListSend(ListSendFacts{Write: s.copy.pending.rule(), LogID: modelID(s.generation), LogLast: uint64(s.next - 1), Finished: &finished, Before: &before, Fanout: LogPosition{modelID(s.generation), uint64(s.fanout)}, Row: LogPosition{modelID(s.row.generation), uint64(s.row.number)}, Takeover: takeover, Now: 6000, Lost: s.copy.pending.lost, GapNoted: s.copy.noted})
}

func (s listModel) noteGap(i int) listModel {
	s.gap = true
	next := s.copy
	next.noted = true
	s.programs[i] = modelProgram{}
	s.store(next)
	return s
}

func (s listModel) successors() ([]listModel, int) {
	var out []listModel
	excluded := 0
	if s.logLosses > 0 && s.length != 0 {
		for k := uint8(1); k <= min(s.length, 2); k++ {
			for _, reuse := range []bool{false, true} {
				n := s
				n.logLosses--
				n.length -= k
				if reuse {
					n.next = s.log[n.length].number
				}
				n.gap = false
				for j := n.length; j < uint8(len(n.log)); j++ {
					n.log[j] = modelEntry{}
				}
				n.lose()
				out = append(out, n)
			}
		}
	}
	if s.recordLosses > 0 && s.previousKnown {
		n := s
		n.recordLosses--
		n.copy, n.previous, n.previousKnown = s.previous, modelCopy{}, false
		n.rowNoted, n.againNoted = 0, 0
		for i := range n.programs {
			if n.programs[i].stage != 0 {
				n.programs[i].revision++
			}
		}
		n.lose()
		out = append(out, n)
	}
	if s.restores > 0 {
		for kept := uint8(0); kept <= s.length; kept++ {
			n := s
			n.restores--
			n.generation++
			n.length, n.next, n.fanout = kept, 1, 0
			n.gap, n.rowNoted, n.againNoted = false, 0, 0
			for j := range n.log {
				if j < int(kept) {
					n.log[j].generation = n.generation
					n.next = n.log[j].number + 1
				} else {
					n.log[j] = modelEntry{}
				}
			}
			n.lose()
			out = append(out, n)
		}
	}
	if s.fanout < s.next-1 {
		n := s
		n.advanceFanout()
		out = append(out, n)
	}
	need := max(s.copy.finished.number, s.copy.pending.above)
	if s.generation != s.copy.finished.generation {
		need = s.copy.pending.above
	}
	if s.row.generation == s.generation {
		need = max(need, s.row.number)
	}
	if s.fanout > need {
		need = s.fanout
	}
	if s.next-1 < need {
		n := s
		n.next++
		out = append(out, n)
	}
	if s.changes < 2 && s.copy.pending.id == 0 && s.copy.finished.generation == s.generation {
		n := s
		n.changes++
		n.requests[n.requestCount] = modelRequest{generation: s.generation, base: s.copy.finished.number, id: s.copy.finished.id}
		n.requestCount++
		out = append(out, n)
	}
	for i, program := range s.programs {
		if program.stage != 0 {
			n := s
			n.programs[i] = modelProgram{}
			for j := range n.flights[:n.flightCount] {
				if n.flights[j].program == int8(i) {
					n.flights[j].program = -1
				}
			}
			out = append(out, n)
		}
		switch program.stage {
		case 0:
			if s.copy.pending.id != 0 {
				decision := s.sendDecision(true)
				if decision.Recover {
					if n, moved := s.repair(i); moved {
						out = append(out, n)
					}
					continue
				}
				if decision.NoteGap {
					out = append(out, s.noteGap(i))
					continue
				}
				if !decision.Send {
					continue
				}
				n := s
				n.gap = n.gap || decision.NoteGap
				next := s.copy
				next.pending = modelAttemptFromRule(decision.Write, s.copy.pending.lost)
				n.store(next)
				n.programs[i] = modelProgram{stage: 1, attempt: next.pending, read: n.copy}
				out = append(out, n)
				continue
			}
			if s.copy.finished.generation != s.generation {
				if n, moved := s.repair(i); moved {
					out = append(out, n)
				}
				continue
			}
			if n, moved := s.reconcile(i); moved {
				out = append(out, n)
				continue
			}
			if s.last() != s.copy.finished {
				if n, moved := s.repair(i); moved {
					out = append(out, n)
					continue
				}
			}
			for j, request := range s.requests[:s.requestCount] {
				n := s
				n.requestCount--
				n.requests[j] = n.requests[n.requestCount]
				n.requests[n.requestCount] = modelRequest{}
				list := List{LogID: modelID(s.generation), Name: uint64(s.copy.finished.number), WriteID: modelID(s.copy.finished.id), Kind: "list"}
				var wanted *WholeWanted
				if s.copy.wanted {
					wanted = &WholeWanted{Above: LogPosition{modelID(s.copy.wantedGeneration), uint64(s.copy.wantedAbove)}, Every: s.copy.wantedEvery}
				}
				position := LogPosition{modelID(request.generation), uint64(request.base)}
				judged := ClassifyListBase(ListBaseFacts{LogID: list.LogID, Base: &position, BaseWrite: modelID(request.id), Finished: modelEntryPointer(s.copy.finished), Newest: modelEntryPointer(s.last()), NewestRead: true, AtBase: &ListBaseRead{LogID: list.LogID, Number: uint64(request.base), Leader: true, NothingForTenMinutes: true, SessionMatches: true, Entry: s.at(request.base)}})
				n.gap = n.gap || judged.Gap
				change := ChangeList(ListFacts{Current: &list, LogID: list.LogID, WholeWanted: wanted, AllSlicesPlaced: true}, ListChange{Base: judged.Base, BaseWrite: judged.BaseWrite}, nil)
				if change.Write {
					n.baseFault = request.id != s.copy.finished.id
					n.begun++
					finished := modelRuleEntry(s.copy.finished)
					before := modelRuleEntry(s.copy.before)
					facts := NewListWriteFacts{LogID: modelID(s.generation), LogLast: uint64(s.next - 1), Finished: finished, Before: &before, WriteID: modelID(n.begun + 1), Kind: "list", Fanout: LogPosition{modelID(s.generation), uint64(s.fanout)}, Row: LogPosition{modelID(s.row.generation), uint64(s.row.number)}, Base: judged.Base}
					if wanted != nil {
						facts.Above = &wanted.Above
					}
					if s.length != 0 {
						landing := modelRuleEntry(s.last())
						facts.Landing = &landing
					}
					attempt := modelAttemptFromRule(BeginListWrite(facts), false)
					n.store(modelCopy{finished: s.copy.finished, before: s.copy.before, pending: attempt, wanted: s.copy.wanted, wantedAbove: s.copy.wantedAbove, wantedGeneration: s.copy.wantedGeneration, wantedEvery: s.copy.wantedEvery})
					n.programs[i] = modelProgram{stage: 1, attempt: attempt, read: n.copy}
				}
				out = append(out, n)
			}
		case 1:
			if s.sends >= 3 {
				continue
			}
			finished := modelRuleEntry(s.copy.finished)
			decision := BeforeListSend(ListSendFacts{Write: program.attempt.rule(), LogID: modelID(s.generation), Finished: &finished, Lost: program.attempt.lost, GapNoted: s.copy.noted && s.copy.pending == program.attempt, LogLast: uint64(s.next - 1)})
			if decision.Recover {
				if n, moved := s.repair(i); moved {
					out = append(out, n)
				}
				continue
			}
			if decision.NoteGap {
				out = append(out, s.noteGap(i))
				continue
			}
			if !decision.Send {
				continue
			}
			n := s
			n.sends++
			n.programs[i].stage = 2
			n.programs[i].attempt = modelAttemptFromRule(decision.Write, program.attempt.lost)
			n.flights[n.flightCount] = modelFlight{attempt: modelAttemptFromRule(decision.Write, program.attempt.lost), program: int8(i)}
			n.flightCount++
			out = append(out, n)
		case 3:
			if program.revision != 0 {
				continue
			}
			if s.mixed && program.read != s.copy {
				excluded++
				continue
			}
			if ListWriteLanded(program.attempt.rule(), modelRuleEntry(program.found)) && slices.Contains(s.log[:s.length], program.found) {
				out = append(out, s.take(i, program.found))
			} else if n, moved := s.repair(i); moved {
				out = append(out, n)
			}
		}
	}
	for j := range s.flightCount {
		flight := s.flights[j]
		n := s
		n.flightCount--
		n.flights[j] = n.flights[n.flightCount]
		n.flights[n.flightCount] = modelFlight{}
		waits := flight.program >= 0 && n.programs[flight.program].stage == 2 && n.programs[flight.program].attempt.id == flight.attempt.id
		dropped := n
		if waits {
			dropped.programs[flight.program] = modelProgram{}
		}
		out = append(out, dropped)
		found := s.last()
		if flight.attempt.generation == s.generation && flight.attempt.after == found.number {
			found = modelEntry{generation: s.generation, number: s.next, id: flight.attempt.id, count: flight.attempt.count, beforeID: flight.attempt.beforeID, before: flight.attempt.after}
			n.log[n.length] = found
			n.length++
			n.next++
		}
		if waits {
			n.programs[flight.program].stage, n.programs[flight.program].found = 3, found
		}
		out = append(out, n)
	}
	return out, excluded
}

func canonicalModel(s listModel) listModel {
	if s.recordLosses == 0 {
		s.previous, s.previousKnown = modelCopy{}, false
	}
	for i := range s.programs {
		if s.programs[i].stage == 0 {
			s.programs[i] = modelProgram{}
		}
		if !s.mixed {
			s.programs[i].read = modelCopy{}
		}
	}
	first, second := s.programs[0], s.programs[1]
	if cmp.Or(cmp.Compare(first.stage, second.stage), cmp.Compare(first.attempt.id, second.attempt.id), cmp.Compare(first.revision, second.revision), cmp.Compare(first.found.number, second.found.number)) < 0 {
		s.programs = [2]modelProgram{second, first}
		for i, flight := range s.flights[:s.flightCount] {
			if flight.program >= 0 {
				s.flights[i].program = 1 - flight.program
			}
		}
	}
	slices.SortFunc(s.flights[:s.flightCount], func(a, b modelFlight) int {
		return cmp.Or(cmp.Compare(a.attempt.generation, b.attempt.generation), cmp.Compare(a.attempt.id, b.attempt.id), cmp.Compare(a.attempt.after, b.attempt.after), cmp.Compare(a.attempt.above, b.attempt.above), cmp.Compare(a.attempt.count, b.attempt.count), cmp.Compare(a.attempt.beforeID, b.attempt.beforeID), cmp.Compare(a.program, b.program))
	})
	slices.SortFunc(s.requests[:s.requestCount], func(a, b modelRequest) int {
		return cmp.Or(cmp.Compare(a.generation, b.generation), cmp.Compare(a.base, b.base), cmp.Compare(a.id, b.id))
	})
	return s
}

func TestTheNewerListWinsAfterEachLoss(t *testing.T) {
	for _, scenario := range []struct {
		name                              string
		logLosses, recordLosses, restores uint8
	}{
		{"two losses in the log", 2, 0, 0},
		{"two losses in the records", 0, 2, 0},
		{"one loss in each store", 1, 1, 0},
		{"a new log identity", 0, 0, 1},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			first := modelEntry{generation: 1, number: 1, id: 1, count: 1}
			initial := listModel{length: 1, next: 2, generation: 1, fanout: 1, row: first, fanoutSeen: 1, copy: modelCopy{finished: first}, top: 1, logLosses: scenario.logLosses, recordLosses: scenario.recordLosses, restores: scenario.restores, mixed: scenario.logLosses != 0 && scenario.recordLosses != 0}
			initial.log[0] = first
			seen := map[listModel]struct{}{initial: {}}
			settled := map[listModel]struct{}{}
			queue, parents := []listModel{initial}, []int{-1}
			excluded, bothLost, unseenLoss, settlements, unseenStarts := 0, 0, 0, 0, 0
			for at := 0; at < len(queue); at++ {
				state := queue[at]
				if state.bothLost {
					bothLost++
				}
				if state.unseenLoss {
					unseenLoss++
				}
				fault := ""
				switch {
				case state.baseFault:
					fault = "a late base fitted a different list"
				case state.regressed:
					fault = "a finished writing replaced a stored newer list without a gap"
				case state.bothLost && !state.mixed:
					fault = "a stored list left both stores although only one store lost writes"
				default:
					start := recoveryStart(state)
					if _, found := settled[start]; found {
						break
					}
					settled[start] = struct{}{}
					if state.unseenLoss {
						unseenStarts++
					}
					for mode := range 3 {
						settlements++
						if fault = modelRecoveryFault(start, mode); fault != "" {
							break
						}
					}
				}
				if fault != "" {
					for step := at; step >= 0; step = parents[step] {
						t.Logf("state %d: %+v", step, queue[step])
					}
					t.Fatal(fault)
				}
				next, skipped := state.successors()
				excluded += skipped
				for _, n := range next {
					n = canonicalModel(n)
					if _, found := seen[n]; !found {
						seen[n] = struct{}{}
						queue = append(queue, n)
						parents = append(parents, at)
					}
				}
			}
			t.Logf("bounds: 2 programs, 2 change requests, 3 sends, late requests and late writes included; log losses <=%d, records losses <=%d, prefix restores under a new identity <=%d; each log loss removes the last 1 or 2 session entries, with and without number reuse; each records loss restores its last copy revision; each restore retains any session-entry prefix, including empty; fan-out reads one number at a time or stands still; other mail advances only a numeric wait", scenario.logLosses, scenario.recordLosses, scenario.restores)
			t.Logf("states, with the two programs interchangeable: %d; settlements run: %d, from %d distinct starts; states after both stores lost a confirmed list: %d; states after that loss before fan-out read it: %d; starts first settled from a state after that unseen loss: %d", len(seen), settlements, len(settled), bothLost, unseenLoss, unseenStarts)
			t.Logf("excluded transitions: copy-CAS revision reused with different content, mixed loss only: %d; no single-store exclusions", excluded)
			t.Log("not modeled: ends, handovers, full logs, expiry, row/place read races, older backups of both stores together, or a host's whole-list response after whole_wanted; unseen mixed losses are counted as a proposed limit, not proof of the approved promise")
		})
	}
}
