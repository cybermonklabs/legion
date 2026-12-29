package mailrules

// LandingFacts contains the last session entry, with fan-out's place read before its row.
type LandingFacts struct {
	LogID       string
	RecordLogID string
	Finished    ListEntry
	Recovered   *ListEntry
	Before      *ListEntry
	Landing     *ListEntry
	Fanout      LogPosition
	Row         LogPosition
	RowID       string
	Base        *LogPosition
	Above       *LogPosition
	LogLast     uint64
}

// LandingDecision keeps the chosen entry and its numeric fence even while it waits.
type LandingDecision struct {
	Take      *ListEntry
	Rewrite   *ListWrite
	Writing   ListWrite
	LogBehind uint64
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
		if found.Count > entry.Count {
			entry = found
			if f.Finished.LogID != f.LogID || found.Number > f.Finished.Number {
				return LandingDecision{Take: &entry, Gap: newLogGap}
			}
		} else if found.WriteID == entry.WriteID {
			sameWriting := f.Finished.LogID != f.LogID || found.Number >= f.Finished.Number
			if entry.WriteID != f.Finished.WriteID && f.Finished.LogID == f.LogID {
				sameWriting = found.Number > f.Finished.Number
			}
			passedOver := f.Fanout.LogID == f.LogID && f.Fanout.LogSeq >= found.Number && (f.Row.LogID != f.LogID || f.Row.LogSeq != found.Number || f.RowID != found.WriteID)
			if sameWriting && !passedOver {
				return LandingDecision{Take: &found, Gap: newLogGap || (found.WriteID == f.Finished.WriteID && f.Finished.LogID == f.LogID && found.Number > f.Finished.Number)}
			}
		}
	}
	if entry.Kind == "handover" && entry.LogID != f.LogID {
		entry.OfList = 0
	}
	entry.LogID = f.LogID
	entry.Number, entry.FirstNumber, entry.Before, entry.BeforeID = 0, 0, 0, ""
	if f.Landing != nil && f.Landing.LogID == f.LogID {
		entry.Before, entry.BeforeID = f.Landing.Number, f.Landing.WriteID
	}
	write := ListWrite{Entry: entry, After: entry.Before, LogID: f.LogID}
	send := BeforeListSend(ListSendFacts{Write: write, LogID: f.LogID, LogLast: f.LogLast, Finished: &f.Finished, Before: f.Before, Fanout: f.Fanout, Row: f.Row, Base: f.Base, Above: f.Above, Lost: true, GapNoted: true})
	out := LandingDecision{Writing: send.Write, LogBehind: send.LogBehind, Gap: newLogGap}
	if send.Send {
		out.Rewrite = &out.Writing
	}
	return out
}

// WholeWanted keeps unknown-current-log recovery separate from a known lost number.
type WholeWanted struct {
	Above LogPosition
	Every bool
	Since int64
}

// ReconcileFacts contains the finished copy and separately read log and fan-out facts.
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
	AtRow             *ListEntry
	RowExpired        bool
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
}

// ReconcileDecision retains an older entry for fan-out when the host owes its whole list.
// With take_over, record Gap and the current record identities before storing Entry
// and WholeWanted, then call ReconcileList again; no list answer is permitted yet.
// Reuse the original request base for that recheck; take_over defers its loss gap.
// With take, Entry is already the finished copy and ChangeList may decide the answer.
// ProgramList may clear WholeWanted only with the returned finishing Gap recorded first.
// Preserve call-local gap evidence through read and take_over retries; join it once
// in the mailbox record, rather than drawing another gap ID for each retry.
type ReconcileDecision struct {
	Status        string
	Entry         *ListEntry
	Gap           bool
	Alarm         bool
	WholeWanted   *WholeWanted
	LastCount     uint64
	Above         LogPosition
	Base          *LogPosition
	NumberTooHigh bool
	BaseWrite     string
	OpenStart     bool
	BaseLost      bool
	GapSince      int64
	owedGap       owedListGap
	baseGap       owedListGap
}

// ReconcileList returns the judged Base for subsequent changes and writes and never mistakes lag for loss.
func ReconcileList(f ReconcileFacts) ReconcileDecision {
	preparedFacts, prepared := prepareListBase(ListBaseFacts{LogID: f.LogID, PreviousLogID: f.PreviousLogID, Through: f.Through, Base: f.Base, BaseWrite: f.BaseWrite, AtBase: f.AtBase, LogLast: f.LogLast, Fanout: f.Fanout, Row: f.Row, Newest: f.Finished, Last: f.Newest, Before: f.Before, CopyNumbers: f.CopyNumbers, WholeWanted: f.WholeWanted, Start: f.Start, Whole: f.Whole, OpenLostGap: f.OpenLostGap, Now: f.Now, LogLossAt: f.LogLossAt})
	if prepared.Status != "" {
		return ReconcileDecision{Status: prepared.Status, Base: prepared.Base, BaseWrite: prepared.BaseWrite}
	}
	f.Base = preparedFacts.Base
	out := reconcileList(f)
	out.Base, out.BaseWrite = prepared.Base, prepared.BaseWrite
	out.NumberTooHigh = prepared.NumberTooHigh
	out.BaseLost = out.BaseLost || prepared.BaseLost
	if prepared.BaseLost {
		out.baseGap = out.baseGap.join(prepared.owedGap)
	} else {
		out.owedGap = out.owedGap.join(prepared.owedGap)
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
		out.owedGap = out.owedGap.join(out.baseGap)
	}
	if out.Status == "take_over" && out.WholeWanted != nil {
		var finished ListEntry
		if f.Finished != nil {
			finished = *f.Finished
		}
		if since := WholeWantedGapSince(out.WholeWanted, finished, *out.Entry, f.ProgramList); since != nil {
			out.owedGap = out.owedGap.join(owedListGap{true, *since, false})
			out.WholeWanted = nil
		}
	}
	out.Gap, out.GapSince, out.OpenStart = out.owedGap.present, out.owedGap.since, out.owedGap.openStart
	return out
}

func reconcileList(f ReconcileFacts) ReconcileDecision {
	if !f.RowKnown || !f.AllSlicesPlaced || (!f.RecordsCurrent && !f.BackupReached) {
		return ReconcileDecision{Status: "later"}
	}
	rowCurrent := f.Row.LogID == f.LogID
	row, rowPresent := RowEntry(f.Row, f.RowID, f.AtRow)
	rowPresent = rowPresent && rowCurrent
	var newest *ListEntry
	if f.Newest != nil && f.Newest.LogID == f.LogID {
		newest = f.Newest
	}
	selected := f.Finished
	if !f.RecordsCurrent || f.BothStoresChanged {
		selected = nil
	}
	if rowPresent && (selected == nil || row.Count > selected.Count) {
		selected = &row
	}
	if newest != nil && (selected == nil || newest.Count > selected.Count || ((!f.RecordsCurrent || f.Finished == nil || selected.WriteID != f.Finished.WriteID) && newest.Count == selected.Count)) {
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
	if f.RecordLogID != f.LogID && ((f.Finished != nil && f.Finished.LogID != f.LogID) || (f.WholeWanted != nil && f.WholeWanted.Above.LogID != "" && f.WholeWanted.Above.LogID != f.LogID)) {
		out.owedGap = unknownListGap(f.Now)
		if f.PreviousLogID != "" && f.PreviousLogID == f.RecordLogID {
			out.owedGap = owedListGap{true, f.LogLossAt, false}
		}
	}
	if f.BothStoresChanged {
		if !f.NewestRead {
			out.Status = "read_last"
			return out
		}
		if mark == nil || !mark.Every || f.RecordLogID != f.LogID {
			out.WholeWanted = &WholeWanted{Every: true, Since: f.Now}
		}
		if f.RecordLogID != f.LogID {
			out.owedGap = out.owedGap.join(unknownListGap(f.Now))
		}
	} else if !f.RecordsCurrent {
		out.owedGap = out.owedGap.join(unknownListGap(f.Now))
	}
	if f.Finished != nil && f.Finished.LogID == f.LogID {
		out.Above = LogPosition{f.LogID, f.Finished.Number}
	}
	if rowCurrent {
		out.Above = higherPosition(out.Above, f.Row, f.LogID)
	}
	if f.WholeWanted != nil {
		out.Above = higherPosition(out.Above, f.WholeWanted.Above, f.LogID)
	}
	if f.Base != nil {
		out.Above = higherPosition(out.Above, *f.Base, f.LogID)
	}
	if selected != nil && (!f.RecordsCurrent || f.Finished == nil || *selected != *f.Finished) && selected.LogID == f.LogID && (!f.RecordsCurrent || f.Finished == nil || f.Finished.LogID != f.LogID || selected.Number > f.Finished.Number) {
		out.Alarm = f.RecordsCurrent && !f.BothStoresChanged && f.Finished != nil && selected.WriteID != f.Finished.WriteID && selected.Count > f.Finished.Count
		out.Status = "take_over"
		return out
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
	if f.Base != nil && f.Finished != nil && f.Base.LogID == f.LogID && f.Finished.LogID == f.LogID && f.Base.LogSeq == listName(*f.Finished) {
		baseEntry = f.Finished
	}
	base := classifyListBase(ListBaseFacts{LogID: f.LogID, Base: judgedBase, BaseWrite: f.BaseWrite, AtBase: f.AtBase, Newest: baseEntry, Last: newest, NewestRead: f.NewestRead, WholeWanted: out.WholeWanted, Now: f.Now})
	if base.Status == "read_last" || base.Status == "read_base" || base.Status == "unavailable" {
		out.Status = base.Status
		return out
	}
	out.baseGap = base.owedGap
	out.BaseLost = base.BaseLost
	baseLost := !f.BothStoresChanged && base.Lost
	if baseLost {
		lost = *f.Base
	}
	knownRow := namesEntry(f.Row, f.RowID, f.Finished) || namesEntry(f.Row, f.RowID, f.Before)
	rowLost := !f.BothStoresChanged && rowCurrent && f.Row.LogSeq != 0 && !rowPresent && !knownRow && !f.RowExpired && (f.Finished == nil || f.Finished.LogID != f.LogID || f.Row.LogSeq > f.Finished.Number)
	if rowLost {
		lost = higherPosition(lost, f.Row, f.LogID)
	}
	if lost.LogSeq != 0 {
		if !f.NewestRead {
			out.Status = "read_last"
			return out
		}
		if newest == nil || f.Finished == nil || newest.Count <= f.Finished.Count || baseLost {
			out.WholeWanted = keepWholeWanted(mark, lost, f.Now)
			if f.WholeWanted == nil || f.WholeWanted.Above.LogID != f.LogID || lost.LogSeq > f.WholeWanted.Above.LogSeq {
				out.owedGap = out.owedGap.join(unknownListGap(f.Now))
			}
			switch {
			case baseLost || selected == nil || (out.WholeWanted.Every && (f.Base == nil || f.Base.LogID != f.LogID || f.Base.LogSeq == 0)):
				out.Status = "no_list"
			case selected.LogID != f.LogID:
				out.Status = "repair"
			default:
				out.Status = "take"
			}
			return out
		}
	}
	if f.BothStoresChanged {
		if f.Base == nil || f.Base.LogID != f.LogID || f.Base.LogSeq == 0 || !listCounts(selected) || base.Status == "no_list" {
			out.Status = "no_list"
		} else {
			out.Status = "take"
		}
		return out
	}
	if out.WholeWanted != nil && out.WholeWanted.Every && (f.Base == nil || f.Base.LogID != f.LogID || f.Base.LogSeq == 0) && (selected == nil || selected.LogID == f.LogID) {
		out.Status = "no_list"
		return out
	}
	if selected == nil {
		out.Status = "no_list"
		if f.Row.LogSeq != 0 || !f.RecordsCurrent {
			out.owedGap = out.owedGap.join(unknownListGap(f.Now))
		}
		return out
	}
	if !f.RecordsCurrent || f.Finished == nil {
		out.Status = "take"
		if f.RowExpired && !rowPresent && newest == nil {
			out.Status, out.Entry = "no_list", nil
			out.owedGap = out.owedGap.join(unknownListGap(f.Now))
		}
		return out
	}
	finished := *f.Finished
	if selected.WriteID != finished.WriteID && selected.Count > finished.Count {
		out.Status, out.Alarm = "take", true
		if finished.LogID == f.LogID && selected.Number <= finished.Number {
			out.Status = "repair"
			out.owedGap = out.owedGap.join(unknownListGap(f.Now))
		}
		return out
	}
	if rowPresent && row.WriteID == finished.WriteID && (finished.LogID != f.LogID || row.Number > finished.Number) {
		out.Status, out.Entry = "take", &row
		if finished.LogID == f.LogID {
			out.owedGap = out.owedGap.join(unknownListGap(f.Now))
		}
		return out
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
		return out
	}
	passed := f.Fanout.LogID == f.LogID && f.Fanout.LogSeq >= finished.Number
	olderAbove := (rowPresent && row.Number > finished.Number && row.WriteID != finished.WriteID) || (newest != nil && newest.Number > finished.Number && newest.WriteID != finished.WriteID)
	if !olderAbove && rowCurrent && f.Row.LogSeq == finished.Number && f.RowID == finished.WriteID && !f.RowExpired {
		out.Status = "take"
		return out
	}
	if !olderAbove && !passed && (!rowCurrent || f.Row.LogSeq <= finished.Number) {
		out.Status = "take"
		return out
	}
	stands := namesEntry(LogPosition{f.LogID, finished.Number}, finished.WriteID, f.AtFinished)
	if f.RowExpired && knownRow && !stands && newest == nil {
		out.Status, out.Entry = "no_list", nil
		out.owedGap = out.owedGap.join(unknownListGap(f.Now))
		return out
	}
	out.Status, out.Alarm = "repair", olderAbove || (stands && passed)
	out.owedGap = out.owedGap.join(unknownListGap(f.Now))
	return out
}

func namesEntry(position LogPosition, id string, entry *ListEntry) bool {
	return entry != nil && entry.LogID == position.LogID && entry.Number == position.LogSeq && entry.WriteID == id
}

func higherPosition(a, b LogPosition, logID string) LogPosition {
	if a.LogID != logID {
		a = LogPosition{LogID: logID}
	}
	if b.LogID == logID {
		a.LogSeq = max(a.LogSeq, b.LogSeq)
	}
	return a
}

// WholeWantedAfterList clears only a finished program list proved by matching writing id and why=change.
func WholeWantedAfterList(mark *WholeWanted, finished, next ListEntry, programList bool) *WholeWanted {
	if programList && next.Kind == "list" && next.FirstNumber == 0 && next.Count > finished.Count && next.WriteID != finished.WriteID {
		return nil
	}
	return mark
}

// WholeWantedGapSince is owed before the finished program list clears its mark.
func WholeWantedGapSince(mark *WholeWanted, finished, next ListEntry, programList bool) *int64 {
	if mark == nil || WholeWantedAfterList(mark, finished, next, programList) != nil {
		return nil
	}
	since := mark.Since
	return &since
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
