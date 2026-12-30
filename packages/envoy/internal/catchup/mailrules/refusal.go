package mailrules

import "slices"

const reservationsMax = 256

// RefusalReservation keeps a notice's identity across every retry of its writes. Told says that both writes stand.
type RefusalReservation struct {
	Seq    uint64
	Notice string
	Told   bool
}

// RefusalFacts let the caller avoid a copy read until its number can count.
type RefusalFacts struct {
	MailboxID    string
	Session      string
	Read         bool
	Place        uint64
	Newest       uint64
	CopySession  string
	CopyState    string
	Visibility   string
	Reservations []RefusalReservation
}

// RefusalDecision distinguishes a needed read, a new reservation and a saved one.
type RefusalDecision struct {
	Status       string
	Notice       string
	Reservations []RefusalReservation
}

// JudgeRefusal reserves before either notice write; reserved does not mean those writes stood, and refused does.
func JudgeRefusal(f RefusalFacts, mailboxID string, seq uint64, random string) RefusalDecision {
	if mailboxID != f.MailboxID {
		return RefusalDecision{Status: "other_mailbox"}
	}
	if !f.Read || seq <= f.Place {
		return RefusalDecision{Status: "not_here"}
	}
	if seq > f.Newest {
		return RefusalDecision{Status: "later"}
	}
	for _, saved := range f.Reservations {
		if saved.Seq == seq {
			if saved.Told {
				return RefusalDecision{Status: "refused"}
			}
			return RefusalDecision{Status: "reserved", Notice: saved.Notice, Reservations: slices.Clone(f.Reservations)}
		}
	}
	if f.CopyState == "unread" {
		return RefusalDecision{Status: "read"}
	}
	if f.CopyState == "ended" {
		return RefusalDecision{Status: "not_here"}
	}
	if f.CopyState != "present" {
		return RefusalDecision{Status: "later"}
	}
	if f.CopySession != f.Session || f.Visibility == "deny" {
		return RefusalDecision{Status: "not_here"}
	}
	if f.Visibility != "allow" || len(f.Reservations) >= reservationsMax {
		return RefusalDecision{Status: "later"}
	}
	out := make([]RefusalReservation, len(f.Reservations)+1)
	copy(out, f.Reservations)
	out[len(f.Reservations)] = RefusalReservation{Seq: seq, Notice: random}
	return RefusalDecision{Status: "reserve", Notice: random, Reservations: out}
}
