package mailrules

import (
	"cmp"
	"slices"
)

// HandoverNode is the current entry of one session, not a name kept in another record.
// Number and FirstNumber are those of its ListEntry: its own number in the log, and that of its first writing, which is 0 where the entry carries none.
type HandoverNode struct {
	Session     string
	Number      uint64
	FirstNumber uint64
	To          string
	Known       bool
	OnNewPath   bool
}

// ChainEnd distinguishes an unread chain from one that leads nowhere, and that one from a session that nobody has replaced.
// End is empty in all three. Nowhere says that the mail of the starting session reaches nobody, also because it is on the old path itself.
// Places holds each entry's own number, since mail goes into the replaced mailbox until fan-out has passed the entry where it stands now.
type ChainEnd struct {
	Known   bool
	End     string
	Nowhere bool
	Places  []uint64
}

// FollowHandovers requires rising first numbers of the handovers and an eligible entry at every link.
func FollowHandovers(start string, nodes []HandoverNode) ChainEnd {
	out := ChainEnd{Known: true, Nowhere: true}
	current := start
	var previous uint64
	seen := make(map[string]bool, len(nodes))
	for visited := 0; visited <= len(nodes); visited++ {
		if seen[current] {
			return out
		}
		seen[current] = true
		var node *HandoverNode
		for i := range nodes {
			if nodes[i].Session == current {
				node = &nodes[i]
				break
			}
		}
		if node == nil || !node.Known {
			return ChainEnd{}
		}
		first := cmp.Or(node.FirstNumber, node.Number)
		if !node.OnNewPath || (node.To != "" && first <= previous) {
			return out
		}
		out.Places = append(out.Places, node.Number)
		if node.To == "" {
			out.Nowhere = false
			if node.Session != start {
				out.End = node.Session
			}
			return out
		}
		previous = first
		current = node.To
	}
	return out
}

// LeadsElsewhere reports whether a list that is being written leads mail another way than the finished one.
func LeadsElsewhere(finished, writing HandoverNode) bool {
	return finished.To != writing.To || finished.OnNewPath != writing.OnNewPath
}

// BrokenWay gives the session to which start would lead if an older handover on the way did not break it.
// It is empty where the way is whole, where it breaks for another reason, and where an entry on it is not known.
func BrokenWay(start string, nodes []HandoverNode) (end string) {
	if way := FollowHandovers(start, nodes); !way.Known || way.End != "" {
		return ""
	}
	end = start
	for range nodes {
		i := slices.IndexFunc(nodes, func(node HandoverNode) bool { return node.Session == end })
		if i < 0 || !nodes[i].Known || !nodes[i].OnNewPath {
			return ""
		}
		if nodes[i].To == "" {
			if end == start {
				return ""
			}
			return end
		}
		end = nodes[i].To
	}
	return ""
}

// ReplacementFacts permits no existence information before principal proof.
type ReplacementFacts struct {
	Proof          string
	Move           string
	Asker          string
	Live           bool
	PresenceUnread bool
	Chain          ChainEnd
	HandoverStored bool
}

// ReplacementDecision separates writing a handover from answering that it stands.
type ReplacementDecision struct {
	Status string
	By     string
}

// JudgeReplacement gives unknown before any state that could reveal another principal.
func JudgeReplacement(f ReplacementFacts) ReplacementDecision {
	if f.Proof == "unread" {
		return ReplacementDecision{Status: "try_again"}
	}
	if f.Proof != "same" && !(f.HandoverStored && f.Chain.Known && f.Chain.End == f.Asker) {
		return ReplacementDecision{Status: "unknown"}
	}
	if f.Move != "new" && f.Move != "unread" {
		return ReplacementDecision{Status: "unknown"}
	}
	if !f.Chain.Known || f.Move == "unread" {
		return ReplacementDecision{Status: "try_again"}
	}
	if f.Chain.End != "" && f.Chain.End != f.Asker {
		return ReplacementDecision{Status: "held", By: f.Chain.End}
	}
	if f.HandoverStored && f.Chain.End == f.Asker {
		return ReplacementDecision{Status: "taken"}
	}
	if f.Live || f.PresenceUnread {
		return ReplacementDecision{Status: "later"}
	}
	return ReplacementDecision{Status: "write"}
}

// MailboxFinishFacts supplies facts read in slice-place, behind-mark, then row order.
// Change is the present stay; BehindChange is the mark's unfiltered change, or nil when absent.
// BehindKnown distinguishes an absent mark from an unread one; no mark position is needed.
// Place is the higher of the mailbox's two places.
// GapsOpen, LateOpen and ReplayOpen name the mailbox's unconfirmed obligations, and UnseenOpen that UnseenLosses names one.
// MoveOpen says that no page has judged yet what a move of the session lost on the old side.
type MailboxFinishFacts struct {
	LeadsHere    bool
	FanoutPassed uint64
	Required     []uint64
	Place        uint64
	Newest       uint64
	StoreChanged bool
	Change       uint64
	BehindKnown  bool
	BehindChange *uint64
	GapsOpen     bool
	LateOpen     bool
	ReplayOpen   bool
	UnseenOpen   bool
	MoveOpen     bool
	Now          int64
	MustAsk      []CopyQuestion
}

// MailboxFinished excludes names whose chain leads elsewhere and reopens every mailbox after loss.
// A question holds its mailbox for 72 hours, whatever the place: until then a server that comes back can have the copy.
func MailboxFinished(f MailboxFinishFacts) bool {
	if !f.LeadsHere {
		return true
	}
	if f.MoveOpen {
		return false
	}
	if !f.BehindKnown || (f.BehindChange != nil && *f.BehindChange == f.Change) {
		return false
	}
	if f.StoreChanged || f.Place < f.Newest {
		return false
	}
	if f.GapsOpen || f.LateOpen || f.ReplayOpen || f.UnseenOpen {
		return false
	}
	if slices.ContainsFunc(f.MustAsk, func(asked CopyQuestion) bool { return !asked.endedBy(f.Now) }) {
		return false
	}
	for _, place := range f.Required {
		if f.FanoutPassed < place {
			return false
		}
	}
	return true
}

// HandledElsewhere says whether another session can have handled copied, a copy of record's mailbox. It never attributes
// a daemon instruction to another host. Whoever has passed a number of NotedLost may never have got its copy. byTopic
// says that the copy came by an open topic (CameByTopic) and does not mention the session: up to FormerHandled, the
// former reader can have handled such an event in another mailbox. It is called only for an own copy up to there.
//
// After a loss of the mailboxes fan-out makes the lost copies again. The cut of a place leaves its number of the log, so
// a copy above a place and not above its number of the log can have been handled before the loss. This counts only where
// MaybeUpTo names the record's mailbox, as it does from the write of the cut on: without a loss such a copy is one that
// fan-out wrote late, and nobody has handled it. Each place counts alone: a copy between the two that is read a second
// time is no such copy. For the session itself its own place tells nothing, since that is not what another one has
// handled.
func HandledElsewhere(record MailboxNumbers, copied Position, own, daemon bool, byTopic func() bool) string {
	seq, others := copied.Seq, record.OthersPlace.Seq
	if daemon {
		return ""
	}
	if own && seq > others && (LogPosition{copied.LogID, copied.LogSeq}).NotAbove(record.FormerHandled) && byTopic() {
		return "maybe"
	}
	if own && others == 0 {
		return "no"
	}
	maybe, unseen := record.MaybeUpTo, record.OthersPassedUnseen
	again := madeAgain(copied, record.OthersPlace) || !own && madeAgain(copied, record.Place)
	if maybe.MailboxID == record.MailboxID && (seq <= maybe.Seq || again) || own && (unseen != nil && seq <= unseen.Seq || seq <= others && record.Noted(seq)) {
		return "maybe"
	}
	if own && seq <= others {
		return "yes"
	}
	return "no"
}

func madeAgain(copied, place Position) bool {
	return copied.LogSeq != 0 && copied.Seq > place.Seq && (LogPosition{copied.LogID, copied.LogSeq}).NotAbove(LogPosition{place.LogID, place.LogSeq})
}

// NoteFormerHandled notes in the record of a session that wakes how far its former reader has come in the log: handled is
// the highest number that this reader has handled, or has confirmed in its own mailbox. An event of a topic has the same
// number in the mailbox of each session that gets it. So the reader may have handled the woken session's copy of one up to
// there, but it can also have such an event open, or never have got it. A number that the session's own place has reached
// is not noted, and a lower one does not replace a higher one of the same log.
func NoteFormerHandled(record MailboxNumbers, handled LogPosition) MailboxNumbers {
	own := LogPosition{LogID: record.Place.LogID, LogSeq: record.Place.LogSeq}
	if handled.LogSeq != 0 && !handled.NotAbove(own) && !handled.NotAbove(record.FormerHandled) {
		record.FormerHandled = handled
	}
	return record
}
