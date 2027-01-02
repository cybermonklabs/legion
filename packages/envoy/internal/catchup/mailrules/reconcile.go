package mailrules

// LandingFacts contains the last session entry, with fan-out's place read before its row.
// PreviousRead says that PreviousLogID, the identity just before LogID, and Through, the last number both share, were read.
// AtFirst reads the handover's first number after LogLast has reached it.
type LandingFacts struct {
	LogID         string
	RecordLogID   string
	Finished      ListEntry
	Recovered     *ListEntry
	Before        *ListEntry
	Landing       *ListEntry
	Fanout        LogPosition
	Row           LogPosition
	RowID         string
	RowLogID      string
	Base          *LogPosition
	Above         *LogPosition
	LogLast       uint64
	PreviousRead  bool
	PreviousLogID string
	Through       uint64
	AtFirst       *ListBaseRead
}

// LandingDecision keeps the chosen entry and its numeric fence even while it waits.
// ReadFirst names a handover's first number whose owner is unread; Writing may not be stored before that read.
type LandingDecision struct {
	Take      *ListEntry
	Writing   ListWrite
	Send      bool
	LogBehind uint64
	ReadFirst *LogPosition
	Gap       bool
}

// BeforeListRewrite never puts a newer low entry into force at an older known number.
func BeforeListRewrite(f LandingFacts) LandingDecision {
	newLogGap := f.Finished.LogID != f.LogID && f.RecordLogID != f.LogID
	entry := f.Finished
	if f.Recovered != nil && f.Recovered.LogID == f.LogID && f.Recovered.Count > entry.Count {
		entry = *f.Recovered
	}
	if f.Landing != nil && f.Landing.LogID == f.LogID {
		found := *f.Landing
		if found.WriteID != entry.WriteID && newerEntry(found, entry, &f.Finished) {
			entry = found
			if f.Finished.LogID != f.LogID || found.Number > f.Finished.Number {
				return LandingDecision{Take: &entry, Gap: newLogGap}
			}
		} else if found.WriteID == entry.WriteID {
			sameWriting := f.Finished.LogID != f.LogID || found.Number >= f.Finished.Number
			if entry.WriteID != f.Finished.WriteID && f.Finished.LogID == f.LogID {
				sameWriting = found.Number > f.Finished.Number
			}
			passedOver := passedFinishedEntry(f.LogID, f.Fanout, f.Row, f.RowID, f.RowLogID, found, &found)
			if sameWriting && !passedOver {
				return LandingDecision{Take: &found, Gap: newLogGap || (found.WriteID == f.Finished.WriteID && f.Finished.LogID == f.LogID && found.Number > f.Finished.Number)}
			}
		}
	}
	if entry.Kind == "handover" && entry.LogID != f.LogID {
		entry.OfList = 0
	}
	first, unread := keptFirstNumber(f, entry)
	entry.LogID = f.LogID
	entry.Number, entry.FirstNumber, entry.Before, entry.BeforeID = 0, first, 0, ""
	if f.Landing != nil && f.Landing.LogID == f.LogID {
		entry.Before, entry.BeforeID = f.Landing.Number, f.Landing.WriteID
	}
	write := ListWrite{Entry: entry, After: entry.Before, Above: first, LogID: f.LogID}
	send := BeforeListSend(ListSendFacts{Write: write, LogID: f.LogID, LogLast: f.LogLast, Finished: &f.Finished, Before: f.Before, Fanout: f.Fanout, Row: f.Row, Base: f.Base, Above: f.Above, Lost: true, GapNoted: true})
	out := LandingDecision{Writing: send.Write, LogBehind: send.LogBehind, Gap: newLogGap}
	if unread != nil && (unread.LogID != f.LogID || send.Send) {
		out.ReadFirst = unread
	} else if send.Send {
		out.Send = true
	}
	return out
}

func keptFirstNumber(f LandingFacts, entry ListEntry) (uint64, *LogPosition) {
	number := firstNumber(entry)
	if entry.Kind != "handover" || number == 0 {
		return 0, nil
	}
	position := &LogPosition{entry.LogID, number}
	if entry.LogID != f.LogID {
		if !f.PreviousRead {
			return 0, position
		}
		if entry.LogID == f.PreviousLogID && number <= f.Through {
			return number, nil
		}
		return 0, nil
	}
	switch f.AtFirst.finds(f.LogID, number) {
	case "read_base", "unavailable":
		return number, position
	case "entry":
		if firstWrite(*f.AtFirst.Entry) != firstWrite(entry) {
			return 0, nil
		}
	case "other":
		return 0, nil
	}
	return number, nil
}

// WholeWanted keeps unknown-current-log recovery separate from a known lost number.
type WholeWanted struct {
	Above LogPosition
	Every bool
	Since int64
}

// ReconcileFacts contains the finished copy and separately read log and fan-out facts.
// Row and RowID are the list that fan-out's row names, under the log_id of that list, and RowLogID is the row's own log_id. The two differ once fan-out has moved the row on in
// a new log and has kept its list.
// RowExpired says that Row is below the log's first number, and Copied that the records hold a copy, be it one without a list.
// RestoreNoted says that the session's record names the records' present identity. The write that put it there brought the gap for the restore, if one was owed.
// RecordsLostAt is when a restore of the records says that their loss began, and 0 where it says nothing of the records that the session was last compared in. It is the start of
// the gap for a session that has no record.
// NotedListLost and NotedListAgain are the record's numbers under LogID: the highest one of fan-out's row whose loss a gap has told, be it by both stores or by age, and the
// highest one at which a list was found standing again. Each speaks for its own finding alone.
type ReconcileFacts struct {
	LogID             string
	RecordLogID       string
	Finished          *ListEntry
	Before            *ListEntry
	Newest            *ListEntry
	NewestRead        bool
	AtFinished        *ListEntry
	Row               LogPosition
	RowID             string
	RowLogID          string
	AtRow             *ListEntry
	RowExpired        bool
	Copied            bool
	Fanout            LogPosition
	Base              *LogPosition
	WholeWanted       *WholeWanted
	BaseWrite         string
	PreviousLogID     string
	Through           uint64
	AtBase            *ListBaseRead
	ProgramList       bool
	LastCount         uint64
	Now               int64
	RecordsCurrent    bool
	RestoreNoted      bool
	RecordsLostAt     int64
	BackupReached     bool
	BothStoresChanged bool
	RowKnown          bool
	AllSlicesPlaced   bool
	LogLast           uint64
	CopyNumbers       []LogPosition
	Start             bool
	Whole             bool
	LogLossAt         int64
	OpenLostGap       bool
	NotedListLost     uint64
	NotedListAgain    uint64
}

// ReconcileDecision retains an older entry for fan-out when the host owes its whole list.
// With take_over, record Gap and the current record identities before storing Entry
// and WholeWanted, then call ReconcileList again; no list answer is permitted yet.
// Reuse the original request base for that recheck; take_over defers its loss gap.
// With take, Entry is already the finished copy and ChangeList may decide the answer.
// ProgramList may clear WholeWanted only with the returned finishing Gap recorded first.
// Preserve call-local gap evidence through read and take_over retries; join it once
// in the mailbox record, rather than drawing another gap ID for each retry.
// NotedListLost and NotedListAgain go into the record in the write of Gap. Whoever finds the same loss from an older copy reads them there.
type ReconcileDecision struct {
	Status         string
	Entry          *ListEntry
	Gap            bool
	Alarm          bool
	WholeWanted    *WholeWanted
	LastCount      uint64
	Above          LogPosition
	Base           *LogPosition
	NumberTooHigh  bool
	BaseWrite      string
	OpenStart      bool
	BaseLost       bool
	GapSince       int64
	NotedListLost  uint64
	NotedListAgain uint64
}

// ReconcileList returns the judged Base for subsequent changes and writes and never mistakes lag for loss.
func ReconcileList(f ReconcileFacts) ReconcileDecision {
	preparedFacts, prepared, preparedGap := prepareListBase(ListBaseFacts{LogID: f.LogID, PreviousLogID: f.PreviousLogID, Through: f.Through, Base: f.Base, BaseWrite: f.BaseWrite, AtBase: f.AtBase, LogLast: f.LogLast, Fanout: f.Fanout, Row: f.Row, Finished: f.Finished, Newest: f.Newest, Before: f.Before, CopyNumbers: f.CopyNumbers, WholeWanted: f.WholeWanted, Start: f.Start, Whole: f.Whole, OpenLostGap: f.OpenLostGap, Now: f.Now, LogLossAt: f.LogLossAt})
	out := ReconcileDecision{Status: prepared.Status, Base: prepared.Base, BaseWrite: prepared.BaseWrite}
	gap := preparedGap
	if prepared.Status == "" {
		f.Base = preparedFacts.Base
		var baseGap owedListGap
		out, gap = reconcileList(f)
		if out.BaseLost {
			baseGap = unknownListGap(f.Now)
		}
		out.Base, out.BaseWrite = prepared.Base, prepared.BaseWrite
		out.NumberTooHigh = prepared.NumberTooHigh
		out.BaseLost = out.BaseLost || prepared.BaseLost
		if prepared.BaseLost {
			baseGap = baseGap.join(preparedGap)
		} else {
			gap = gap.join(preparedGap)
		}
		if (out.Status == "take" || out.Status == "no_list") && out.Entry != nil && (!f.RecordsCurrent || f.Finished == nil || *out.Entry != *f.Finished) {
			if f.RecordsCurrent && f.Finished != nil && out.Entry.LogID == f.Finished.LogID && out.Entry.Number <= f.Finished.Number {
				out.Status = "repair"
			} else {
				out.Status = "take_over"
			}
		}
		if out.Status == "take_over" {
			out.BaseLost = false
		} else {
			gap = gap.join(baseGap)
		}
		if out.Status == "take_over" && out.WholeWanted != nil {
			var finished ListEntry
			if f.Finished != nil {
				finished = *f.Finished
			}
			var since *int64
			out.WholeWanted, since = WholeWantedAfterList(out.WholeWanted, finished, *out.Entry, f.ProgramList)
			if since != nil {
				gap = gap.join(owedListGap{true, *since, false})
			}
		}
	}
	out.Gap, out.GapSince, out.OpenStart = gap.present, gap.since, gap.openStart
	return out
}

func reconcileList(f ReconcileFacts) (ReconcileDecision, owedListGap) {
	if !f.RowKnown || !f.AllSlicesPlaced || (!f.RecordsCurrent && !f.BackupReached) {
		return ReconcileDecision{Status: "later"}, owedListGap{}
	}
	rowCurrent := f.Row.LogID == f.LogID
	row, rowPresent := RowEntry(f.Row, f.RowID, f.AtRow)
	rowPresent = rowPresent && rowCurrent
	var newest *ListEntry
	if f.Newest != nil && f.Newest.LogID == f.LogID {
		newest = f.Newest
	}
	standing := f.Finished
	if !f.RecordsCurrent {
		standing = nil
	}
	selected := standing
	if f.BothStoresChanged {
		selected = nil
	}
	if rowPresent && (selected == nil || row.Count > selected.Count) {
		selected = &row
	}
	if newest != nil && (selected == nil || newerEntry(*newest, *selected, standing)) {
		selected = newest
	}
	lastCount := f.LastCount
	if selected != nil {
		lastCount = max(lastCount, selected.Count)
	}
	mark := f.WholeWanted
	if mark != nil && mark.Above.LogID != "" && mark.Above.LogID != f.LogID {
		mark = &WholeWanted{Every: true, Since: mark.Since}
	}
	out := ReconcileDecision{Entry: selected, LastCount: lastCount, WholeWanted: mark}
	restored := !f.RecordsCurrent && !f.RestoreNoted
	var gap owedListGap
	if f.RecordLogID != f.LogID && ((f.Finished != nil && f.Finished.LogID != f.LogID) || (f.WholeWanted != nil && f.WholeWanted.Above.LogID != "" && f.WholeWanted.Above.LogID != f.LogID)) {
		gap = unknownListGap(f.Now)
		if f.PreviousLogID != "" && f.PreviousLogID == f.RecordLogID {
			gap = owedListGap{true, f.LogLossAt, LostNewest(f.Finished, f.PreviousLogID, f.Through)}
		}
	}
	if f.BothStoresChanged {
		if !f.NewestRead {
			out.Status = "read_last"
			return out, gap
		}
		if mark == nil || !mark.Every || f.RecordLogID != f.LogID {
			out.WholeWanted = &WholeWanted{Every: true, Since: f.Now}
		}
		if f.RecordLogID != f.LogID {
			gap = gap.join(unknownListGap(f.Now))
		}
	} else if restored {
		gap = gap.join(restoredListGap(f))
	}
	if f.Finished != nil && f.Finished.LogID == f.LogID {
		out.Above = LogPosition{f.LogID, f.Finished.Number}
	}
	if rowCurrent {
		out.Above = HigherPosition(out.Above, f.Row, f.LogID)
	}
	if f.WholeWanted != nil {
		out.Above = HigherPosition(out.Above, f.WholeWanted.Above, f.LogID)
	}
	if f.Base != nil {
		out.Above = HigherPosition(out.Above, *f.Base, f.LogID)
	}
	if selected != nil && (!f.RecordsCurrent || f.Finished == nil || *selected != *f.Finished) && selected.LogID == f.LogID && (!f.RecordsCurrent || f.Finished == nil || f.Finished.LogID != f.LogID || selected.Number > f.Finished.Number) {
		out.Alarm = f.RecordsCurrent && !f.BothStoresChanged && f.Finished != nil && selected.WriteID != f.Finished.WriteID && selected.Count > f.Finished.Count
		out.Status = "take_over"
		return out, gap
	}
	if again := finishedAgain(f, rowPresent, &row, newest); selected != nil && again != nil && selected.WriteID == again.WriteID {
		out.Status, out.Entry = "take_over", again
		if f.Finished.LogID == f.LogID && again.Number > f.NotedListAgain {
			gap, out.NotedListAgain = gap.join(unknownListGap(f.Now)), again.Number
		}
		return out, gap
	}
	lost := LogPosition{LogID: f.LogID}
	baseEntry := selected
	judgedBase := f.Base
	if baseEntry != nil && baseEntry.LogID != f.LogID {
		if namesEntry(LogPosition{f.LogID, baseEntry.Number}, baseEntry.WriteID, f.AtFinished) {
			retained := *baseEntry
			retained.LogID = f.LogID
			baseEntry = &retained
		} else {
			judgedBase = nil
		}
	}
	if f.Base != nil && f.Finished != nil && f.Finished.LogID == f.LogID && f.Base.LogSeq == listName(*f.Finished) {
		baseEntry = f.Finished
	}
	base := classifyListBase(ListBaseFacts{LogID: f.LogID, Base: judgedBase, BaseWrite: f.BaseWrite, AtBase: f.AtBase, Finished: baseEntry, Newest: newest, NewestRead: f.NewestRead, WholeWanted: out.WholeWanted, Now: f.Now})
	if base.Status == "read_last" || base.Status == "read_base" || base.Status == "unavailable" {
		out.Status = base.Status
		return out, gap
	}
	out.BaseLost = base.BaseLost
	baseLost := !f.BothStoresChanged && base.Lost
	if baseLost {
		lost = *f.Base
	}
	knownRow := namesEntry(f.Row, f.RowID, f.Finished) || namesEntry(f.Row, f.RowID, f.Before)
	rowLost := !f.BothStoresChanged && rowCurrent && f.Row.LogSeq != 0 && !rowPresent && !knownRow && !f.RowExpired && (f.Finished == nil || f.Finished.LogID != f.LogID || f.Row.LogSeq > f.Finished.Number)
	if rowLost {
		lost = HigherPosition(lost, f.Row, f.LogID)
	}
	if lost.LogSeq != 0 {
		if !f.NewestRead {
			out.Status = "read_last"
			return out, gap
		}
		if newest == nil || f.Finished == nil || newest.Count <= f.Finished.Count || baseLost {
			out.WholeWanted = keepWholeWanted(mark, lost, f.Now)
			if rowLost && f.Row.LogSeq > f.NotedListLost {
				gap, out.NotedListLost = gap.join(unknownListGap(f.Now)), f.Row.LogSeq
			}
			if baseLost && (f.WholeWanted == nil || f.WholeWanted.Above.LogID != f.LogID || f.Base.LogSeq > f.WholeWanted.Above.LogSeq) {
				gap = gap.join(unknownListGap(f.Now))
			}
			switch {
			case baseLost || selected == nil || (out.WholeWanted.Every && f.Base == nil):
				out.Status = "no_list"
			case selected.LogID != f.LogID:
				out.Status = "repair"
			default:
				out.Status = "take"
			}
			return out, gap
		}
	}
	if f.BothStoresChanged {
		if f.Base == nil || !listCounts(selected) || base.Status == "no_list" {
			out.Status = "no_list"
		} else {
			out.Status = "take"
		}
		return out, gap
	}
	passedOver := f.RecordsCurrent && f.Finished != nil && passedFinishedEntry(f.LogID, f.Fanout, f.Row, f.RowID, f.RowLogID, *f.Finished, f.AtFinished)
	askWhole := out.WholeWanted != nil && out.WholeWanted.Every && f.Base == nil
	if askWhole && (selected == nil || selected.LogID == f.LogID && !passedOver) {
		out.Status = "no_list"
		return out, gap
	}
	if selected == nil {
		out.Status = "no_list"
		outlived := f.Copied && (f.RowExpired || !rowCurrent && f.RecordLogID == f.LogID)
		if f.Row.LogSeq != 0 && !outlived {
			gap = gap.join(unknownListGap(f.Now))
		}
		return out, gap
	}
	finished := *f.Finished
	if selected.WriteID != finished.WriteID && selected.Count > finished.Count {
		out.Status, out.Alarm = "repair", true
		gap = gap.join(unknownListGap(f.Now))
		return out, gap
	}
	if finished.LogID != f.LogID {
		identity := RecoverListIdentity(ListIdentityFacts{LogID: f.LogID, RecordLogID: f.RecordLogID, Finished: finished, AtFinished: f.AtFinished, WholeWanted: out.WholeWanted})
		out.WholeWanted = identity.WholeWanted
		switch identity.Status {
		case "adopt_copy":
			out.Status, out.Entry = "take", identity.Entry
		case "record_gap":
			retained := finished
			retained.LogID = f.LogID
			out.Status, out.Entry = "take", &retained
		default:
			out.Status = "repair"
		}
		return out, gap
	}
	passed := f.Fanout.LogID == f.LogID && f.Fanout.LogSeq >= finished.Number && !namedBeforeTheLoss(f.LogID, f.Row, f.RowID, f.RowLogID, finished, f.AtFinished)
	olderAbove := (rowPresent && row.Number > finished.Number && row.WriteID != finished.WriteID) || (newest != nil && newest.Number > finished.Number && newest.WriteID != finished.WriteID)
	if !olderAbove && rowCurrent && f.Row.LogSeq == finished.Number && f.RowID == finished.WriteID && !f.RowExpired {
		out.Status = "take"
		return out, gap
	}
	if !olderAbove && !passed && (!rowCurrent || f.Row.LogSeq <= finished.Number) {
		out.Status = "take"
		return out, gap
	}
	stands := namesEntry(LogPosition{f.LogID, finished.Number}, finished.WriteID, f.AtFinished)
	if f.RowExpired && namesEntry(f.Row, f.RowID, f.Finished) && !stands && newest == nil {
		out.Status, out.Entry = "no_list", nil
		if f.Row.LogSeq > f.NotedListLost {
			gap, out.NotedListLost = gap.join(unknownListGap(f.Now)), f.Row.LogSeq
		}
		return out, gap
	}
	out.Status, out.Alarm = "repair", olderAbove || (stands && passed)
	gap = gap.join(unknownListGap(f.Now))
	return out, gap
}

func restoredListGap(f ReconcileFacts) owedListGap {
	if f.RecordsLostAt != 0 {
		return owedListGap{true, f.RecordsLostAt, false}
	}
	return unknownListGap(f.Now)
}

func finishedAgain(f ReconcileFacts, rowPresent bool, row, newest *ListEntry) *ListEntry {
	if f.Finished == nil {
		return nil
	}
	var again *ListEntry
	if rowPresent && row.WriteID == f.Finished.WriteID && (f.Finished.LogID != f.LogID || row.Number > f.Finished.Number) {
		again = row
	}
	if newest != nil && newest.WriteID == f.Finished.WriteID && f.Finished.LogID == f.LogID && newest.Number > f.Finished.Number && (again == nil || newest.Number > again.Number) {
		again = newest
	}
	return again
}

func passedFinishedEntry(logID string, fanout, row LogPosition, rowID, rowLogID string, finished ListEntry, at *ListEntry) bool {
	return finished.LogID == logID && fanout.LogID == logID && fanout.LogSeq >= finished.Number && !namesEntry(row, rowID, &finished) && !namedBeforeTheLoss(logID, row, rowID, rowLogID, finished, at)
}

func namedBeforeTheLoss(logID string, row LogPosition, rowID, rowLogID string, finished ListEntry, at *ListEntry) bool {
	return rowLogID != logID && row.LogSeq == finished.Number && rowID == finished.WriteID && namesEntry(LogPosition{logID, finished.Number}, finished.WriteID, at)
}

func newerEntry(last, chosen ListEntry, finished *ListEntry) bool {
	return last.Count > chosen.Count || last.Count == chosen.Count && (finished == nil || chosen.WriteID != finished.WriteID)
}

func namesEntry(position LogPosition, id string, entry *ListEntry) bool {
	return entry != nil && entry.LogID == position.LogID && entry.Number == position.LogSeq && entry.WriteID == id
}

// HigherPosition is the higher of a and b in the log logID. One of another log does not count, and LogSeq is 0 where
// neither does.
func HigherPosition(a, b LogPosition, logID string) LogPosition {
	if a.LogID != logID {
		a = LogPosition{LogID: logID}
	}
	if b.LogID == logID {
		a.LogSeq = max(a.LogSeq, b.LogSeq)
	}
	return a
}

// WholeWantedAfterList clears the mark only for a finished list of a program, and returns the start of the gap to record first.
// programList says that a program's call asked for the writing: its id is that of next, and its why is change.
// It is false for why=closed, a list from which the service itself took a closed topic, since only a program can supply the whole list.
func WholeWantedAfterList(mark *WholeWanted, finished, next ListEntry, programList bool) (*WholeWanted, *int64) {
	if mark != nil && programList && next.Kind == "list" && next.FirstNumber == 0 && next.Count > finished.Count && next.WriteID != finished.WriteID {
		since := mark.Since
		return nil, &since
	}
	return mark, nil
}

func keepWholeWanted(old *WholeWanted, above LogPosition, now int64) *WholeWanted {
	out := WholeWanted{Above: above, Every: old != nil && old.Every, Since: now}
	if old != nil && old.Above.LogID == above.LogID {
		out = *old
		if above.LogSeq > out.Above.LogSeq {
			out.Above.LogSeq = above.LogSeq
			out.Since = now
		}
	}
	return &out
}
