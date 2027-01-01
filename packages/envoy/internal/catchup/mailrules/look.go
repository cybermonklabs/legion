package mailrules

import (
	"cmp"
	"slices"
)

// LookAlsoMax bounds the sessions that stand in a look behind the first one.
const LookAlsoMax = 16

const (
	lookAgainMS  = 21600000
	lookWakingMS = 300000
)

// PresenceFacts is what is known of where a session is. Live goes by its last heartbeat, as session.Live does.
// Unread says that the presence or the service's own record can't be read, or that this record can't tell an absence.
type PresenceFacts struct {
	Live   bool
	Unread bool
}

// Whereabouts is there, gone or unread.
// Gone needs every fact, since a session that is taken for gone loses its mail to another one.
func Whereabouts(f PresenceFacts) string {
	switch {
	case f.Live:
		return "there"
	case f.Unread:
		return "unread"
	}
	return "gone"
}

// Look is an open request for the mail of one replaced session: a list of those that have asked, the first one in For.
// Since is when the first of them asked.
// With Former the last one in the list is the session that had the mail before the replaced one signed in again.
// Over names the handover that this sign-in covers.
type Look struct {
	For    string
	Since  int64
	Former bool
	Also   []string
	Over   uint64
}

// Sessions lists those that stand in the look, in the order in which they get the mail.
func (l Look) Sessions() []string {
	return append([]string{l.For}, l.Also...)
}

// LookAsk is the look with one more asker. Status is empty where JudgeReplacement's own answer holds for the asker.
type LookAsk struct {
	Look   Look
	Write  bool
	Status string
}

// AskLook puts session at the end of those that have asked, and before a former reader.
// While another one that has asked stands there, the answer is later: only the duty decides between two, and the asker writes no handover.
// Beyond LookAlsoMax the asker is not noted, and unknown makes its host tell the agent that mail can be missing.
func AskLook(held *Look, session string, now int64) LookAsk {
	if held == nil {
		return LookAsk{Look: Look{For: session, Since: now}, Write: true}
	}
	asked, former := held.Sessions(), ""
	if held.Former {
		asked, former = asked[:len(asked)-1], asked[len(asked)-1]
	}
	out := LookAsk{Look: *held}
	if former == session || slices.ContainsFunc(asked, func(each string) bool { return each != session }) {
		out.Status = "later"
	}
	if former == session || slices.Contains(asked, session) {
		return out
	}
	if len(held.Also) >= LookAlsoMax {
		out.Status = "unknown"
		return out
	}
	asked = append(asked, session)
	if held.Former {
		asked = append(asked, former)
	}
	out.Look.For, out.Look.Also, out.Write = asked[0], asked[1:], true
	return out
}

// WakingLook is the look that a sign-in over a handover writes for the former reader before its own list.
// Those that stand in the look already keep their places before it. Where they fill the look, the former reader is left out, since each of them was told later.
// Over is the number of the handover's first writing, which a renewal of the handover keeps.
func WakingLook(held *Look, former string, over ListEntry, now int64) Look {
	next := Look{Since: now, Over: firstNumber(over)}
	var all []string
	if held != nil {
		all = slices.DeleteFunc(held.Sessions(), func(session string) bool { return session == former })
	}
	if len(all) != 0 {
		next.Since = held.Since
	}
	if len(all) <= LookAlsoMax {
		all, next.Former = append(all, former), true
	}
	next.For, next.Also = all[0], all[1:]
	return next
}

// LookAsker is one session of a look. Its reader is the session at the end of its Way, or itself if nobody has replaced it.
// Where is the reader's Whereabouts. Kept says that the record of the asker or of its reader stands, or can't be read.
// Its Way is unknown also where the reader could not be read.
// Other says that nothing proves the replaced session and the reader to belong to the same person.
type LookAsker struct {
	Session string
	Way     ChainEnd
	Where   string
	Kept    bool
	Other   bool
}

func (a LookAsker) reader() string {
	if !a.Way.Known || a.Way.Nowhere {
		return ""
	}
	return cmp.Or(a.Way.End, a.Session)
}

// LookFacts describes the replaced session and the askers of its look, in the order of Look.Sessions.
// Move is open, closed, missing or unread. Last is nil where LastRead shows that the session has no entry any more.
// Where is the session's Whereabouts. GoneSince is its last heartbeat or its own goodbye, and 0 where the store has forgotten it.
type LookFacts struct {
	Now       int64
	WrittenAt int64
	Look      Look
	Askers    []LookAsker
	Move      string
	OldPath   bool
	LastRead  bool
	Last      *ListEntry
	Way       ChainEnd
	Where     string
	GoneSince int64
}

// WayGap is a gap for the record of Session: the mail of the replaced session went_to another one, or went_back to the old path.
// A lost gap is of Session's own mailbox. It alone has a Since, since the others begin with the replaced session's own entry.
type WayGap struct {
	Session string
	Kind    string
	To      string
	Since   int64
}

// LookDecision is wait, hand_over or end. Again writes a waiting look once more, so that it does not end by its age.
// Reader gets the handover, or has the mail where the look ends.
// Where a Reader has the mail, its replaced and then its unfinished take the names, then come the gaps, and then the look goes.
// Closed names of the Reader keep the look, since the Reader was replaced itself.
// With Back the replaced session is on the old path, and nobody's name for it is judged again.
type LookDecision struct {
	Do     string
	Again  bool
	Reader string
	Back   bool
	Gaps   []WayGap
}

// JudgeLook goes through its cases in their order, and the first that holds decides. An unread fact never ends a look and gives nobody the mail.
// While the handover in Over is still the last entry, the sign-in over it has not finished, so the look stays for five minutes.
// Then the first asker whose reader is there gets the mail. A former reader's turn comes only once the session has been gone for five minutes.
// A look does not end while the way of an asker is unread, since nobody knows then in whose record its gap belongs.
// Where the session is not proven to belong to the reader's person, the gap says that mail was lost and not where it went.
func JudgeLook(f LookFacts) LookDecision {
	wait := LookDecision{Do: "wait", Again: f.Now-f.WrittenAt >= lookAgainMS && slices.ContainsFunc(f.Askers, func(each LookAsker) bool { return each.Kept })}
	end := func(gap WayGap) LookDecision {
		if slices.ContainsFunc(f.Askers, func(each LookAsker) bool { return !each.Way.Known }) {
			return wait
		}
		return LookDecision{Do: "end", Reader: gap.To, Back: gap.Kind == "went_back", Gaps: lookGaps(f.Askers, gap, f.Look.Since)}
	}
	if f.Move != "closed" && f.Move != "missing" || !f.LastRead || !f.Way.Known {
		return wait
	}
	if f.OldPath || f.Last != nil && f.Last.Kind == "move_end" {
		return end(WayGap{Kind: "went_back"})
	}
	goneForLong := f.Where == "gone" && f.Now-f.GoneSince >= lookWakingMS
	if f.Last != nil && f.Last.Kind == "handover" && firstNumber(*f.Last) == f.Look.Over && !goneForLong {
		return wait
	}
	if f.Way.End != "" {
		return end(WayGap{Kind: "went_to", To: f.Way.End})
	}
	if f.Where != "gone" {
		return wait
	}
	if f.Last == nil {
		return end(WayGap{Kind: "lost", Since: f.Look.Since})
	}
	for i, each := range f.Askers {
		if f.Look.Former && i == len(f.Askers)-1 && !goneForLong {
			break
		}
		if reader := each.reader(); reader != "" && each.Where == "there" {
			return LookDecision{Do: "hand_over", Reader: reader}
		}
	}
	return wait
}

func lookGaps(askers []LookAsker, way WayGap, since int64) (gaps []WayGap) {
	for _, each := range askers {
		gap := way
		if each.Other {
			gap = WayGap{Kind: "lost", Since: since}
		}
		gap.Session = cmp.Or(each.reader(), each.Session)
		if gap.Session != way.To && !slices.Contains(gaps, gap) {
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

// WayGapNoted finds an open gap that says what a lost or went_to gap would say, so that a repeat adds none. The gap is of the mail of the session replaced.
// WentBackNoted does it for went_back.
func WayGapNoted(open []Gap, gap WayGap, replaced string) bool {
	return slices.ContainsFunc(open, func(held Gap) bool {
		if held.Kind != gap.Kind {
			return false
		}
		if gap.Kind == "lost" {
			return held.Session == gap.Session && held.Since <= gap.Since
		}
		return held.Session == replaced && held.To == gap.To
	})
}
