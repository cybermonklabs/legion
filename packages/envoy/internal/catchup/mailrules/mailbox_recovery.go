package mailrules

// LateCopy names a copy returned after its original page.
type LateCopy struct {
	Position Position
	GivenAt  int64
}

// CopyQuestion retains when a mailbox number first needed a server read.
type CopyQuestion struct {
	Seq   uint64
	Since int64
}

// MailboxSeq counts a copy number only under its mailbox identity.
type MailboxSeq struct {
	MailboxID string
	Seq       uint64
}

// MailboxNumbers contains the record fields changed with a mailbox recovery gap. Withheld are the copies above Place
// that a reader's rights hid from it, as NoteWithheld joins them.
type MailboxNumbers struct {
	MailboxID          string
	Place              Position
	OthersPlace        Position
	MaybeUpTo          MailboxSeq
	Gaps               []Gap
	Refused            []RefusalReservation
	Late               []LateCopy
	GivenAgain         *ReplayStretch
	NotedLost          []NumberRange
	MustAsk            []CopyQuestion
	Withheld           []NumberRange
	PassedUnseen       *UnseenCopy
	OthersPassedUnseen *UnseenCopy
}

// PlaceFor is where a reader goes on. For the session itself that is Place, and for one that has replaced it the higher
// of Place and OthersPlace.
func (n MailboxNumbers) PlaceFor(replaced bool) Position {
	if replaced && n.OthersPlace.Seq > n.Place.Seq {
		return n.OthersPlace
	}
	return n.Place
}

// MailboxRecoveryPart contains the old part and the recovery boundary for one changed identity part.
type MailboxRecoveryPart struct {
	PreviousPart string
	Before       string
	Through      uint64
}

// MailboxRecoveryFacts supplies only changed, settled identity parts and the gap written with their cuts.
// Newest is the newest mailbox number read under MailboxID for this transition.
// RecordsRestored says that the record names another identity of the records' own store.
type MailboxRecoveryFacts struct {
	MailboxID       string
	Parts           []MailboxRecoveryPart
	RecordsRestored bool
	Gap             Gap
	JoinedID        string
	Newest          uint64
}

// MailboxRecoveryDecision bundles every cut and its gap for one conditional record write.
type MailboxRecoveryDecision struct {
	Record   MailboxNumbers
	Write    bool
	GapsFull bool
}

// RecoverMailbox writes the identity, gap, copy cuts and MaybeUpTo together.
// Restored records cut nothing: their places can only be too low.
func RecoverMailbox(record MailboxNumbers, f MailboxRecoveryFacts) MailboxRecoveryDecision {
	if record.MailboxID == f.MailboxID && !f.RecordsRestored {
		return MailboxRecoveryDecision{Record: record}
	}
	gap := AddGap(record.Gaps, f.Gap, f.JoinedID)
	if !gap.Write {
		return MailboxRecoveryDecision{GapsFull: gap.GapsFull}
	}
	out := record
	out.MaybeUpTo = MailboxSeq{MailboxID: f.MailboxID, Seq: f.Newest}
	out.Gaps = gap.Gaps
	if record.MailboxID == f.MailboxID {
		return MailboxRecoveryDecision{Record: out, Write: true}
	}
	through := mailboxRecoveryThrough(f.Parts)
	out.MailboxID = f.MailboxID
	out.Place = clipMailboxPlace(record.Place, through)
	out.OthersPlace = clipMailboxPlace(record.OthersPlace, through)
	out.Refused = nil
	for _, refusal := range record.Refused {
		if refusal.Seq <= through {
			out.Refused = append(out.Refused, refusal)
		}
	}
	out.Late = nil
	for _, late := range record.Late {
		if late.Position.Seq <= through {
			out.Late = append(out.Late, late)
		}
	}
	out.GivenAgain = nil
	if record.GivenAgain != nil && record.GivenAgain.Next <= through {
		stretch := *record.GivenAgain
		stretch.MailboxID = f.MailboxID
		stretch.To = min(stretch.To, through)
		out.GivenAgain = &stretch
	}
	out.NotedLost = clipRanges(record.NotedLost, through)
	out.MustAsk = nil
	for _, question := range record.MustAsk {
		if question.Seq <= through {
			out.MustAsk = append(out.MustAsk, question)
		}
	}
	out.Withheld = clipRanges(record.Withheld, through)
	out.PassedUnseen = retainUnseenCopy(record.PassedUnseen, through)
	out.OthersPassedUnseen = retainUnseenCopy(record.OthersPassedUnseen, through)
	return MailboxRecoveryDecision{Record: out, Write: true}
}

func clipMailboxPlace(place Position, through uint64) Position {
	place.Seq = min(place.Seq, through)
	if place.Seq == 0 {
		place.LogSeq = 0
	}
	return place
}

func clipRanges(ranges []NumberRange, through uint64) (out []NumberRange) {
	for _, each := range ranges {
		if each.From <= through {
			each.To = min(each.To, through)
			out = append(out, each)
		}
	}
	return out
}

func retainUnseenCopy(at *UnseenCopy, through uint64) *UnseenCopy {
	if at == nil || at.Seq > through {
		return nil
	}
	out := *at
	return &out
}

func mailboxRecoveryThrough(parts []MailboxRecoveryPart) uint64 {
	if len(parts) == 0 {
		return 0
	}
	through := parts[0].Through
	for _, part := range parts {
		if part.PreviousPart == "" || part.Before != part.PreviousPart {
			return 0
		}
		through = min(through, part.Through)
	}
	return through
}
