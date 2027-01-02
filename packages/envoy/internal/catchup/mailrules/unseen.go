package mailrules

import "slices"

const withheldRangesMax = 32

// UnseenCopy is the newest copy that a place has passed and its reader could not see. By is the reader of a replaced
// session's mailbox, and empty where the session itself passed the copy. Told says that a later reader has got a gap for it.
type UnseenCopy struct {
	Seq  uint64
	By   string
	Told bool
}

// NoteWithheld adds the copies that the reader's rights hide from it on one page to Withheld. hidden and seen rise. The
// hidden ones without a seen one between them are one range. The word that a project is gone counts as seen by each
// reader: it tells of the rights of the session whose mailbox holds it, and any other gets a gap for it. A copy that the
// session's own place has passed is left out. Of more than 32 ranges the lowest are joined, so a place in there counts as
// one that has passed a hidden copy. write is false where the ranges stand already.
func NoteWithheld(record MailboxNumbers, hidden, seen []uint64) (out MailboxNumbers, write bool) {
	var ranges []NumberRange
	group := 0
	for _, number := range hidden {
		if number <= record.Place.Seq {
			continue
		}
		below, _ := slices.BinarySearch(seen, number)
		if len(ranges) != 0 && below == group {
			ranges[len(ranges)-1].To = number
			continue
		}
		ranges, group = append(ranges, NumberRange{number, number}), below
	}
	ranges = joinLowestRanges(joinTouchingRanges(append(ranges, record.Withheld...)), withheldRangesMax)
	if slices.Equal(ranges, record.Withheld) {
		return record, false
	}
	record.Withheld = ranges
	return record, true
}

// MovePlace moves the place that counts for the reader, and never back: Place where by is empty, and OthersPlace where
// by is a session that reads this one's mailbox. It drops each refused number that the place has passed, and each question
// but those for a number of NotedLost: a session was told that this copy is missing, and a server can still bring it. The
// highest hidden number between the place at which this reader's page begins and the new one becomes
// PassedUnseen or OthersPassedUnseen, and inside a range that is the new place itself. Without one the older number stays.
//
// Only the session's own place takes numbers out of Withheld, and OthersPassedUnseen once it has passed that. A receipt
// of its own for an older page can still come after those of others, and only Withheld knows then what that page hid.
// FormerHandled goes too once the session's own place has reached it in the log.
func MovePlace(record MailboxNumbers, place Position, by string) MailboxNumbers {
	begins := record.PlaceFor(by != "").Seq
	moved, unseen := &record.Place, &record.PassedUnseen
	if by != "" {
		moved, unseen = &record.OthersPlace, &record.OthersPassedUnseen
	}
	if place.Seq <= moved.Seq {
		return record
	}
	var above []NumberRange
	for _, hidden := range record.Withheld {
		if last := min(hidden.To, place.Seq); last > begins && last >= hidden.From {
			*unseen = &UnseenCopy{Seq: last, By: by}
		}
		if hidden.To > place.Seq {
			above = append(above, NumberRange{max(hidden.From, place.Seq+1), hidden.To})
		}
	}
	if by == "" {
		record.Withheld = above
		if others := record.OthersPassedUnseen; others != nil && others.Seq <= place.Seq {
			record.OthersPassedUnseen = nil
		}
		if record.FormerHandled.NotAbove(LogPosition{LogID: place.LogID, LogSeq: place.LogSeq}) {
			record.FormerHandled = LogPosition{}
		}
	}
	*moved = place
	record.Refused = slices.DeleteFunc(slices.Clone(record.Refused), func(refused RefusalReservation) bool { return refused.Seq <= place.Seq })
	record.MustAsk = slices.DeleteFunc(slices.Clone(record.MustAsk), func(asked CopyQuestion) bool { return asked.Seq <= place.Seq && !record.Noted(asked.Seq) })
	return record
}

// UnseenLosses are the copies in session's mailbox of which reader has to hear that they may be missing: each that a
// place has passed unseen, unless a reader has been told of it or this one passed it itself. Whether reader may see the
// copy does not count. The session itself hears of none.
func UnseenLosses(record MailboxNumbers, session, reader string) (numbers []uint64) {
	if reader == session {
		return nil
	}
	for _, at := range []*UnseenCopy{record.OthersPassedUnseen, record.PassedUnseen} {
		if at != nil && !at.Told && at.By != reader {
			numbers = append(numbers, at.Seq)
		}
	}
	return numbers
}

func (at *UnseenCopy) toldBy(losses []MailboxLoss) *UnseenCopy {
	if at == nil || !slices.ContainsFunc(losses, func(loss MailboxLoss) bool { return loss.Unseen && loss.LostThrough == at.Seq }) {
		return at
	}
	out := *at
	out.Told = true
	return &out
}
