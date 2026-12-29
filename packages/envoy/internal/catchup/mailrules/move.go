package mailrules

// LogPosition counts only under its log's identity.
type LogPosition struct {
	LogID  string
	LogSeq uint64
}

// MoveSaved is the meaning of the host's opaque path_change_saved word.
type MoveSaved struct {
	Move  uint64
	LogID string
}

// MoveFacts includes all four independent witnesses that a move was taken.
// CopyMove is the move named by the newest mailbox entry, including a fan-out gap.
type MoveFacts struct {
	Move          uint64
	LogID         string
	Start         LogPosition
	StartKnown    bool
	LogFirst      uint64
	Newest        Position
	LastMove      uint64
	LastFrom      *LogPosition
	RecordMove    uint64
	FirstListOpen bool
	CopyMove      uint64
	Saved         *MoveSaved
}

// MoveDecision keeps setting the place separate from writing the first list.
type MoveDecision struct {
	First        bool
	SetPlace     bool
	Place        Position
	From         *LogPosition
	Gap          bool
	AddOldTopics bool
}

// FirstListAfterMove preserves a stopped first write without skipping intervening copies.
func FirstListAfterMove(f MoveFacts) MoveDecision {
	if f.Move == 0 {
		return MoveDecision{}
	}
	saved := f.Saved != nil && f.Saved.Move == f.Move
	out := MoveDecision{AddOldTopics: !saved}
	if f.LastMove == f.Move {
		out.AddOldTopics = false
		if f.LastFrom != nil {
			from := *f.LastFrom
			out.From = &from
		}
		return out
	}
	if f.RecordMove == f.Move && f.FirstListOpen {
		out.First = true
	} else if f.RecordMove == f.Move || f.CopyMove == f.Move || (saved && f.Saved.LogID == f.LogID) {
		out.AddOldTopics = false
		out.Gap = true
		return out
	} else {
		out.First = true
		out.SetPlace = true
		out.Place = Position{f.Newest.Seq, f.Start.LogID, f.Start.LogSeq}
		if out.Place.Seq == 0 {
			out.Place.LogSeq = 0
		}
	}
	if f.StartKnown {
		from := f.Start
		out.From = &from
	}
	out.Gap = !f.StartKnown || f.Start.LogID != f.LogID || (f.LogFirst > f.Start.LogSeq && f.LogFirst-f.Start.LogSeq > 1)
	return out
}

// CopyAfterMove excludes late copies of a previous stay by their move, not their list number.
func CopyAfterMove(copyMove, currentMove uint64) bool { return copyMove == currentMove }

// MoveAccessFacts distinguishes unread, missing, unknown, open and closed records.
type MoveAccessFacts struct {
	State        string
	PathChange   *uint64
	LastCameBy   uint64
	LastLeftBy   uint64
	RecordChange uint64
	OnNewPath    bool
}

// MoveAccessDecision exposes an unknown move without pretending it is another path.
type MoveAccessDecision struct {
	Serve bool
	Alarm bool
}

// MoveAccess permits an unread record only when the sign-in and last entry agree.
func MoveAccess(f MoveAccessFacts) MoveAccessDecision {
	if f.State == "open" {
		return MoveAccessDecision{}
	}
	if f.State == "unknown" {
		return MoveAccessDecision{Alarm: true}
	}
	if f.State == "closed" {
		return MoveAccessDecision{Serve: f.OnNewPath && f.RecordChange >= max(f.LastCameBy, f.LastLeftBy)}
	}
	if f.State == "missing" && (max(f.LastCameBy, f.LastLeftBy) > 0 || (f.PathChange != nil && *f.PathChange > 0)) {
		return MoveAccessDecision{Alarm: true}
	}
	if f.State != "unread" && f.State != "missing" {
		return MoveAccessDecision{}
	}
	if f.PathChange == nil || *f.PathChange < max(f.LastCameBy, f.LastLeftBy) {
		return MoveAccessDecision{}
	}
	return MoveAccessDecision{Serve: *f.PathChange == 0 || (*f.PathChange == f.LastCameBy && f.LastLeftBy < f.LastCameBy)}
}
