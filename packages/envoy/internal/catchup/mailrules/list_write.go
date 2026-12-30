package mailrules

// ListEntry supplies an entry's identity and ordering numbers.
// FirstNumber and FirstWrite identify a list or handover repeated for its age.
// A handover that goes back into the log can carry FirstNumber beside its own first writing.
type ListEntry struct {
	LogID         string
	Number        uint64
	FirstNumber   uint64
	WriteID       string
	FirstWrite    string
	OfWrite       string
	Before        uint64
	BeforeID      string
	Count         uint64
	Kind          string
	OfList        uint64
	TopicsMissing bool
	OwnEnd        bool
	BeforeMove    bool
}

// ListWrite keeps the send's condition and the number above which it must stand under LogID.
type ListWrite struct {
	Entry ListEntry
	After uint64
	Above uint64
	LogID string
}

// NewListWriteFacts contains finished counts and the entry on which the write rests.
type NewListWriteFacts struct {
	Finished  ListEntry
	Before    *ListEntry
	Landing   *ListEntry
	LastCount uint64
	LogID     string
	WriteID   string
	Kind      string
	Renewal   bool
	Fanout    LogPosition
	Row       LogPosition
	Base      *LogPosition
	Above     *LogPosition
	LogLast   uint64
}

// BeginListWrite preserves every judged base and never reuses an aged-out entry's count.
// Only a renewal of the same kind of list or handover keeps its first writing.
func BeginListWrite(f NewListWriteFacts) ListWrite {
	count := max(f.Finished.Count, f.LastCount)
	entry := ListEntry{LogID: f.LogID, WriteID: f.WriteID, Kind: f.Kind}
	if f.Finished.LogID == f.LogID {
		entry.Before, entry.BeforeID = f.Finished.Number, f.Finished.WriteID
	}
	if f.Landing != nil && f.Landing.LogID == f.LogID {
		count = max(count, f.Landing.Count)
	}
	entry.Count = count + 1
	if f.Kind == "handover" {
		entry.TopicsMissing = f.Finished.TopicsMissing
		entry.BeforeMove = f.Finished.BeforeMove || f.Finished.Kind == "move_end"
		entry.OfWrite = listWriteName(f.Finished)
		entry.OfList = listName(f.Finished)
		entry.OwnEnd = f.Finished.Kind == "session_end" || f.Finished.OwnEnd
	}
	if f.Renewal && f.Finished.LogID == f.LogID && f.Finished.Kind == f.Kind && (f.Kind == "list" || f.Kind == "handover") {
		entry.FirstWrite = firstWrite(f.Finished)
		entry.OfWrite = f.Finished.OfWrite
		entry.FirstNumber = firstNumber(f.Finished)
		entry.OfList, entry.TopicsMissing, entry.OwnEnd, entry.BeforeMove = f.Finished.OfList, f.Finished.TopicsMissing, f.Finished.OwnEnd, f.Finished.BeforeMove
	}
	write := ListWrite{Entry: entry, After: entry.Before, LogID: f.LogID}
	return BeforeListSend(ListSendFacts{Write: write, LogID: f.LogID, LogLast: f.LogLast, Finished: &f.Finished, Before: f.Before, Fanout: f.Fanout, Row: f.Row, Base: f.Base, Above: f.Above}).Write
}

// ListSendFacts supplies the log identity read immediately before this sending and all known numbers.
type ListSendFacts struct {
	Write    ListWrite
	LogID    string
	LogLast  uint64
	Finished *ListEntry
	Before   *ListEntry
	Fanout   LogPosition
	Row      LogPosition
	Base     *LogPosition
	Above    *LogPosition
	Now      int64
	Since    int64
	Takeover bool
	Lost     bool
	GapNoted bool
}

// ListSendDecision requests recovery without changing an old-identity attempt or taking it up.
type ListSendDecision struct {
	Write     ListWrite
	Send      bool
	TakeUp    bool
	NoteGap   bool
	LogBehind uint64
	Recover   bool
}

// BeforeListSend applies the same numeric wait to changes, renewals, ends and repairs.
func BeforeListSend(f ListSendFacts) ListSendDecision {
	write := f.Write
	if write.LogID != f.LogID || (f.Finished != nil && f.Finished.WriteID != "" && f.Finished.LogID != f.LogID && !f.Lost) {
		return ListSendDecision{Write: write, Recover: true}
	}
	for _, entry := range []*ListEntry{f.Finished, f.Before} {
		if entry != nil && entry.LogID == f.LogID {
			write.Above = max(write.Above, entry.Number, entry.FirstNumber)
		}
	}
	for _, position := range []*LogPosition{&f.Fanout, &f.Row, f.Base, f.Above} {
		if position != nil && position.LogID == f.LogID {
			write.Above = max(write.Above, position.LogSeq)
		}
	}
	out := ListSendDecision{Write: write}
	if f.LogLast < write.Above {
		out.LogBehind = write.Above - f.LogLast
	}
	if f.Lost && !f.GapNoted {
		out.NoteGap = true
		return out
	}
	if out.LogBehind != 0 {
		return out
	}
	if f.Takeover && f.Now-f.Since < 5000 {
		return out
	}
	out.Send = true
	out.TakeUp = f.Takeover
	return out
}

// ListWriteLanded rejects an answer from another log or at or below a protected number.
func ListWriteLanded(attempt ListWrite, found ListEntry) bool {
	return found.LogID == attempt.LogID && found.WriteID == attempt.Entry.WriteID && found.Number > attempt.After && found.Number > attempt.Above
}

// RowEntry requires the row's number and writing identity under the current log identity.
func RowEntry(position LogPosition, id string, found *ListEntry) (ListEntry, bool) {
	if found == nil || found.LogID != position.LogID || found.Number != position.LogSeq || found.WriteID != id || id == "" {
		return ListEntry{}, false
	}
	return *found, true
}

func listName(entry ListEntry) uint64 {
	if entry.Kind == "handover" && entry.OfList != 0 {
		return entry.OfList
	}
	return firstNumber(entry)
}

func firstNumber(entry ListEntry) uint64 {
	if entry.FirstNumber != 0 {
		return entry.FirstNumber
	}
	return entry.Number
}

// ListPredecessorLost compares a writing's predecessor with fan-out's durable row.
// Without a row, began decides whether the slice had passed the entry at next.Before.
// A began that is absent, unread or of another log counts as passed.
func ListPredecessorLost(rowLogID, rowID string, began LogPosition, next ListEntry) bool {
	if rowID == "" {
		return (next.BeforeID != "" || next.FirstNumber != 0) && (began.LogID != next.LogID || next.Before >= began.LogSeq)
	}
	return rowLogID == next.LogID && rowID != next.WriteID && rowID != next.BeforeID
}
