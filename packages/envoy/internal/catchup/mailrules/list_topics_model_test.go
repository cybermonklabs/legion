package mailrules

import (
	"slices"
	"testing"
)

type topicModelEntry struct {
	entry  ListEntry
	topics uint8
}

type topicModelProgram struct {
	base    uint64
	writeID string
	topics  uint8
	wanted  uint8
	changed bool
	knew    uint8
	told    uint8
}

type topicModelRepeat struct {
	base    uint64
	writeID string
	topic   uint8
	follow  bool
	open    bool
	done    bool
}

type topicModel struct {
	log            [8]topicModelEntry
	length         uint8
	serial         uint8
	next           uint64
	row            ListEntry
	programs       [2]topicModelProgram
	changes        uint8
	lost           bool
	lostNumber     uint64
	lostWrite      string
	marked         bool
	above          uint64
	gap            bool
	writers        uint8
	followedAgain  uint8
	followRepeated uint8
	repeat         topicModelRepeat
}

const topicModelLateWriter = 4

func topicModelNames(bits uint8) []string {
	var topics []string
	if bits&1 != 0 {
		topics = append(topics, "T")
	}
	if bits&2 != 0 {
		topics = append(topics, "U")
	}
	return topics
}

func topicModelBits(topics []string) uint8 {
	var bits uint8
	if slices.Contains(topics, "T") {
		bits |= 1
	}
	if slices.Contains(topics, "U") {
		bits |= 2
	}
	return bits
}

func newTopicModel(topics uint8) topicModel {
	first := ListEntry{LogID: "l", Number: 10, WriteID: "initial", Count: 1, Kind: "list"}
	state := topicModel{length: 1, next: 20, row: first}
	state.log[0] = topicModelEntry{first, topics}
	for i := range state.programs {
		state.programs[i] = topicModelProgram{base: 10, writeID: "initial", topics: topics, wanted: topics}
	}
	return state
}

func (s topicModel) newest() topicModelEntry { return s.log[s.length-1] }

func (s topicModel) mark() *WholeWanted {
	if !s.marked {
		return nil
	}
	return &WholeWanted{Above: LogPosition{"l", s.above}, Since: 1}
}

func (s *topicModel) reconcile(t *testing.T, base uint64, writeID string) {
	t.Helper()
	current := s.newest().entry
	var atRow *ListEntry
	var atBase *ListEntry
	for _, found := range s.log[:s.length] {
		if found.entry.Number == s.row.Number {
			atRow = &found.entry
		}
		if found.entry.Number == base {
			entry := found.entry
			atBase = &entry
		}
	}
	place := LogPosition{"l", s.row.Number}
	got := ReconcileList(ReconcileFacts{LogID: "l", LogLast: s.next - 1, Finished: &current, Newest: &current, NewestRead: true, AtFinished: &current, Row: place, RowID: s.row.WriteID, AtRow: atRow, Fanout: place, Base: &LogPosition{"l", base}, BaseWrite: writeID, AtBase: &ListBaseRead{LogID: "l", Number: base, Leader: true, NothingForTenMinutes: true, SessionMatches: true, Entry: atBase}, WholeWanted: s.mark(), RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 1})
	if got.Status != "take" && got.Status != "no_list" {
		t.Fatalf("a list that stands in both stores needs %s: %+v", got.Status, *s)
	}
	s.gap = s.gap || got.Gap
	s.marked, s.above = got.WholeWanted != nil, 0
	if s.marked {
		s.above = got.WholeWanted.Above.LogSeq
	}
}

func (s *topicModel) request(t *testing.T, base uint64, writeID string, add, remove []string, whole bool, lastWrite string, writer uint8) ListDecision {
	t.Helper()
	s.reconcile(t, base, writeID)
	current := s.newest()
	list := List{LogID: "l", Name: current.entry.Number, WriteID: current.entry.WriteID, FirstWrite: current.entry.FirstWrite, Kind: "list", TopicList: TopicList{Topics: topicModelNames(current.topics)}}
	var verdicts []TopicVerdict
	for _, topic := range add {
		verdicts = append(verdicts, TopicVerdict{Topic: topic})
	}
	got := ChangeList(ListFacts{Current: &list, LastWrite: LastListWrite(&current.entry), LogID: "l", WholeWanted: s.mark(), AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", base}, BaseWrite: writeID, Add: add, Remove: remove, Start: whole, Whole: whole, LastWrite: lastWrite}, verdicts)
	if !got.Write {
		return got
	}
	s.serial++
	place := LogPosition{"l", s.row.Number}
	write := BeginListWrite(NewListWriteFacts{Finished: current.entry, Landing: &current.entry, LogID: "l", LogLast: s.next - 1, WriteID: modelID(s.serial), Kind: "list", Fanout: place, Row: place, Base: &LogPosition{"l", base}, Above: &LogPosition{"l", s.above}})
	found := write.Entry
	found.Number = max(s.next, write.Above+1)
	if !ListWriteLanded(write, found) {
		t.Fatalf("a list above every known number did not land: %+v, %+v", write, found)
	}
	if int(s.length) == len(s.log) {
		t.Fatal("the search outgrew its log")
	}
	s.log[s.length] = topicModelEntry{found, topicModelBits(got.List.Topics)}
	s.length++
	s.next = found.Number + 10
	if mark, _ := WholeWantedAfterList(&WholeWanted{}, current.entry, found, true); mark == nil {
		s.marked, s.above = false, 0
	}
	if s.lost {
		s.writers |= writer
	}
	return got
}

func (s *topicModel) ask(t *testing.T, program int, add, remove uint8, whole bool, lastWrite string) ListDecision {
	t.Helper()
	host := &s.programs[program]
	names := topicModelNames(add)
	if whole {
		names = topicModelNames(host.topics)
	}
	got := s.request(t, host.base, host.writeID, names, topicModelNames(remove), whole, lastWrite, 1<<program)
	if got.Status == "stored" || got.Status == "changed" {
		newest := s.newest()
		host.told |= (host.topics ^ newest.topics) &^ (add | remove)
		host.base, host.writeID, host.topics = newest.entry.Number, newest.entry.WriteID, newest.topics
	}
	return got
}

func (s topicModel) report(t *testing.T, program int) (topicModel, bool) {
	before := s
	s.reconcile(t, s.programs[program].base, s.programs[program].writeID)
	if s.programs[program].base == s.newest().entry.Number && s.programs[program].writeID == s.newest().entry.WriteID {
		return s, s != before
	}
	if answer := s.ask(t, program, 0, 0, false, ""); answer.Status == "no_list" {
		if next := s.ask(t, program, 0, 0, true, answer.LastWrite); next.Status != "stored" {
			t.Fatalf("the whole list on the lost base heard %s: %+v", next.Status, s)
		}
	}
	return s, true
}

func (s topicModel) change(t *testing.T, program int, topic uint8, follow bool) topicModel {
	add, remove := uint8(0), topic
	if follow {
		add, remove = topic, 0
	}
	if got := s.ask(t, program, add, remove, false, ""); got.Status != "stored" {
		t.Fatalf("a change on the list in force heard %s: %+v", got.Status, s)
	}
	s.changes++
	host := &s.programs[program]
	host.changed = true
	host.wanted = host.wanted&^remove | add
	if s.lost {
		s.followedAgain |= add
	}
	return s
}

func (s topicModel) lose(kept uint8, next uint64) topicModel {
	missing := s.newest().topics &^ s.log[kept-1].topics
	s.lostNumber, s.lostWrite = s.newest().entry.Number, s.newest().entry.WriteID
	for i := range s.programs {
		s.programs[i].knew, s.programs[i].told = s.programs[i].topics&missing, 0
	}
	for i := kept; i < s.length; i++ {
		s.log[i] = topicModelEntry{}
	}
	s.length, s.next, s.lost = kept, next, true
	return s
}

func (s topicModel) readFanout() (topicModel, bool) {
	for _, found := range s.log[:s.length] {
		if found.entry.Number > s.row.Number {
			s.gap = s.gap || ListPredecessorLost(FanoutRowFacts{RowLogID: s.row.LogID, RowID: s.row.WriteID, Began: LogPosition{"l", 10}, Next: found.entry})
			s.row = found.entry
			return s, true
		}
	}
	return s, false
}

func (s topicModel) lateRepeat(t *testing.T) topicModel {
	repeat := s.repeat
	s.repeat = topicModelRepeat{done: true}
	add, remove := uint8(0), repeat.topic
	if repeat.follow {
		add, remove = repeat.topic, 0
	}
	if s.request(t, repeat.base, repeat.writeID, topicModelNames(add), topicModelNames(remove), false, "", topicModelLateWriter).Write && s.lost {
		s.followRepeated |= add
	}
	return s
}

func (s topicModel) successors(t *testing.T) []topicModel {
	var out []topicModel
	for program, host := range s.programs {
		if next, moved := s.report(t, program); moved {
			out = append(out, next)
		}
		if s.changes == 2 || (s.changes == 0 && program == 1) || host.base != s.newest().entry.Number || host.writeID != s.newest().entry.WriteID {
			continue
		}
		for _, topic := range []uint8{1, 2} {
			follow := host.topics&topic == 0
			next := s.change(t, program, topic, follow)
			out = append(out, next)
			if !s.repeat.open && !s.repeat.done {
				next.repeat = topicModelRepeat{base: host.base, writeID: host.writeID, topic: topic, follow: follow, open: true}
				out = append(out, next)
			}
		}
	}
	if next, moved := s.readFanout(); moved {
		out = append(out, next)
	}
	if s.repeat.open {
		out = append(out, s.lateRepeat(t))
	}
	if !s.lost {
		for kept := s.length - 1; kept > 0 && s.length-kept <= 2; kept-- {
			out = append(out, s.lose(kept, s.log[kept-1].entry.Number+1))
			for _, gone := range s.log[kept:s.length] {
				out = append(out, s.lose(kept, gone.entry.Number), s.lose(kept, gone.entry.Number+1))
			}
		}
	}
	return out
}

func (s topicModel) atRest(t *testing.T) bool {
	if s.repeat.open {
		return false
	}
	if _, moved := s.readFanout(); moved {
		return false
	}
	for program := range s.programs {
		if _, moved := s.report(t, program); moved {
			return false
		}
	}
	return true
}

func TestTheSameFollowAfterALossIsToldEvenWithoutATopicDifference(t *testing.T) {
	for _, tc := range []struct {
		name   string
		number uint64
	}{{"same_number", 90195}, {"higher_number", 90211}} {
		t.Run(tc.name, func(t *testing.T) {
			state := newTopicModel(0)
			state.next = 90195
			state = state.change(t, 0, 1, true)
			lostWrite := state.programs[0].writeID
			state = state.lose(1, tc.number)
			state = state.change(t, 1, 1, true)
			newWrite := state.newest().entry.WriteID
			state, _ = state.report(t, 0)
			first := state.programs[0]
			if state.newest().topics != 1 || first.topics != 1 || first.knew != 1 || first.told != 0 || !state.gap || newWrite == lostWrite || first.writeID != newWrite || first.base != tc.number {
				t.Fatalf("the replacement lost its gap or kept the lost base: %+v", state)
			}
		})
	}
}

func TestTheFirstWholeListMayBringBackAnEndedTopicAndTheOtherProgramIsTold(t *testing.T) {
	state := newTopicModel(0)
	state.next = 90195
	state = state.change(t, 0, 1, true)
	state, _ = state.report(t, 1)
	state.next = 90211
	state = state.change(t, 1, 1, false)
	state = state.lose(1, 90220)
	state, _ = state.report(t, 0)
	state, _ = state.report(t, 1)
	if state.newest().topics != 1 || state.programs[1].topics != 1 || state.programs[1].told != 1 || !state.gap {
		t.Fatalf("the ended topic came back without a word, or was ended again: %+v", state)
	}
}

func TestTwoProgramsLearnTheListAfterBothStoresLoseIt(t *testing.T) {
	initial := newTopicModel(2)
	seen := map[topicModel]struct{}{initial: {}}
	queue := []topicModel{initial}
	ends, toldFollow, toldRepeat, exactEnds := 0, 0, 0, 0
	for at := 0; at < len(queue); at++ {
		state := queue[at]
		if state.atRest(t) {
			ends++
			newest := state.newest()
			if state.lost && newest.entry.Number == state.lostNumber && newest.entry.WriteID != state.lostWrite {
				exactEnds++
			}
			for i, program := range state.programs {
				if !state.programs[1-i].changed && state.writers&^(1<<i) == 0 && newest.topics != program.wanted {
					t.Fatalf("the only program that changed or wrote has lost a change: %+v", state)
				}
				if program.base != newest.entry.Number || program.writeID != newest.entry.WriteID || program.topics != newest.topics {
					t.Fatalf("a program does not know the list in force: %+v", state)
				}
				untold := program.knew & program.topics &^ program.told
				if untold == 0 {
					continue
				}
				if !state.gap {
					t.Fatalf("mail is missing without a gap: %+v", state)
				}
				if untold&state.followedAgain != 0 {
					toldFollow++
				}
				if untold&state.followRepeated != 0 {
					toldRepeat++
				}
			}
		}
		for _, next := range state.successors(t) {
			if _, found := seen[next]; !found {
				seen[next] = struct{}{}
				queue = append(queue, next)
			}
		}
	}
	if toldFollow == 0 || toldRepeat == 0 || exactEnds == 0 {
		t.Fatalf("the search did not reach all repaired orders: second follow %d, late repeat %d, exact replacement %d", toldFollow, toldRepeat, exactEnds)
	}
	t.Logf("states: %d; ends at rest: %d; gaps despite identical topics: %d after a second follow, %d after a late repeat; exact-number replacement endings: %d", len(seen), ends, toldFollow, toldRepeat, exactEnds)
	t.Log("bounds: two running programs, two topics, two changes, one late repeat; one loss takes the last one or two lists from both stores at once, before or after fan-out read them; the next number is just above the list that is left, or at or just above a lost one; not modeled: a crash, a handover, an end, a renewal, a refused topic, a half-finished writing")
}
