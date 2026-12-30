package mailrules

import "slices"

// Position counts mailbox numbers independently of the log that supplied them.
type Position struct {
	Seq    uint64
	LogID  string
	LogSeq uint64
}

// Handled identifies the highest message that the host itself handled.
type Handled struct {
	LogID     string
	LogSeq    uint64
	MessageID string
}

// MailboxPlace binds a position to the mailbox's session.
type MailboxPlace struct {
	Session  string
	Position Position
}

// ReceiptMailbox separates a replaced session's own and others' progress. A receipt leaves
// NotedLost as it is, since a copy beside the chain can name a number that the place has passed.
type ReceiptMailbox struct {
	Session     string
	Place       Position
	OthersPlace Position
	Newest      uint64
	Read        bool
	Replaced    bool
	NotedLost   []NumberRange
}

// ReceiptFacts are the leader facts on which a conditional receipt write rests.
type ReceiptFacts struct {
	MailboxID  string
	LogID      string
	ContextID  string
	Mailboxes  []ReceiptMailbox
	Handled    *Handled
	Gaps       []Gap
	GivenAgain *ReplayStretch
	Late       []ReplayReceipt
}

// Receipt contains the host's saved progress under its request's rights.
type Receipt struct {
	MailboxID  string
	ContextID  string
	Places     []MailboxPlace
	Handled    *Handled
	Gaps       []GapReceipt
	GivenAgain []ReplayReceipt
}

// ReceiptDecision supplies a whole conditional update or a refusal, never part of one.
type ReceiptDecision struct {
	Status     string
	Mailboxes  []ReceiptMailbox
	Places     []MailboxPlace
	Handled    *Handled
	Gaps       []Gap
	GivenAgain *ReplayStretch
	Late       []ReplayReceipt
}

// AdvanceHandled orders log numbers only within their identity and favors the present log.
func AdvanceHandled(old, next *Handled, logID string) *Handled {
	chosen := old
	if next != nil && (old == nil || (next.LogID == old.LogID && next.LogSeq > old.LogSeq) || (next.LogID == logID && old.LogID != logID)) {
		chosen = next
	}
	if chosen == nil {
		return nil
	}
	out := *chosen
	return &out
}

// ApplyReceipt preserves stale-rights confirmations without advancing their places.
func ApplyReceipt(f ReceiptFacts, r Receipt) ReceiptDecision {
	if r.MailboxID != f.MailboxID {
		return ReceiptDecision{Status: "other_mailbox"}
	}
	if r.ContextID == f.ContextID {
		for _, ask := range r.Places {
			for _, mailbox := range f.Mailboxes {
				if mailbox.Read && mailbox.Session == ask.Session && ask.Position.Seq > mailbox.Newest {
					return ReceiptDecision{Status: "unavailable"}
				}
			}
		}
	}
	out := ReceiptDecision{Status: "stored", Mailboxes: slices.Clone(f.Mailboxes), Handled: AdvanceHandled(f.Handled, r.Handled, f.LogID), Gaps: ConfirmGaps(f.Gaps, r.Gaps)}
	for i := range out.Mailboxes {
		mailbox := &out.Mailboxes[i]
		if !mailbox.Read {
			continue
		}
		place := &mailbox.Place
		if mailbox.Replaced {
			place = &mailbox.OthersPlace
			if mailbox.Place.Seq > place.Seq {
				*place = mailbox.Place
			}
		}
		if r.ContextID == f.ContextID {
			for _, ask := range r.Places {
				if ask.Session == mailbox.Session && ask.Position.Seq > place.Seq {
					*place = ask.Position
				}
			}
		}
		out.Places = append(out.Places, MailboxPlace{mailbox.Session, *place})
	}
	out.GivenAgain = AdvanceReplay(f.GivenAgain, r.GivenAgain)
	for _, late := range f.Late {
		if !slices.Contains(r.GivenAgain, late) {
			out.Late = append(out.Late, late)
		}
	}
	return out
}
