package mailrules

// MoveEndFacts has the last entry of a session's list, nil where the log has none, and what the move tool asks.
// Entry is the one that the tool has read, and nil where it has found none. Move is 0 where the change has no number yet.
type MoveEndFacts struct {
	Last       *ListEntry
	LastCameBy uint64
	LastLeftBy uint64
	Entry      *LogPosition
	Move       uint64
	CountOnly  bool
}

// MoveEndDecision is the word for the tool. Write says that the end has to be written first.
type MoveEndDecision struct {
	Status string
	Write  bool
}

// EndByMove goes through its cases in their order, and the first that holds decides. A repeat comes before the
// comparison with Entry, since the end that it has written stands there now. A stay that the same change has begun counts
// as a later one, since no list holds an end by the change that began it. Without the number of a change nothing can be a
// later stay.
func EndByMove(f MoveEndFacts) MoveEndDecision {
	done := MoveEndDecision{Status: "ended"}
	if f.CountOnly {
		done.Status = "counted"
	}
	switch {
	case f.Last == nil, f.Move != 0 && f.Last.Kind == "move_end" && f.LastLeftBy == f.Move:
		return done
	case f.Move != 0 && (f.LastCameBy >= f.Move || f.LastLeftBy > f.Move):
		return MoveEndDecision{Status: "later_stay"}
	case f.Entry == nil || *f.Entry != LogPosition{LogID: f.Last.LogID, LogSeq: f.Last.Number}:
		return MoveEndDecision{Status: "changed"}
	}
	done.Write = !f.CountOnly
	return done
}
