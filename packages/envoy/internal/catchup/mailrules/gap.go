// Package mailrules decides session-mail changes from facts supplied by its caller.
package mailrules

import "slices"

// A mailbox holds a copy for mailKeptMS, 72 hours.
const (
	openGapsMax    = 32
	notedRangesMax = 256
	mailKeptMS     = 259200000
)

// Gap describes a loss under a caller-supplied fresh 32-digit lowercase hexadecimal ID.
type Gap struct {
	ID        string
	Kind      string
	Session   string
	MailboxID string
	LastLost  uint64
	Since     int64
	To        string
	OpenStart bool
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
type GapCauseFacts struct {
	WritingWhy      string
	WritingNoted    bool
	MailboxID       string
	RecordMailboxID string
	Previous        uint64
	LostThrough     uint64
	Fanout          *Position
	Place           uint64
	NotedLost       []NumberRange
}

// GapAlreadyNoted requires every lost number to be handled or covered by a noted range.
func GapAlreadyNoted(f GapCauseFacts) bool {
	if f.WritingWhy == "lost" && f.WritingNoted {
		return true
	}
	if f.MailboxID == "" || f.MailboxID != f.RecordMailboxID {
		return false
	}
	loss := mailboxLossRange(f.Place, f.Previous, f.LostThrough, f.Fanout)
	if loss.To == 0 {
		return false
	}
	if loss.To <= f.Place {
		return true
	}
	through := max(f.Place, loss.From-1)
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
func AddListBaseGap(open []Gap, next Gap, joinedID string) GapDecision {
	for i := len(open) - 1; i >= 0; i-- {
		if open[i].Kind != "lost" || open[i].Session != next.Session || open[i].MailboxID != next.MailboxID {
			continue
		}
		out := make([]Gap, 0, len(open))
		out = append(out, open[:i]...)
		out = append(out, open[i+1:]...)
		out = append(out, joinLostGaps(open[i], next, joinedID))
		return GapDecision{Gaps: out, Write: true}
	}
	return AddGap(open, next, joinedID)
}

// AddGap inserts next in noted order, using the fresh joinedID if overflow joins two losses.
func AddGap(open []Gap, next Gap, joinedID string) GapDecision {
	out := make([]Gap, len(open)+1)
	copy(out, open)
	out[len(open)] = next
	if len(out) <= openGapsMax {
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

// MailboxLoss keeps one discovery's gap and exact copy-number evidence together.
type MailboxLoss struct {
	Gap         Gap
	Previous    uint64
	LostThrough uint64
	Fanout      *Position
}

// MailboxLossFacts groups one call's discoveries for one mailbox.
type MailboxLossFacts struct {
	Losses   []MailboxLoss
	ID       string
	JoinedID string
}

// NoteMailboxLoss writes all newly discovered ranges with one gap.
func NoteMailboxLoss(record MailboxNumbers, f MailboxLossFacts) MailboxRecoveryDecision {
	var discovery Gap
	found := false
	var noted []NumberRange
	for _, loss := range f.Losses {
		cause := GapCauseFacts{MailboxID: loss.Gap.MailboxID, RecordMailboxID: record.MailboxID, Previous: loss.Previous, LostThrough: loss.LostThrough, Fanout: loss.Fanout, Place: record.Place.Seq, NotedLost: record.NotedLost}
		if GapAlreadyNoted(cause) {
			continue
		}
		if !found {
			discovery = loss.Gap
			discovery.ID = f.ID
			found = true
			noted = pruneNotedLosses(record.NotedLost, record.Place.Seq)
		} else {
			discovery = joinLostGaps(discovery, loss.Gap, f.ID)
		}
		rangeLost := mailboxLossRange(record.Place.Seq, loss.Previous, loss.LostThrough, loss.Fanout)
		if rangeLost.To > record.Place.Seq && rangeLost.From <= rangeLost.To {
			noted = append(noted, rangeLost)
		}
	}
	if !found {
		return MailboxRecoveryDecision{Record: record}
	}
	decision := AddGap(record.Gaps, discovery, f.JoinedID)
	if !decision.Write {
		return MailboxRecoveryDecision{GapsFull: decision.GapsFull}
	}
	slices.SortFunc(noted, func(a, b NumberRange) int {
		if a.From < b.From {
			return -1
		}
		if a.From > b.From {
			return 1
		}
		return 0
	})
	n := 0
	for _, next := range noted {
		if n != 0 && (next.From <= noted[n-1].To || next.From-1 == noted[n-1].To) {
			noted[n-1].To = max(noted[n-1].To, next.To)
		} else {
			noted[n] = next
			n++
		}
	}
	noted = noted[:n]
	if n > notedRangesMax {
		noted[n-notedRangesMax].From = noted[0].From
		noted = slices.Delete(noted, 0, n-notedRangesMax)
	}
	out := record
	out.Gaps, out.NotedLost = decision.Gaps, noted
	return MailboxRecoveryDecision{Record: out, Write: true}
}

func mailboxLossRange(place, previous, last uint64, fanout *Position) NumberRange {
	if fanout != nil {
		return NumberRange{fanout.Seq, fanout.Seq}
	}
	if max(place, previous) >= last {
		return NumberRange{last, last}
	}
	return NumberRange{max(place, previous) + 1, last}
}

func pruneNotedLosses(noted []NumberRange, place uint64) []NumberRange {
	var out []NumberRange
	for _, loss := range noted {
		if loss.To > place {
			loss.From = max(loss.From, place+1)
			out = append(out, loss)
		}
	}
	return out
}
