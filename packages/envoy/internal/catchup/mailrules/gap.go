// Package mailrules decides session-mail changes from facts supplied by its caller.
package mailrules

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	notedRangesMax = 256
	mailKeptMS     = 259200000
)

// Gap describes a loss under a caller-supplied fresh 32-digit lowercase hexadecimal ID.
// Reason is the word of the newest gap entry that the gap covers, and empty where none gave one.
type Gap struct {
	ID        string
	Kind      string
	Session   string
	MailboxID string
	LastLost  uint64
	Since     int64
	To        string
	OpenStart bool
	Reason    string
}

// GapReceipt names a saved gap; Session is a routing hint, not a matching condition.
type GapReceipt struct {
	Session string
	ID      string
}

// LossFacts distinguishes unread loss from absence that owes no mail.
type LossFacts struct {
	Place           uint64
	LostThrough     uint64
	StoreChanged    bool
	Damaged         bool
	ServerWaitEnded bool
	FanoutEnded     bool
	NoList          bool
	NewSession      bool
	FirstMove       bool
	MoveGap         bool
}

// GapOwed excludes a new session and an intact first move from absence alone.
func GapOwed(f LossFacts) bool {
	return f.StoreChanged || f.Damaged || f.ServerWaitEnded || f.FanoutEnded || f.LostThrough > f.Place || f.MoveGap || (f.NoList && !f.NewSession && !f.FirstMove)
}

// GapCauseFacts supplies the exact loss interval and the durable evidence for it.
// PageStart is the number at which the page begins. The place can have passed a number at or
// below it without a word, so only a noted range proves that such a loss was told.
type GapCauseFacts struct {
	WritingWhy      string
	WritingNoted    bool
	MailboxID       string
	RecordMailboxID string
	Previous        uint64
	LostThrough     uint64
	Fanout          *Position
	Place           uint64
	PageStart       uint64
	NotedLost       []NumberRange
}

// GapAlreadyNoted requires every lost number to be covered by a noted range, or to lie above
// PageStart where Place has passed it.
func GapAlreadyNoted(f GapCauseFacts) bool {
	if f.WritingWhy == "lost" && f.WritingNoted {
		return true
	}
	if f.MailboxID == "" || f.MailboxID != f.RecordMailboxID {
		return false
	}
	loss := mailboxLossRange(max(f.Place, f.PageStart), f.Previous, f.LostThrough, f.Fanout)
	if loss.To == 0 {
		return false
	}
	if loss.To > f.PageStart && loss.To <= f.Place {
		return true
	}
	through := loss.From - 1
	for through < loss.To {
		next := through
		for _, noted := range f.NotedLost {
			if noted.From <= through+1 && noted.To > next {
				next = noted.To
			}
		}
		if next == through {
			return false
		}
		through = next
	}
	return true
}

// GapDecision withholds the record write if no loss pair can make room.
// GapsFull asks the caller to log an error and to try again later.
type GapDecision struct {
	Gaps     []Gap
	Write    bool
	GapsFull bool
}

// AddListBaseGap joins a lost list with the newest open loss of the same mailbox.
// joinedID must be fresh even when the joined gap's other fields do not change.
func AddListBaseGap(open []Gap, next Gap, joinedID string) []Gap {
	for i := len(open) - 1; i >= 0; i-- {
		if open[i].Kind != "lost" || open[i].Session != next.Session || open[i].MailboxID != next.MailboxID {
			continue
		}
		out := make([]Gap, 0, len(open))
		out = append(out, open[:i]...)
		out = append(out, open[i+1:]...)
		out = append(out, joinLostGaps(open[i], next, joinedID))
		return out
	}
	return AddLoss(open, next, joinedID)
}

// AddLoss is AddGap for a loss that has to stand in the record. Where AddGap finds no room, next goes in as one more,
// which each later loss of its mailbox joins.
func AddLoss(open []Gap, next Gap, joinedID string) []Gap {
	if added := AddGap(open, next, joinedID); added.Write {
		return added.Gaps
	}
	return append(slices.Clone(open), next)
}

// AddWentBack is AddGap for a session that is on the old path again, and it always has room. An open gap that says so of
// the same session is joined with next: it gets the earlier Since and joinedID. One with the same Since stays as it is,
// since a repeat says nothing new.
func AddWentBack(open []Gap, next Gap, joinedID string) []Gap {
	at := slices.IndexFunc(open, func(gap Gap) bool { return gap.Kind == next.Kind && gap.Session == next.Session })
	if at >= 0 && open[at].Since == next.Since {
		return open
	}
	if at >= 0 {
		next.ID, next.Since = joinedID, min(open[at].Since, next.Since)
		return append(slices.Delete(slices.Clone(open), at, at+1), next)
	}
	return AddLoss(open, next, joinedID)
}

// WentBackNoted says that an open gap tells already that session is on the old path again, so that a repeat adds none. A
// session that stands among the unfinished ones has come and gone once more since that gap.
func WentBackNoted(open []Gap, unfinished []string, session string) bool {
	return !slices.Contains(unfinished, session) && slices.ContainsFunc(open, func(gap Gap) bool { return gap.Kind == "went_back" && gap.Session == session })
}

// AddGap inserts next in noted order, using the fresh joinedID if overflow joins two losses.
func AddGap(open []Gap, next Gap, joinedID string) GapDecision {
	out := make([]Gap, len(open)+1)
	copy(out, open)
	out[len(open)] = next
	if len(out) <= native.SessionMailPageMaxGaps {
		return GapDecision{Gaps: out, Write: true}
	}
	for newer := len(out) - 1; newer > 0; newer-- {
		if out[newer].Kind != "lost" {
			continue
		}
		for older := newer - 1; older >= 0; older-- {
			if out[older].Kind != "lost" || out[older].Session != out[newer].Session || out[older].MailboxID != out[newer].MailboxID {
				continue
			}
			out[newer] = joinLostGaps(out[older], out[newer], joinedID)
			out = slices.Delete(out, older, older+1)
			return GapDecision{Gaps: out, Write: true}
		}
	}
	return GapDecision{GapsFull: true}
}

func joinLostGaps(older, newer Gap, id string) Gap {
	newer.ID = id
	newer.Since = min(older.Since, newer.Since)
	newer.LastLost = max(older.LastLost, newer.LastLost)
	newer.OpenStart = older.OpenStart || newer.OpenStart
	newer.Reason = cmp.Or(newer.Reason, older.Reason)
	return newer
}

// CombineGapDiscoveries combines one call's nonempty discoveries for one mailbox.
func CombineGapDiscoveries(discoveries []Gap, id string) Gap {
	out := discoveries[0]
	for _, next := range discoveries[1:] {
		out = joinLostGaps(out, next, id)
	}
	out.ID = id
	return out
}

// LostGapStart uses the stored time of the newest taken entry that a later copy names,
// including a fan-out gap, not simply the latest copy handed out.
// If the reader's Behind names no such entry above after, the caller supplies the stored
// time of after's predecessor when readable, otherwise nil. Nil opens the start at
// 72 hours before now; the caller performs any reads.
func LostGapStart(now int64, previousStoredAt *int64) (since int64, openStart bool) {
	if previousStoredAt != nil {
		return *previousStoredAt, false
	}
	return now - mailKeptMS, true
}

// FanoutGapStart preserves the supplied gap-entry time and opens the start for every
// reason except subagent_mail_before_list, including unknown reasons.
func FanoutGapStart(reason string, entrySince int64) (since int64, openStart bool) {
	return entrySince, reason != "subagent_mail_before_list"
}

// ConfirmGaps ends only the saved IDs, without interpreting their Session hints.
func ConfirmGaps(open []Gap, saved []GapReceipt) []Gap {
	out := make([]Gap, 0, len(open))
	for _, gap := range open {
		if !slices.ContainsFunc(saved, func(name GapReceipt) bool { return gap.ID == name.ID }) {
			out = append(out, gap)
		}
	}
	return out
}

// NoteOpenStart notes in CoveredUpTo how far the mailbox had come when gap was noted, if gap is a loss with an open
// start: newest is the mailbox's newest number. Each loss that fan-out had written into the mailbox by then is one that
// gap tells of already, so NoteMailboxLoss gives it no gap of its own.
func NoteOpenStart(record MailboxNumbers, gap Gap, newest uint64) MailboxNumbers {
	if gap.Kind == native.SessionMailGapKindLost && gap.OpenStart {
		record.CoveredUpTo = MailboxSeq{MailboxID: gap.MailboxID, Seq: newest}
	}
	return record
}

func (n MailboxNumbers) covers(entry uint64) bool {
	return n.CoveredUpTo.MailboxID == n.MailboxID && entry <= n.CoveredUpTo.Seq
}

// MailboxLoss keeps one discovery's gap and exact copy-number evidence together. Unseen marks a number of UnseenLosses:
// its copy is there, and only the mark at that number says whether a reader has been told, never NotedLost. A loss that
// names no copy has LostThrough 0, and leaves no range in NotedLost. LossEntry says that Fanout is an entry of fan-out
// about a loss, which CoveredUpTo can cover. Fan-out's word that a project is gone is none.
type MailboxLoss struct {
	Gap         Gap
	Previous    uint64
	LostThrough uint64
	Fanout      *Position
	LossEntry   bool
	Unseen      bool
}

// MailboxLossFacts groups one call's discoveries for one mailbox.
// First is the mailbox's first number, and 0 where it is unknown.
// Noted is the ID of the gap that this call has noted for the mailbox before, and empty without one.
// Replaced says that another session reads the mailbox, so that the higher of the two places counts.
type MailboxLossFacts struct {
	Losses   []MailboxLoss
	ID       string
	JoinedID string
	First    uint64
	Noted    string
	Replaced bool
}

// NoteMailboxLoss writes all newly discovered ranges with one gap, joined with the one that this call has noted
// before, and marks each unseen copy among them as told. A gap of an earlier call stays by itself, and has told
// each LossEntry up to CoveredUpTo. after is where the page begins, as NewStretch takes it; a loss at or below it
// is of that number alone. The same write drops each older range that the place has passed, if the mailbox begins
// above the place. It keeps one on which a loss of this call rests, since NewStretch needs it to pass that loss,
// and one with a number of MustAsk, since MovePlace needs it to keep that question. Of more than 256 ranges those
// that the place has passed go or are joined first, of them those without such a number before the others, and
// none is joined across the place.
func NoteMailboxLoss(record MailboxNumbers, after Position, f MailboxLossFacts) MailboxRecoveryDecision {
	place := record.PlaceFor(f.Replaced).Seq
	var discovery Gap
	found := false
	var noted, named []NumberRange
	for _, loss := range f.Losses {
		var lost NumberRange
		if !loss.Unseen {
			lost = mailboxLossRange(max(place, after.Seq), loss.Previous, loss.LostThrough, loss.Fanout)
			named = append(named, lost)
			cause := GapCauseFacts{MailboxID: loss.Gap.MailboxID, RecordMailboxID: record.MailboxID, Previous: loss.Previous, LostThrough: loss.LostThrough, Fanout: loss.Fanout, Place: place, PageStart: after.Seq, NotedLost: record.NotedLost}
			if GapAlreadyNoted(cause) {
				continue
			}
			if loss.LossEntry && record.covers(loss.Fanout.Seq) {
				noted = append(noted, lost)
				continue
			}
		}
		if !found {
			discovery = loss.Gap
			discovery.ID = f.ID
			found = true
		} else {
			discovery = joinLostGaps(discovery, loss.Gap, f.ID)
		}
		if lost.To != 0 {
			noted = append(noted, lost)
		}
	}
	if !found && len(noted) == 0 {
		return MailboxRecoveryDecision{Record: record}
	}
	open := record.Gaps
	if at := slices.IndexFunc(open, func(gap Gap) bool { return gap.ID == f.Noted }); at >= 0 {
		discovery = joinLostGaps(open[at], discovery, f.ID)
		open = slices.Delete(slices.Clone(open), at, at+1)
	}
	decision := GapDecision{Gaps: record.Gaps, Write: true}
	if found {
		decision = AddGap(open, discovery, f.JoinedID)
	}
	if !decision.Write {
		return MailboxRecoveryDecision{GapsFull: decision.GapsFull}
	}
	restsOn := func(each NumberRange) bool {
		return slices.ContainsFunc(named, func(lost NumberRange) bool { return lost.From <= each.To && each.From <= lost.To })
	}
	askedFor := func(each NumberRange) bool {
		return slices.ContainsFunc(record.MustAsk, func(asked CopyQuestion) bool { return each.From <= asked.Seq && asked.Seq <= each.To })
	}
	for _, older := range record.NotedLost {
		if older.To > place || f.First <= place || restsOn(older) || askedFor(older) {
			noted = append(noted, older)
		}
	}
	out := record
	out.Gaps, out.NotedLost = decision.Gaps, boundNotedRanges(joinTouchingRanges(noted), place, restsOn, askedFor)
	out.PassedUnseen, out.OthersPassedUnseen = record.PassedUnseen.toldBy(f.Losses), record.OthersPassedUnseen.toldBy(f.Losses)
	return MailboxRecoveryDecision{Record: out, Write: true}
}

func joinTouchingRanges(ranges []NumberRange) []NumberRange {
	slices.SortFunc(ranges, func(a, b NumberRange) int { return cmp.Compare(a.From, b.From) })
	n := 0
	for _, next := range ranges {
		if n != 0 && (next.From <= ranges[n-1].To || next.From-1 == ranges[n-1].To) {
			ranges[n-1].To = max(ranges[n-1].To, next.To)
		} else {
			ranges[n] = next
			n++
		}
	}
	return ranges[:n]
}

func mailboxLossRange(start, previous, last uint64, fanout *Position) NumberRange {
	if fanout != nil {
		return NumberRange{fanout.Seq, fanout.Seq}
	}
	if max(start, previous) >= last {
		return NumberRange{last, last}
	}
	return NumberRange{max(start, previous) + 1, last}
}

func boundNotedRanges(noted []NumberRange, place uint64, restsOn, askedFor func(NumberRange) bool) []NumberRange {
	over := len(noted) - notedRangesMax
	for _, also := range []bool{false, true} {
		noted = slices.DeleteFunc(noted, func(each NumberRange) bool {
			if over <= 0 || each.To > place || restsOn(each) || askedFor(each) && !also {
				return false
			}
			over--
			return true
		})
	}
	passed := 0
	for passed < len(noted) && noted[passed].To <= place {
		passed++
	}
	above := joinLowestRanges(noted[passed:], notedRangesMax-min(passed, 1))
	return append(joinLowestRanges(noted[:passed], notedRangesMax-len(above)), above...)
}

func joinLowestRanges(ranges []NumberRange, most int) []NumberRange {
	extra := len(ranges) - most
	if extra <= 0 {
		return ranges
	}
	ranges[extra].From = ranges[0].From
	return ranges[extra:]
}
