package mailrules

// LogPosition counts only under its log's identity.
type LogPosition struct {
	LogID  string
	LogSeq uint64
}

// NotAbove reports whether p and last count under the same log and p is no higher than last.
func (p LogPosition) NotAbove(last LogPosition) bool {
	return p.LogID == last.LogID && p.LogSeq <= last.LogSeq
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
// GetsOldTopics fills ListFacts.OldTopics at this sign-in: the session has moved, and its saved word is not of that move.
type MoveDecision struct {
	First         bool
	SetPlace      bool
	Place         Position
	From          *LogPosition
	Gap           bool
	GetsOldTopics bool
}

// FirstListAfterMove preserves a stopped first write without skipping intervening copies.
//
// The first list always names Start, the last number of the log that is settled for the session: mail that the
// log still holds after it would otherwise never come. StartKnown decides about the gap alone.
func FirstListAfterMove(f MoveFacts) MoveDecision {
	if f.Move == 0 {
		return MoveDecision{}
	}
	saved := f.Saved != nil && f.Saved.Move == f.Move
	out := MoveDecision{GetsOldTopics: !saved}
	if f.LastMove == f.Move {
		if f.LastFrom != nil {
			from := *f.LastFrom
			out.From = &from
		}
		return out
	}
	if f.RecordMove == f.Move && f.FirstListOpen {
		out.First = true
	} else if f.RecordMove == f.Move || f.CopyMove == f.Move || (saved && f.Saved.LogID == f.LogID) {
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
	from := f.Start
	out.From = &from
	out.Gap = !f.StartKnown || f.Start.LogID != f.LogID || (f.LogFirst > f.Start.LogSeq && f.LogFirst-f.Start.LogSeq > 1)
	return out
}

// MoveAccessFacts distinguishes unread, missing, unknown, open and closed records.
// Start says that the call is a sign-in, and Saved is the word that it brings.
type MoveAccessFacts struct {
	State        string
	PathChange   *uint64
	LastCameBy   uint64
	LastLeftBy   uint64
	RecordChange uint64
	OnNewPath    bool
	Start        bool
	Saved        *MoveSaved
}

// MoveAccessDecision exposes an unknown move without pretending it is another path.
type MoveAccessDecision struct {
	Serve bool
	Alarm bool
}

// MoveAccess permits an unread record only when the sign-in and last entry agree.
//
// The record alone names the topics of the old path. So while it is unread, a sign-in without the word of the last
// entry's move is not served: its host may lack some of them, and the answer could not name them.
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
	if f.State == "unread" && f.Start && f.LastCameBy > 0 && (f.Saved == nil || f.Saved.Move != f.LastCameBy) {
		return MoveAccessDecision{}
	}
	if f.State != "unread" && f.State != "missing" {
		return MoveAccessDecision{}
	}
	if f.PathChange == nil || *f.PathChange < max(f.LastCameBy, f.LastLeftBy) {
		return MoveAccessDecision{}
	}
	return MoveAccessDecision{Serve: *f.PathChange == 0 || (*f.PathChange == f.LastCameBy && f.LastLeftBy < f.LastCameBy)}
}
