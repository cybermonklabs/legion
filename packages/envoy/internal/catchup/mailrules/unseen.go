package mailrules

import "slices"

// NoteWithheld keeps at as the newest copy that the reader's rights held back. write is false if a higher one stands, or
// if the session's own place has passed it.
func NoteWithheld(record MailboxNumbers, at Position) (out MailboxNumbers, write bool) {
	if at.Seq <= record.Place.Seq || record.WithheldNewest != nil && at.Seq <= record.WithheldNewest.Seq {
		return record, false
	}
	record.WithheldNewest = &at
	return record, true
}

// MovePlace moves the place that counts for the reader, OthersPlace where others is true, and never back. It drops each
// refused number that the place has passed, and moves WithheldNewest to PassedUnseen or OthersPassedUnseen once the place
// has passed it. A withheld copy that this place had passed before stays: the session itself has still to pass it.
func MovePlace(record MailboxNumbers, place Position, others bool) MailboxNumbers {
	moved, unseen := &record.Place, &record.PassedUnseen
	if others {
		moved, unseen = &record.OthersPlace, &record.OthersPassedUnseen
	}
	if place.Seq <= moved.Seq {
		return record
	}
	if at := record.WithheldNewest; at != nil && at.Seq > moved.Seq && at.Seq <= place.Seq {
		*unseen, record.WithheldNewest = at, nil
	}
	*moved = place
	record.Refused = slices.DeleteFunc(slices.Clone(record.Refused), func(refused RefusalReservation) bool { return refused.Seq <= place.Seq })
	return record
}

// UnseenFacts is what a reader of a session's mailbox knows of the copies that nobody has seen there.
type UnseenFacts struct {
	Record MailboxNumbers
	// Own is true where the session itself reads its mailbox.
	Own bool
	// SeesOthers is allow, deny or empty for the copy at OthersPassedUnseen.
	SeesOthers string
}

// UnseenLosses are the losses of which this reader has to be told, the lower one first. known is false while SeesOthers
// has to be found out. It names them again for each reading, and only their ranges in NotedLost say that one has been told.
func UnseenLosses(f UnseenFacts) (losses []uint64, known bool) {
	if f.Own {
		return nil, true
	}
	if at := f.Record.OthersPassedUnseen; at != nil {
		switch f.SeesOthers {
		case "allow":
			losses = append(losses, at.Seq)
		case "deny":
		default:
			return nil, false
		}
	}
	if at := f.Record.PassedUnseen; at != nil && at.Seq > f.Record.OthersPlace.Seq {
		losses = append(losses, at.Seq)
	}
	return losses, true
}
