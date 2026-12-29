package mailrules

// ListBaseFacts supplies the in-force list, recovery boundary and leader-read evidence.
type ListBaseFacts struct {
	LogID         string
	Base          *LogPosition
	BaseWrite     string
	PreviousLogID string
	Through       uint64
	AtBase        *ListBaseRead
	Newest        *ListEntry
	Last          *ListEntry
	Before        *ListEntry
	LogLast       uint64
	Fanout        LogPosition
	Row           LogPosition
	CopyNumbers   []LogPosition
	Start         bool
	Whole         bool
	OpenLostGap   bool
	NewestRead    bool
	WholeWanted   *WholeWanted
	Now           int64
	LogLossAt     int64
}

// ListBaseDecision applies loss evidence before deciding whether any list counts.
type ListBaseDecision struct {
	Status        string
	Entry         *ListEntry
	Lost          bool
	Gap           bool
	Base          *LogPosition
	NumberTooHigh bool
	BaseWrite     string
	OpenStart     bool
	WholeWanted   *WholeWanted
	BaseLost      bool
	GapSince      int64
	owedGap       owedListGap
}

type owedListGap struct {
	present   bool
	since     int64
	openStart bool
}

func unknownListGap(now int64) owedListGap {
	since, open := LostGapStart(now, nil)
	return owedListGap{true, since, open}
}

func (g owedListGap) join(next owedListGap) owedListGap {
	if !g.present {
		return next
	}
	if next.present {
		g.since = min(g.since, next.since)
		g.openStart = g.openStart || next.openStart
	}
	return g
}

func prepareListBase(f ListBaseFacts) (ListBaseFacts, ListBaseDecision) {
	original := f.Base
	base, status, lost := recoveredListBase(f)
	if status != "" {
		return f, ListBaseDecision{Status: status, Base: f.Base, BaseWrite: f.BaseWrite}
	}
	f.Base = base
	base, tooHigh := normalizedListBase(f)
	f.Base = base
	out := ListBaseDecision{Base: base, BaseWrite: f.BaseWrite, NumberTooHigh: tooHigh, BaseLost: lost}
	if lost {
		if original != nil && f.PreviousLogID != "" && original.LogID == f.PreviousLogID {
			out.owedGap = owedListGap{true, f.LogLossAt, false}
		} else {
			out.owedGap = unknownListGap(f.Now)
		}
	}
	if tooHigh && f.Start && !f.Whole && !f.OpenLostGap {
		out.owedGap = out.owedGap.join(unknownListGap(f.Now))
	}
	return f, out
}

// ClassifyListBase applies the same base recovery and loss judgment as ReconcileList.
func ClassifyListBase(f ListBaseFacts) ListBaseDecision {
	f, prepared := prepareListBase(f)
	if prepared.Status != "" {
		return prepared
	}
	out := classifyListBase(f)
	out.Base, out.BaseWrite = prepared.Base, prepared.BaseWrite
	out.NumberTooHigh = prepared.NumberTooHigh
	out.BaseLost = out.BaseLost || prepared.BaseLost
	out.owedGap = out.owedGap.join(prepared.owedGap)
	out.Gap, out.GapSince, out.OpenStart = out.owedGap.present, out.owedGap.since, out.owedGap.openStart
	return out
}

func classifyListBase(f ListBaseFacts) ListBaseDecision {
	entry := f.Newest
	mark := f.WholeWanted
	if mark != nil && mark.Above.LogID != "" && mark.Above.LogID != f.LogID {
		mark = &WholeWanted{Every: true, Since: mark.Since}
	}
	base := f.Base
	if base != nil && (base.LogID != f.LogID || base.LogSeq == 0) {
		base = nil
	}
	out := ListBaseDecision{Entry: entry, WholeWanted: mark, Base: base}
	var number uint64
	if entry != nil && entry.LogID == f.LogID {
		number = listName(*entry)
	}
	higher := base != nil && base.LogSeq > number
	if higher {
		if !f.NewestRead {
			out.Status = "read_last"
			return out
		}
		if last := f.Last; last != nil && last.LogID == f.LogID && (entry == nil || last.Count > entry.Count) {
			entry, out.Entry = last, last
			number = listName(*entry)
			higher = base.LogSeq > number
		}
		if higher {
			out.owedGap = unknownListGap(f.Now)
			out.Lost = true
			out.WholeWanted = keepWholeWanted(mark, *base, f.Now)
			out.BaseLost = true
		}
	}
	if base != nil && entry != nil && base.LogSeq == number && f.BaseWrite != listWriteName(*entry) {
		out.owedGap, out.BaseLost = unknownListGap(f.Now), true
	}
	if base != nil && base.LogSeq < number {
		switch status := readListBase(f.LogID, *base, f.BaseWrite, f.AtBase); status {
		case "read_base", "unavailable":
			out.Status = status
			return out
		case "lost":
			out.owedGap, out.BaseLost = unknownListGap(f.Now), true
		}
	}
	return listBaseAnswer(f, out)
}

func listBaseAnswer(f ListBaseFacts, out ListBaseDecision) ListBaseDecision {
	entry, base := out.Entry, out.Base
	if base != nil && (base.LogID != f.LogID || base.LogSeq == 0) {
		base = nil
	}
	var number uint64
	if entry != nil && entry.LogID == f.LogID {
		number = listName(*entry)
	}
	different := base != nil && entry != nil && base.LogSeq == number && f.BaseWrite != listWriteName(*entry)
	if !listCounts(entry) {
		out.Status = "no_list"
		return out
	}
	if base == nil {
		out.Status = "changed"
		if out.WholeWanted != nil && (out.WholeWanted.Every || (out.WholeWanted.Above.LogID != "" && out.WholeWanted.Above.LogID != f.LogID)) {
			out.Status = "no_list"
		}
		return out
	}
	if base.LogSeq == number {
		if different || f.Whole {
			out.Status = "changed"
			return out
		}
		out.Status = "take"
		return out
	}
	out.Status = "changed"
	if base.LogSeq > number {
		out.Status = "no_list"
	}
	return out
}

func listCounts(entry *ListEntry) bool {
	return entry != nil && entry.Kind != "session_end" && entry.Kind != "move_end" && !entry.BeforeMove && !(entry.Kind == "handover" && (entry.TopicsMissing || entry.OwnEnd))
}

func normalizedListBase(f ListBaseFacts) (*LogPosition, bool) {
	base := f.Base
	if base == nil || base.LogSeq == 0 {
		return nil, false
	}
	if base.LogID != f.LogID {
		return base, false
	}
	highest := f.LogLast
	for _, position := range []LogPosition{f.Fanout, f.Row} {
		if position.LogID == f.LogID {
			highest = max(highest, position.LogSeq)
		}
	}
	for _, position := range f.CopyNumbers {
		if position.LogID == f.LogID {
			highest = max(highest, position.LogSeq)
		}
	}
	if f.WholeWanted != nil && f.WholeWanted.Above.LogID == f.LogID {
		highest = max(highest, f.WholeWanted.Above.LogSeq)
	}
	for _, entry := range []*ListEntry{f.Newest, f.Last, f.Before} {
		if entry != nil && entry.LogID == f.LogID {
			highest = max(highest, entry.Number, entry.FirstNumber, entry.Before, entry.OfList)
		}
	}
	if base.LogSeq > highest && base.LogSeq-highest > 1000000 {
		return nil, true
	}
	return base, false
}
