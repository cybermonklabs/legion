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
	LogGapOpen    bool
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
}

// ClassifyListBase reads a newer running count before judging absence, null, equal, lower or higher.
func ClassifyListBase(f ListBaseFacts) ListBaseDecision {
	originalLogID := ""
	if f.Base != nil {
		originalLogID = f.Base.LogID
	}
	base, status, lost := recoveredListBase(f)
	if status != "" {
		return ListBaseDecision{Status: status, Base: f.Base, BaseWrite: f.BaseWrite}
	}
	f.Base = base
	base, tooHigh := normalizedListBase(f)
	f.Base = base
	out := classifyListBase(f)
	out.Base = base
	out.BaseWrite = f.BaseWrite
	out.NumberTooHigh = tooHigh
	out.BaseLost = out.BaseLost || lost
	if lost {
		previous := f.PreviousLogID != "" && f.PreviousLogID == originalLogID
		out.OpenStart = out.OpenStart || !previous
		out.GapSince = f.LogLossAt
		if !previous {
			out.GapSince = f.Now - 259200000
		}
		out.Gap = out.Gap || !previous || !f.LogGapOpen
	}
	out.Gap = out.Gap || (tooHigh && f.Start && !f.Whole && !f.OpenLostGap)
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
			out.Gap = mark == nil || mark.Above.LogID != f.LogID || base.LogSeq > mark.Above.LogSeq
			out.Lost = true
			out.WholeWanted = keepWholeWanted(mark, *base, f.Now)
			out.BaseLost, out.OpenStart, out.GapSince = true, true, f.Now-259200000
		}
	}
	if base != nil && entry != nil && base.LogSeq == number && f.BaseWrite != listWriteName(*entry) {
		out.Gap, out.OpenStart, out.BaseLost, out.GapSince = true, true, true, f.Now-259200000
	}
	if base != nil && base.LogSeq < number {
		switch status := readListBase(f.LogID, *base, f.BaseWrite, f.AtBase); status {
		case "read_base", "unavailable":
			out.Status = status
			return out
		case "lost":
			out.Gap, out.OpenStart = true, true
			out.BaseLost, out.GapSince = true, f.Now-259200000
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
		if different {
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
