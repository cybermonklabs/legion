package mailrules

// HandoverNode is the current entry of one session, not a name kept in another record.
type HandoverNode struct {
	Session   string
	Name      uint64
	To        string
	Known     bool
	OnNewPath bool
}

// ChainEnd distinguishes an unread chain from one that leads nowhere.
// End is empty when the starting session has no handover to another session.
type ChainEnd struct {
	Known  bool
	End    string
	Places []uint64
}

// FollowHandovers requires rising handover names and an eligible entry at every link.
func FollowHandovers(start string, nodes []HandoverNode) ChainEnd {
	out := ChainEnd{Known: true}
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
		if !node.OnNewPath || (node.To != "" && node.Name <= previous) {
			return out
		}
		out.Places = append(out.Places, node.Name)
		if node.To == "" {
			if node.Session != start {
				out.End = node.Session
			}
			return out
		}
		previous = node.Name
		current = node.To
	}
	return out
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
