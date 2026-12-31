package mailrules

import "slices"

// NumberRange includes both ends of a noted loss.
type NumberRange struct {
	From uint64
	To   uint64
}

// WaitingFacts contains the row's numbers and separately read record identities.
type WaitingFacts struct {
	Known          bool
	MailboxCurrent bool
	PlaceWrong     bool
	Place          uint64
	StoreFirst     uint64
	Index          MailboxIndex
	Refused        []uint64
	Noted          []NumberRange
}

// WaitingCount omits dependent counts when the record's numbers cannot count.
type WaitingCount struct {
	Known   bool
	Count   int
	IsLeast bool
}

// ReportWaiting counts row numbers, not the difference between sparse sequence numbers.
func ReportWaiting(f WaitingFacts) WaitingCount {
	if !f.Known || !f.MailboxCurrent || f.PlaceWrong {
		return WaitingCount{}
	}
	hint := MissingAfter(f.Index, f.Place)
	out := WaitingCount{Known: true, IsLeast: !hint.Complete}
	for _, seq := range hint.Numbers {
		if seq < f.StoreFirst || slices.Contains(f.Refused, seq) {
			continue
		}
		noted := false
		for _, loss := range f.Noted {
			if seq >= loss.From && seq <= loss.To {
				noted = true
				break
			}
		}
		if !noted {
			out.Count++
		}
	}
	return out
}

// SetPlaceFacts contains independent evidence, read after the record, for a wrong place.
type SetPlaceFacts struct {
	Known         bool
	NotKnownHere  bool
	Place         Position
	OthersPlace   Position
	Replaced      bool
	RowNewest     uint64
	MailboxNewest uint64
	RowCopy       string
	MailboxFirst  uint64
	LogFirst      uint64
	LogID         string
}

// SetPlaceDecision pairs both repaired places with a gap in the same conditional write.
type SetPlaceDecision struct {
	Status      string
	Place       Position
	OthersPlace Position
	Gap         bool
}

// SetPlace refuses repair while the mailbox itself needs recovery.
func SetPlace(f SetPlaceFacts) SetPlaceDecision {
	if !f.Known {
		return SetPlaceDecision{Status: "unavailable"}
	}
	if f.NotKnownHere {
		return SetPlaceDecision{Status: "not_known_here"}
	}
	place := f.Place
	if f.Replaced && f.OthersPlace.Seq > place.Seq {
		place = f.OthersPlace
	}
	if f.RowNewest != 0 && f.RowCopy != "present" && f.RowCopy != "expired" {
		return SetPlaceDecision{Status: "not_there"}
	}
	if f.RowNewest != f.MailboxNewest || place.Seq <= f.RowNewest || place.Seq < f.MailboxFirst {
		return SetPlaceDecision{Status: "right", Place: place, OthersPlace: f.OthersPlace}
	}
	if f.MailboxFirst == 0 || f.LogFirst == 0 {
		return SetPlaceDecision{Status: "unavailable"}
	}
	reset := Position{Seq: f.MailboxFirst - 1, LogID: f.LogID, LogSeq: f.LogFirst - 1}
	if reset.Seq == 0 {
		reset.LogSeq = 0
	}
	out := SetPlaceDecision{Status: "set", Place: reset, OthersPlace: f.OthersPlace, Gap: true}
	if f.Replaced {
		out.OthersPlace = reset
	}
	return out
}
