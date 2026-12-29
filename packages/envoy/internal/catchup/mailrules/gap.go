// Package mailrules decides session-mail changes from facts supplied by its caller.
package mailrules

import "slices"

// Gap names one loss or one return to the old path until its exact receipt arrives.
type Gap struct {
	Kind      string
	Session   string
	MailboxID string
	LastLost  uint64
	Since     int64
	To        string
	OpenStart bool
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

// GapCauseFacts contains only evidence read from the cause and the session record.
type GapCauseFacts struct {
	WritingWhy      string
	WritingNoted    bool
	Session         string
	MailboxID       string
	RecordMailboxID string
	LostThrough     uint64
	Fanout          *Position
	Place           uint64
	Open            []Gap
	ConfirmedLost   []NumberRange
}

// GapAlreadyNoted lets a restarted caller omit a cause whose durable mark still stands.
func GapAlreadyNoted(f GapCauseFacts) bool {
	if f.WritingWhy == "lost" && f.WritingNoted {
		return true
	}
	if f.MailboxID == "" || f.MailboxID != f.RecordMailboxID {
		return false
	}
	last := f.LostThrough
	if f.Fanout != nil {
		last = f.Fanout.Seq
	}
	if last == 0 {
		return false
	}
	through := f.Place
	for _, gap := range f.Open {
		if gap.Kind == "lost" && gap.Session == f.Session && gap.MailboxID == f.MailboxID {
			through = max(through, gap.LastLost)
		}
	}
	for _, confirmed := range f.ConfirmedLost {
		through = max(through, confirmed.To)
	}
	return last <= through
}

// GapDecision withholds the record write and requests an error log if no loss pair can fit it.
type GapDecision struct {
	Gaps     []Gap
	Write    bool
	Retry    bool
	LogError bool
}

// AddListBaseGap widens an open loss because a list cannot bound when its missing mail began.
func AddListBaseGap(open []Gap, next Gap) GapDecision {
	next.OpenStart = true
	for i := len(open) - 1; i >= 0; i-- {
		if open[i].Kind != "lost" || open[i].Session != next.Session || open[i].MailboxID != next.MailboxID {
			continue
		}
		out := make([]Gap, 0, len(open))
		out = append(out, open[:i]...)
		out = append(out, open[i+1:]...)
		out = append(out, joinLostGaps(open[i], next, open))
		return GapDecision{Gaps: out, Write: true}
	}
	return AddGap(open, next)
}

// AddGap takes a new loss, in oldest-to-newest noted order, after its cause was checked.
func AddGap(open []Gap, next Gap) GapDecision {
	for slices.ContainsFunc(open, func(gap Gap) bool { return sameGapName(gap, next) }) {
		next.Since++
	}
	out := make([]Gap, len(open)+1)
	copy(out, open)
	out[len(open)] = next
	if len(out) <= 32 {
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
			joined := joinLostGaps(out[older], out[newer], out)
			out[newer] = joined
			out = slices.Delete(out, older, older+1)
			return GapDecision{Gaps: out, Write: true}
		}
	}
	return GapDecision{Retry: true, LogError: true}
}

func joinLostGaps(older, newer Gap, open []Gap) Gap {
	newer.Since = min(older.Since, newer.Since) - 1
	newer.LastLost = max(older.LastLost, newer.LastLost)
	newer.OpenStart = older.OpenStart || newer.OpenStart
	for slices.ContainsFunc(open, func(gap Gap) bool { return sameGapName(gap, newer) }) {
		newer.Since--
	}
	return newer
}

// ConfirmGaps ends only the gap names that the host saved.
func ConfirmGaps(open, saved []Gap) []Gap {
	out := make([]Gap, 0, len(open))
	for _, gap := range open {
		if !slices.ContainsFunc(saved, func(name Gap) bool { return sameGapName(gap, name) }) {
			out = append(out, gap)
		}
	}
	return out
}

func sameGapName(a, b Gap) bool {
	return a.Kind == b.Kind && a.Session == b.Session && a.MailboxID == b.MailboxID && a.LastLost == b.LastLost && a.Since == b.Since && a.To == b.To
}
