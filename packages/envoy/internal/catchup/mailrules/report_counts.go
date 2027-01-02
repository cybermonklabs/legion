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
	numbers, whole, known := waiting(f)
	return WaitingCount{Known: known, Count: len(numbers), IsLeast: known && !whole}
}

// FirstWaiting is the lowest number that waits above a number that a host has. Where the row does not reach down to it,
// it is the lowest one that the row lists, so its copy is younger than the one that has waited longest.
func FirstWaiting(f WaitingFacts, above uint64) (seq uint64, found bool) {
	numbers, _, _ := waiting(f)
	at, _ := slices.BinarySearch(numbers, above+1)
	if at == len(numbers) {
		return 0, false
	}
	return numbers[at], true
}

// HeldByProgram counts what a program has and has not confirmed, by the highest number that it has.
func HeldByProgram(f WaitingFacts, highest uint64) WaitingCount {
	numbers, whole, known := waiting(f)
	held, _ := slices.BinarySearch(numbers, highest+1)
	return WaitingCount{Known: known, Count: held, IsLeast: known && !whole && highest > f.Place}
}

func waiting(f WaitingFacts) (numbers []uint64, whole, known bool) {
	if !f.Known || !f.MailboxCurrent || f.PlaceWrong {
		return nil, false, false
	}
	hint := MissingAfter(f.Index, f.Place)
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
			numbers = append(numbers, seq)
		}
	}
	return numbers, hint.Complete, true
}

// SessionTraces says where a session has left something: an entry of its own, or its copy, its record, fan-out's row or
// mark, the record of a move, a presence, or an open look that names it.
type SessionTraces struct {
	Entry  bool
	Copy   bool
	Record bool
	Row    bool
	Behind bool
	Moved  bool
	Heard  bool
	Look   bool
}

// KnownHere needs one trace. That there is none counts only once each place was read.
func KnownHere(t SessionTraces) bool { return t != SessionTraces{} }

// SetPlaceFacts contains independent evidence, read after the record, for a wrong place. Wrong says that the place that
// counts lies above every copy of its mailbox.
type SetPlaceFacts struct {
	Known        bool
	NotKnownHere bool
	Place        Position
	OthersPlace  Position
	Replaced     bool
	Wrong        bool
	RowNewest    uint64
	RowCopy      string
	MailboxFirst uint64
	LogFirst     uint64
	LogID        string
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
	if !f.Wrong {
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
