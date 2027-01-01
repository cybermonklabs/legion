package mailrules_test

import (
	"fmt"
	"slices"
	"strings"

	rules "github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
)

const modelIDs = "_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

var (
	modelLogs      = []string{"log", "restored"}
	modelKinds     = []string{"list", "session_end", "handover", "handover"}
	modelTopics    = [...]string{"U", "X", "Z", "R", "own", "own2"}
	closedTopic    = rules.TopicVerdict{Topic: "X", Reason: "private_project"}
	modelProject   = []string{"R"}
	modelTopicSets = func() [1 << len(modelTopics)][]string {
		var sets [1 << len(modelTopics)][]string
		for bits := range sets {
			for i, name := range modelTopics {
				if bits&^R&(1<<i) != 0 {
					sets[bits] = append(sets[bits], name)
				}
			}
		}
		return sets
	}()
)

func modelID(n int8) string {
	if n == 0 {
		return ""
	}
	return modelIDs[n : n+1]
}

func modelNumber(id string) int8 {
	if id == "" {
		return 0
	}
	return int8(strings.Index(modelIDs, id))
}

func topicsOf(bits int16) []string {
	return modelTopicSets[int(bits)&(len(modelTopicSets)-1)]
}

func bitsOf(names []string) (bits int16) {
	for _, name := range names {
		bits |= 1 << slices.Index(modelTopics[:], name)
	}
	return bits
}

func rightsOf(wide int8) rules.ListRights {
	if wide == 0 {
		return rules.ListRights{Others: 1}
	}
	return rules.ListRights{Projects: modelProject, Others: 1}
}

func returnOf(e Ent) *rules.RightsReturn {
	if e.CR == 0 {
		return nil
	}
	return &rules.RightsReturn{After: uint64(e.CA), Projects: modelProject}
}

func (e *Ent) setReturn(returned *rules.RightsReturn) {
	e.CA, e.CR = 0, 0
	if returned != nil {
		e.CA, e.CR = int8(returned.After), 1
	}
}

func ruleEntry(e Ent, g int8) rules.ListEntry {
	return rules.ListEntry{LogID: modelLogs[g], Number: uint64(e.S), FirstNumber: uint64(e.F), WriteID: modelID(e.I), FirstWrite: modelID(e.J), OfWrite: modelID(e.OJ), BeforeID: modelID(e.B), Count: uint64(e.C), Kind: modelKinds[e.K], OfList: uint64(e.O), OwnEnd: e.K == 3}
}

func optionalEntry(e Ent, g int8) *rules.ListEntry {
	if e.I == 0 {
		return nil
	}
	entry := ruleEntry(e, g)
	return &entry
}

func (s *St) ruleList(e Ent, g int8) *rules.List {
	if e.I == 0 {
		return nil
	}
	return &rules.List{TopicList: rules.TopicList{Topics: topicsOf(s.Top[e.L])}, LogID: modelLogs[g], Name: uint64(e.first()), WriteID: modelID(e.I), FirstWrite: modelID(e.J), OfWrite: modelID(e.OJ), Kind: modelKinds[e.K], ListID: modelID(e.D), OfList: uint64(e.O), OwnEnd: e.K == 3, Rights: rightsOf(e.V), CameBack: returnOf(e)}
}

func (s *St) mark() *rules.WholeWanted {
	if s.C.Want == 0 {
		return nil
	}
	mark := &rules.WholeWanted{Every: s.C.Want == 2, Since: 1}
	if s.C.WAb != 0 {
		mark.Above = rules.LogPosition{LogID: modelLogs[s.C.WG], LogSeq: uint64(s.C.WAb)}
	}
	return mark
}

func (c *Copy) setMark(mark *rules.WholeWanted) {
	c.Want, c.WAb, c.WG = 0, 0, 0
	if mark == nil {
		return
	}
	c.Want = 1
	if mark.Every {
		c.Want = 2
	}
	if mark.Above.LogSeq != 0 {
		c.WAb, c.WG = int8(mark.Above.LogSeq), int8(slices.Index(modelLogs, mark.Above.LogID))
	}
}

func (s *St) recordLog() string {
	if s.same() || s.Gap != 0 || s.C.Tg != 0 {
		return modelLogs[s.G]
	}
	return modelLogs[s.C.G]
}

func (s *St) place() rules.LogPosition {
	return rules.LogPosition{LogID: modelLogs[s.G], LogSeq: uint64(s.Pl)}
}

func (s *St) row() rules.LogPosition {
	return rules.LogPosition{LogID: modelLogs[s.RG], LogSeq: uint64(s.Row.S)}
}

func (s *St) find(entry rules.ListEntry) Ent {
	id := modelNumber(entry.WriteID)
	for _, e := range []Ent{s.at(int8(entry.Number)), s.C.E, s.C.W.E, s.top()} {
		if e.I == id {
			return e
		}
	}
	panic(fmt.Sprintf("the rule chose an entry that nobody supplied: %+v", entry))
}

func (s *St) finish(e Ent, g int8, mark *rules.WholeWanted) {
	c := s.C
	if e.I != c.E.I {
		c.Prev, c.PG = c.E, c.G
	}
	c.E, c.G, c.W, c.LC = e, g, Wr{}, 0
	c.setMark(mark)
	s.put(c)
}

func (c *Copy) notes(d rules.ReconcileDecision) {
	c.Rl, c.Ra = max(c.Rl, int8(d.NotedListLost)), max(c.Ra, int8(d.NotedListAgain))
}

func (s *St) noteLost(mark *rules.WholeWanted) (f fault) {
	if mark == nil || mark.Above.LogID != modelLogs[s.G] || s.marked() && mark.Above.LogSeq <= uint64(s.C.WAb) {
		return ""
	}
	n := int8(mark.Above.LogSeq)
	if !s.both() && s.Rs == 0 && s.Expired == 0 {
		f = fault(fmt.Sprintf("WRONG number %d counts as lost in both, and one store at most has lost something", n))
	} else if s.Nx >= n {
		f = fault(fmt.Sprintf("TWICE number %d is told as lost for the second time", n))
	}
	s.Nx = max(s.Nx, n)
	return f
}

func (s *St) reconcile(r Req) (moved bool, d rules.ReconcileDecision, f fault) {
	if s.recordLog() != modelLogs[s.G] {
		s.C.Rl, s.C.Ra = 0, 0
	}
	facts := rules.ReconcileFacts{
		NotedListLost: uint64(s.C.Rl), NotedListAgain: uint64(s.C.Ra),
		LogID: modelLogs[s.G], RecordLogID: s.recordLog(), LogLast: uint64(s.Last), NewestRead: true,
		Finished: optionalEntry(s.C.E, s.C.G), Before: optionalEntry(s.C.Prev, s.C.PG), Newest: optionalEntry(s.top(), s.G),
		AtFinished: optionalEntry(s.at(s.C.E.S), s.G), AtRow: optionalEntry(s.at(s.Row.S), s.G),
		Row: s.row(), RowID: modelID(s.Row.I), RowLogID: modelLogs[s.RG], RowKnown: true, Fanout: s.place(), WholeWanted: s.mark(),
		LastCount: uint64(s.C.LC), Now: 1, AllSlicesPlaced: true, RecordsCurrent: s.counts(), BackupReached: s.Pl >= s.Back,
		BothStoresChanged: !s.counts(), Start: r.Start != 0, Whole: r.Whole != 0, OpenLostGap: s.Gap != 0,
		RowExpired: s.RG == s.G && s.Row.S != 0 && s.Row.S < s.First, Copied: true,
	}
	if r.N != 0 && r.End == 0 {
		facts.Base = &rules.LogPosition{LogID: modelLogs[r.G], LogSeq: uint64(r.N)}
		facts.BaseWrite = modelID(r.J)
		facts.AtBase = &rules.ListBaseRead{LogID: modelLogs[s.G], Number: uint64(r.N), First: uint64(s.First), Leader: true, NothingForTenMinutes: true, SessionMatches: true, Entry: optionalEntry(s.at(r.N), s.G)}
		if s.G != 0 {
			facts.PreviousLogID = modelLogs[0]
			facts.Through = uint64(s.Th)
		}
	}
	if !s.counts() {
		facts.LastCount = uint64(max(s.C.LC, s.C.E.C))
	}
	newest := facts.Newest
	facts.Newest, facts.NewestRead = nil, false
	if rules.ReconcileList(facts).Status == "read_last" {
		facts.Newest, facts.NewestRead = newest, true
	}
	d = rules.ReconcileList(facts)
	if d.Status == "later" {
		return false, d, ""
	}
	if d.Status == "unavailable" || d.Status == "read_base" {
		return false, d, fault("READ base evidence was not supplied")
	}
	f = s.noteLost(d.WholeWanted)
	entry, g := s.C.E, s.C.G
	if d.Entry != nil {
		entry, g = s.find(*d.Entry), int8(slices.Index(modelLogs, d.Entry.LogID))
	}
	if !s.counts() {
		c := s.C
		c.E, c.Prev, c.PG, c.G, c.R, c.W, c.LC = Ent{}, c.E, c.G, s.G, s.R, Wr{}, int8(d.LastCount)
		if d.Entry != nil {
			c.E = entry
		}
		c.setMark(d.WholeWanted)
		c.notes(d)
		if d.Gap {
			s.noteGap()
		}
		s.put(c)
		return true, d, f
	}
	if d.Entry == nil && s.C.E.I != 0 {
		c := s.C
		c.E, c.Prev, c.PG, c.G, c.LC = Ent{}, Ent{}, 0, s.G, int8(d.LastCount)
		c.setMark(d.WholeWanted)
		c.notes(d)
		if d.Gap {
			s.noteGap()
		}
		s.put(c)
		return true, d, f
	}
	replaces := entry.I != s.C.E.I
	if d.Status == "repair" {
		var recovered *rules.ListEntry
		if replaces {
			recovered = d.Entry
		}
		return s.repair(recovered, &d.Above, d.WholeWanted, d.Gap), d, f
	}
	if d.Gap && (d.Status == "take" || d.Status == "take_over") && s.recordLog() != modelLogs[s.G] {
		s.noteGap()
		return true, d, f
	}
	if d.Gap {
		s.noteGap()
	}
	if replaces || entry.S != s.C.E.S || g != s.C.G {
		s.finish(entry, g, d.WholeWanted)
		s.C.notes(d)
		return true, d, f
	}
	if d.Status == "take_over" && !replaces && entry.S == s.C.E.S && g == s.C.G {
		return false, d, fault("TAKEOVER the selected entry did not change the finished copy")
	}
	c := s.C
	c.setMark(d.WholeWanted)
	if c.notes(d); c != s.C {
		s.put(c)
	}
	return false, d, f
}

func (s *St) repair(recovered *rules.ListEntry, above *rules.LogPosition, mark *rules.WholeWanted, gap bool) bool {
	w := s.C.W
	finished := ruleEntry(s.C.E, s.C.G)
	if recovered == nil && w.K == 3 && w.E.I != s.C.E.I {
		recovered = optionalEntry(w.E, w.G)
	}
	if above == nil && w.K != 0 {
		above = &rules.LogPosition{LogID: modelLogs[w.G], LogSeq: uint64(w.Ab)}
	} else if above == nil && mark != nil {
		above = &mark.Above
	}
	facts := rules.LandingFacts{
		LogID: modelLogs[s.G], RecordLogID: s.recordLog(), LogLast: uint64(s.Last), Finished: finished, Recovered: recovered,
		Before: optionalEntry(s.C.Prev, s.C.PG), Landing: optionalEntry(s.top(), s.G), Fanout: s.place(), Row: s.row(), RowID: modelID(s.Row.I), RowLogID: modelLogs[s.RG], Above: above,
	}
	d := rules.BeforeListRewrite(facts)
	if first := d.ReadFirst; first != nil {
		facts.PreviousRead, facts.PreviousLogID, facts.Through = true, modelLogs[0], uint64(s.Th)
		n := int8(first.LogSeq)
		stands := s.at(n)
		facts.AtFirst = &rules.ListBaseRead{LogID: modelLogs[s.G], Number: first.LogSeq, First: uint64(s.First), Leader: true, NothingForTenMinutes: true, OtherSubject: stands.I == 0 && n <= s.Last, SessionMatches: stands.I != 0, Entry: optionalEntry(stands, s.G)}
		if d = rules.BeforeListRewrite(facts); d.ReadFirst != nil {
			panic(fmt.Sprintf("the rule asks again for a number that was read: %+v", d))
		}
	}
	if d.Take != nil {
		if d.Gap && s.recordLog() != modelLogs[s.G] {
			s.noteGap()
			return true
		}
		if gap || d.Gap {
			s.noteGap()
		}
		mark, since := rules.WholeWantedAfterList(mark, finished, *d.Take, w.K == 1 && modelID(w.E.I) == d.Take.WriteID)
		if since != nil {
			s.noteGap()
		}
		s.finish(s.find(*d.Take), s.G, mark)
		return true
	}
	source, from := s.C.E, s.C.G
	if d.Writing.Entry.WriteID != finished.WriteID {
		chosen := d.Writing.Entry
		if recovered != nil && recovered.WriteID == chosen.WriteID {
			chosen = *recovered
		}
		source, from = s.find(chosen), s.G
	}
	next := Wr{E: source, K: 3, G: s.G, A: int8(d.Writing.After), Ab: int8(d.Writing.Above)}
	next.E.S, next.E.F, next.E.B, next.E.O = 0, int8(d.Writing.Entry.FirstNumber), modelNumber(d.Writing.Entry.BeforeID), int8(d.Writing.Entry.OfList)
	next.E.J, next.E.OJ = modelNumber(d.Writing.Entry.FirstWrite), modelNumber(d.Writing.Entry.OfWrite)
	next.E.setReturn(rules.CameBack(returnOf(source), rightsOf(source.V), uint64(source.num()), rightsOf(source.V), from == s.G, false))
	if w.K == 3 && w.E.I == next.E.I && w.G == next.G {
		next.Nt = w.Nt
		s.C.W = next
		return false
	}
	c := s.C
	c.W = next
	c.setMark(mark)
	s.put(c)
	return true
}

func (s *St) owes() bool {
	if s.counts() && s.C.W.K != 0 {
		return s.C.W.G != s.G
	}
	return !s.counts() || !s.same() && s.C.E.I != 0
}

func (s *St) duty() (f fault) {
	if s.counts() && s.C.W.K != 0 {
		s.repair(nil, nil, s.mark(), false)
		return ""
	}
	_, _, f = s.reconcile(Req{})
	return f
}

func (s *St) attempt() rules.ListWrite {
	w := s.C.W
	return rules.ListWrite{LogID: modelLogs[w.G], Entry: ruleEntry(w.E, w.G), After: uint64(w.A), Above: uint64(w.Ab)}
}

func (s *St) sending() rules.ListSendDecision {
	f := rules.ListSendFacts{Write: s.attempt(), LogID: modelLogs[s.G], LogLast: uint64(s.Last), Finished: optionalEntry(s.C.E, s.C.G), Before: optionalEntry(s.C.Prev, s.C.PG), Fanout: s.place(), Row: s.row(), Lost: s.C.W.K == 3, GapNoted: s.C.W.Nt != 0}
	if mark := s.mark(); mark != nil {
		f.Above = &mark.Above
	}
	return rules.BeforeListSend(f)
}

func (s *St) answer(e Ent) {
	found := ruleEntry(e, s.G)
	if e.I != 0 && rules.ListWriteLanded(s.attempt(), found) {
		mark, since := rules.WholeWantedAfterList(s.mark(), ruleEntry(s.C.E, s.C.G), found, s.C.W.K == 1)
		if since != nil {
			s.noteGap()
		}
		s.finish(e, s.G, mark)
		return
	}
	s.repair(nil, nil, s.mark(), false)
}

func (s *St) begin(w Wr, base *rules.LogPosition) {
	s.NI++
	if w.K == 1 && s.mark() != nil {
		w.EndedMark = 1
	}
	f := rules.NewListWriteFacts{LogID: modelLogs[s.G], LogLast: uint64(s.Last), WriteID: modelID(s.NI), Kind: modelKinds[w.E.K], Renewal: w.K == 2, LastCount: uint64(s.C.LC), Finished: ruleEntry(s.C.E, s.C.G), Before: optionalEntry(s.C.Prev, s.C.PG), Landing: optionalEntry(s.top(), s.G), Fanout: s.place(), Row: s.row(), Base: base}
	if mark := s.mark(); mark != nil {
		f.Above = &mark.Above
	}
	got := rules.BeginListWrite(f)
	w.E.S, w.E.F, w.E.I, w.E.C, w.E.B = 0, int8(got.Entry.FirstNumber), s.NI, int8(got.Entry.Count), modelNumber(got.Entry.BeforeID)
	if w.K != 1 && w.K != 6 {
		w.E.J = modelNumber(got.Entry.FirstWrite)
	}
	w.E.OJ = modelNumber(got.Entry.OfWrite)
	if w.K == 1 || w.K == 4 {
		s.Writes[w.E.L] = w.E.I
	}
	if w.K == 2 {
		w.E.O = int8(got.Entry.OfList)
	}
	w.G, w.A, w.Ab = s.G, int8(got.After), int8(got.Above)
	c := s.C
	c.W = w
	s.put(c)
}

func (s *St) renews() { s.begin(Wr{K: 2, E: s.C.E}, nil) }

func (s *St) replaced() {
	e := s.C.E
	e.K, e.O = e.K+2, e.num()
	s.begin(Wr{K: 5, E: e}, nil)
}

func (s *St) closes() bool {
	e := s.C.E
	if s.Cl == 0 || e.K != 0 || e.I == 0 {
		return false
	}
	standing := rules.TopicList{Topics: topicsOf(s.Top[e.L])}
	left := bitsOf(rules.TakeOff(standing, []rules.TopicVerdict{closedTopic}).Topics) | s.Top[e.L]&R
	if left == s.Top[e.L] {
		return false
	}
	e.L = s.list(e.L, left, 3)
	s.begin(Wr{K: 4, E: e}, nil)
	return true
}

func (s *St) calls(r Req, waiting int8) (did callResult, a int, lacks bool, f fault) {
	moved, d, f := s.reconcile(r)
	if moved || f != "" {
		return callReconciles, again, false, f
	}
	change := rules.ListChange{Base: d.Base, BaseWrite: d.BaseWrite, LastWrite: modelID(r.LastWrite), Add: topicsOf(r.Ad), Remove: topicsOf(r.Rm), Start: r.Start != 0, Whole: r.Whole != 0, End: r.End != 0, ListID: modelID(r.D)}
	if r.Whole != 0 {
		change.Add = topicsOf(s.Top[r.L])
	}
	var verdicts []rules.TopicVerdict
	for _, topic := range change.Add {
		verdict := rules.TopicVerdict{Topic: topic}
		if s.Cl != 0 && topic == closedTopic.Topic {
			verdict = closedTopic
		}
		verdicts = append(verdicts, verdict)
	}
	var held *rules.Gap
	if s.Gap != 0 {
		held = &rules.Gap{ID: "00000000000000000000000000000001", Kind: "lost"}
	}
	got := rules.ChangeList(rules.ListFacts{Current: s.ruleList(s.C.E, s.C.G), LastWrite: rules.LastListWrite(optionalEntry(s.C.E, s.C.G)), LogID: modelLogs[s.G], NewListID: modelID(s.NI + 1), AllSlicesPlaced: true, At: 1, Rights: rightsOf(r.V), WholeWanted: s.mark(), BaseLost: d.BaseLost, Gap: held}, change, verdicts)
	if d.BaseLost && held == nil && (got.Status == "changed" || got.Status == "stored" && s.mark() == nil) {
		return callUnexpected, again, false, "NOTHELD the base counts as lost, and the answer names no gap"
	}
	if waiting != 0 && !got.Write && got.Gap != nil {
		s.P[waiting-1].AnswerGap = 1
	}
	if !got.Write {
		if r.End == 0 && r.G == s.G && r.N > s.C.E.num() && !(s.marked() && s.C.WAb >= r.N) {
			f = "UNHEARD a number above the newest one is answered, and no gap is noted"
		}
		var answer int
		switch got.Status {
		case "changed":
			did, answer = callChanged, changed
		case "no_list":
			did, answer = callNoList, noList
			if waiting != 0 {
				s.P[waiting-1].LastWrite, s.P[waiting-1].Seen = modelNumber(got.LastWrite), s.C.E.ownEnd()
			}
		case "ended":
			did, answer = callEnded, ended
		case "unavailable":
			did, answer = callUnavailable, unavailable
		default:
			return callUnexpected, again, false, fault("ANSWER " + got.Status)
		}
		return did, answer, got.Lacks != nil && len(got.Lacks.Projects) != 0, f
	}
	w := Wr{K: 1, Pr: waiting, Bn: r.N, E: Ent{D: modelNumber(got.List.ListID), J: modelNumber(got.List.FirstWrite)}}
	if d.BaseLost {
		w.BaseLost = 1
	}
	parent, by, top := s.C.E.L, r.Pr, bitsOf(got.List.Topics)
	if len(got.List.Rights.Projects) != 0 {
		w.E.V = 1
	}
	switch {
	case r.End != 0:
		w.K, w.E.K, by = 6, 1, 3
	case r.Whole != 0:
		parent = r.L
	}
	if w.K == 1 && w.E.V != 0 {
		top |= R
	}
	w.E.setReturn(got.List.CameBack)
	w.E.L = s.list(parent, top, by)
	if end := s.C.E.ownEnd(); r.Whole != 0 && end != 0 && end != r.Seen {
		f = "REVIVED a whole list is taken over an own end that came after its no_list"
	}
	s.begin(w, d.Base)
	return callBegins, -1, false, f
}

func (s *St) reads() {
	s.Pl++
	if e := s.at(s.Pl); e.I != 0 {
		next := ruleEntry(e, s.G)
		if before := slices.IndexFunc(s.Log[:s.N], func(each Ent) bool { return e.B != 0 && each.I == e.B && each.S < e.S }); before >= 0 {
			next.Before = uint64(s.Log[before].S)
		}
		if rules.ListPredecessorLost(rules.FanoutRowFacts{RowLogID: modelLogs[s.RG], RowID: modelID(s.Row.I), Began: rules.LogPosition{LogID: modelLogs[0]}, Next: next}) {
			s.noteGap()
		}
		s.Row, s.RG = e, s.G
	}
}
