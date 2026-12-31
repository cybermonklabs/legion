package mailrules

import "slices"

const reservationsMax = 256

// RoomForRefusal reports whether the record can reserve one more number.
func RoomForRefusal(saved []RefusalReservation) bool { return len(saved) < reservationsMax }

// TellRefusal is saved once both writes for seq stand.
func TellRefusal(saved []RefusalReservation, seq uint64) []RefusalReservation {
	told := slices.Clone(saved)
	for i := range told {
		told[i].Told = told[i].Told || told[i].Seq == seq
	}
	return told
}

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
// A saved number is judged by its copy as a new one is, once that copy is read.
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
	at := slices.IndexFunc(f.Reservations, func(saved RefusalReservation) bool { return saved.Seq == seq })
	if at >= 0 && f.Reservations[at].Told {
		return RefusalDecision{Status: "refused"}
	}
	if f.CopyState == "unread" && at < 0 {
		return RefusalDecision{Status: "read"}
	}
	if f.CopyState == "unread" {
		return RefusalDecision{Status: "reserved", Notice: f.Reservations[at].Notice, Reservations: slices.Clone(f.Reservations)}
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
	if f.Visibility != "allow" || at < 0 && !RoomForRefusal(f.Reservations) {
		return RefusalDecision{Status: "later"}
	}
	if at >= 0 {
		return RefusalDecision{Status: "reserved", Notice: f.Reservations[at].Notice, Reservations: slices.Clone(f.Reservations)}
	}
	out := make([]RefusalReservation, len(f.Reservations)+1)
	copy(out, f.Reservations)
	out[len(f.Reservations)] = RefusalReservation{Seq: seq, Notice: random}
	return RefusalDecision{Status: "reserve", Notice: random, Reservations: out}
}
