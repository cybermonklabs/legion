package mailrules

import (
	"cmp"
	"slices"
)

// LateCopy names a copy returned after its original page.
type LateCopy struct {
	Position Position
	GivenAt  int64
}

// CopyQuestion retains when a mailbox number first needed a server read. Its copy was stored before Since.
type CopyQuestion struct {
	Seq   uint64
	Since int64
}

func (q CopyQuestion) endedBy(now int64) bool { return now-q.Since >= mailKeptMS }

// StillToAsk leaves out of saved the numbers in ended, and those at or below place that have stood for 72 hours. Above
// place that time does not count, since the next page would ask for the number anew and wait for it once more.
func StillToAsk(saved []CopyQuestion, ended []uint64, place uint64, now int64) []CopyQuestion {
	return slices.DeleteFunc(slices.Clone(saved), func(question CopyQuestion) bool {
		return slices.Contains(ended, question.Seq) || question.Seq <= place && question.endedBy(now)
	})
}

// StillLate leaves out of saved the copies whose numbers are in ended, and those given 72 hours ago, since each was
// stored before that. It goes by the age of a question, whatever the place: no page asks for a late copy anew.
func StillLate(saved []LateCopy, ended []uint64, now int64) []LateCopy {
	return slices.DeleteFunc(slices.Clone(saved), func(late LateCopy) bool {
		return slices.Contains(ended, late.Position.Seq) || CopyQuestion{Seq: late.Position.Seq, Since: late.GivenAt}.endedBy(now)
	})
}

const questionsMax = 256

// AskFor adds those of numbers that saved lacks, each since now. A page waits at the last of numbers. Of more than 256 the
// lowest go, so those at or below the place first, but never the one at which the page waits. A number that goes here is
// not asked for again, and its copy does not come late.
func AskFor(saved []CopyQuestion, numbers []uint64, now int64) []CopyQuestion {
	if len(numbers) == 0 {
		return saved
	}
	asked := slices.Clone(saved)
	for _, number := range numbers {
		if !slices.ContainsFunc(asked, func(question CopyQuestion) bool { return question.Seq == number }) {
			asked = append(asked, CopyQuestion{Seq: number, Since: now})
		}
	}
	over := len(asked) - questionsMax
	if over <= 0 {
		return asked
	}
	waits := numbers[len(numbers)-1]
	mayGo := slices.DeleteFunc(slices.Clone(asked), func(question CopyQuestion) bool { return question.Seq == waits })
	slices.SortFunc(mayGo, func(a, b CopyQuestion) int { return cmp.Compare(a.Seq, b.Seq) })
	last := mayGo[over-1].Seq
	return slices.DeleteFunc(asked, func(question CopyQuestion) bool { return question.Seq <= last && question.Seq != waits })
}

// MailboxSeq counts a copy number only under its mailbox identity.
type MailboxSeq struct {
	MailboxID string
	Seq       uint64
}

// MailboxNumbers contains the record fields changed with a mailbox recovery gap. Withheld are the copies above Place
// that a reader's rights hid from it, as NoteWithheld joins them. LastEndedGivenAt is the given_at of the showing that
// ended last, which nothing here changes. An open showing or a late copy can have a higher one. MoveLost is the move
// whose losses on the old side no page has judged yet, and 0 without one.
type MailboxNumbers struct {
	MailboxID          string
	Place              Position
	OthersPlace        Position
	MaybeUpTo          MailboxSeq
	Gaps               []Gap
	Refused            []RefusalReservation
	Late               []LateCopy
	GivenAgain         *ReplayStretch
	LastEndedGivenAt   int64
	NotedLost          []NumberRange
	MustAsk            []CopyQuestion
	Withheld           []NumberRange
	PassedUnseen       *UnseenCopy
	OthersPassedUnseen *UnseenCopy
	MoveLost           uint64
	// CoveredUpTo is as NoteOpenStart leaves it, and ends once Place has reached it.
	CoveredUpTo MailboxSeq
	// FormerHandled is as NoteFormerHandled leaves it, and empty without one.
	FormerHandled LogPosition
}

// PlaceFor is where a reader goes on. For the session itself that is Place, and for one that has replaced it the higher
// of Place and OthersPlace.
func (n MailboxNumbers) PlaceFor(replaced bool) Position {
	if replaced && n.OthersPlace.Seq > n.Place.Seq {
		return n.OthersPlace
	}
	return n.Place
}

// Noted says that a session was told that the copy with this number is missing.
func (n MailboxNumbers) Noted(number uint64) bool {
	return slices.ContainsFunc(n.NotedLost, func(lost NumberRange) bool { return lost.From <= number && number <= lost.To })
}

// MayComeLate has the numbers of MustAsk whose copies a server can still bring: the session was told that they are
// missing, the place of the reader has passed them, and their 72 hours are not over.
func (n MailboxNumbers) MayComeLate(replaced bool, now int64) (numbers []uint64) {
	place := n.PlaceFor(replaced).Seq
	for _, question := range n.MustAsk {
		if question.Seq <= place && n.Noted(question.Seq) && !question.endedBy(now) {
			numbers = append(numbers, question.Seq)
		}
	}
	return numbers
}

const lateMax = 256

// NoteLate moves copies that a server has brought from MustAsk to Late, each dated after every given_at of the record.
// Where Late is full, a copy stays in MustAsk until a receipt has made room.
func NoteLate(record MailboxNumbers, came []Position, now int64) MailboxNumbers {
	last := record.LastEndedGivenAt
	if record.GivenAgain != nil {
		last = max(last, record.GivenAgain.GivenAt)
	}
	for _, late := range record.Late {
		last = max(last, late.GivenAt)
	}
	came = came[:min(len(came), lateMax-min(len(record.Late), lateMax))]
	record.Late, record.MustAsk = slices.Clone(record.Late), slices.Clone(record.MustAsk)
	for _, at := range came {
		last = NextGivenAt(now, last)
		record.Late = append(record.Late, LateCopy{Position: at, GivenAt: last})
		record.MustAsk = slices.DeleteFunc(record.MustAsk, func(question CopyQuestion) bool { return question.Seq == at.Seq })
	}
	return record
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
	out := record
	out.MaybeUpTo = MailboxSeq{MailboxID: f.MailboxID, Seq: f.Newest}
	out.Gaps = AddLoss(record.Gaps, f.Gap, f.JoinedID)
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
