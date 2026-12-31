package mailrules

// ListIdentityFacts supplies the retained entry and the record read before the copy write.
type ListIdentityFacts struct {
	LogID       string
	RecordLogID string
	Finished    ListEntry
	AtFinished  *ListEntry
	WholeWanted *WholeWanted
}

// ListIdentityDecision permits the copy write only after the record carries the new identity.
type ListIdentityDecision struct {
	Status      string
	RecordLogID string
	Entry       *ListEntry
	WholeWanted *WholeWanted
}

// RecoverListIdentity orders the gap and identity adoption without writing another log entry.
func RecoverListIdentity(f ListIdentityFacts) ListIdentityDecision {
	if f.Finished.LogID == f.LogID {
		return ListIdentityDecision{Status: "current", WholeWanted: f.WholeWanted}
	}
	if f.Finished.WriteID == "" || !namesEntry(LogPosition{f.LogID, f.Finished.Number}, f.Finished.WriteID, f.AtFinished) {
		return ListIdentityDecision{Status: "repair", WholeWanted: f.WholeWanted}
	}
	mark := f.WholeWanted
	if mark != nil {
		mark = &WholeWanted{Every: true, Since: mark.Since}
		if f.WholeWanted.Above.LogID == f.LogID {
			mark.Above = f.WholeWanted.Above
		}
	}
	if f.RecordLogID != f.LogID {
		return ListIdentityDecision{Status: "record_gap", RecordLogID: f.LogID, WholeWanted: mark}
	}
	entry := f.Finished
	entry.LogID = f.LogID
	return ListIdentityDecision{Status: "adopt_copy", Entry: &entry, WholeWanted: mark}
}
