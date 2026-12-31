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
	Mark           string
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
	if f.Live || f.PresenceUnread || f.Mark == "standing" || f.Mark == "unknown" {
		return ReplacementDecision{Status: "later"}
	}
	return ReplacementDecision{Status: "write"}
}

// MailboxFinishFacts supplies facts read in slice-place, behind-mark, then row order.
// Change is the present stay; BehindChange is the mark's unfiltered change, or nil when absent.
// BehindKnown distinguishes an absent mark from an unread one; no mark position is needed.
// GapsOpen, LateOpen, ReplayOpen and MustAskOpen name the mailbox's unconfirmed obligations.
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
	MustAskOpen  bool
}

// MailboxFinished excludes names whose chain leads elsewhere and reopens every mailbox after loss.
func MailboxFinished(f MailboxFinishFacts) bool {
	if !f.LeadsHere {
		return true
	}
	if !f.BehindKnown || (f.BehindChange != nil && *f.BehindChange == f.Change) {
		return false
	}
	if f.StoreChanged || f.Place < f.Newest {
		return false
	}
	if f.GapsOpen || f.LateOpen || f.ReplayOpen || f.MustAskOpen {
		return false
	}
	for _, place := range f.Required {
		if f.FanoutPassed < place {
			return false
		}
	}
	return true
}

// HandledElsewhere never attributes a daemon instruction to another host.
func HandledElsewhere(seq, othersPlace, othersUnseen, uncertainThrough uint64, own, wokeOverHandover, daemon bool) string {
	if daemon {
		return ""
	}
	if !own || wokeOverHandover {
		if seq <= uncertainThrough || (own && seq <= othersUnseen) {
			return "maybe"
		}
		if own && seq <= othersPlace {
			return "yes"
		}
	}
	return "no"
}
