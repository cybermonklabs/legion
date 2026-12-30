package mailrules

import (
	"errors"
	"slices"
)

const (
	answerMaxBytes    = 1 << 20
	replacedPlacesMax = 64
)

// PageFacts supplies exact encoded byte costs and a wait chosen by the caller.
// MailboxGaps is keyed by the record owner's session, not by the gap's session.
// EnvelopeBytes includes the fixed fields and every through entry that the page can name.
type PageFacts struct {
	Own           string
	MailboxID     string
	EnvelopeBytes int
	Reach         uint64
	RetryAfterMS  int64
	OwnBlocked    bool
	RecordedGaps  []Gap
	MailboxGaps   map[string][]PageRecordGap
	NoList        bool
	SignInFirst   bool
	GapNoRoom     bool
	WritingList   bool
	WriteGapNoted bool
}

// PageRecordGap pairs a recorded gap with its exact incremental encoded cost.
type PageRecordGap struct {
	Gap         Gap
	AnswerBytes int
}

// PageCopy names a visible step without retaining its text.
type PageCopy struct {
	Session  string
	Position Position
}

// PageDecision cannot advance through a stretch that has not accounted for each link.
type PageDecision struct {
	Through      []MailboxPlace
	Copies       []PageCopy
	Gaps         []Gap
	More         bool
	RetryAfterMS int64
	AnswerBytes  int
	GapsFull     bool
}

// BuildPage ends at the first size, copy, mailbox or unread boundary.
// At most 64 replaced mailboxes precede the own mailbox, which has a separate place.
func BuildPage(f PageFacts, stretches []Stretch) (PageDecision, error) {
	if f.EnvelopeBytes < 0 || f.EnvelopeBytes > answerMaxBytes {
		return PageDecision{}, errors.New("mailrules: page envelope exceeds the answer limit")
	}
	if (!f.WritingList || !f.WriteGapNoted) && len(f.RecordedGaps) == openGapsMax && (f.NoList || f.SignInFirst || f.GapNoRoom) {
		if f.RetryAfterMS <= 0 {
			return PageDecision{}, errors.New("mailrules: full-gap page has no retry time")
		}
		return PageDecision{Gaps: slices.Clone(f.RecordedGaps), RetryAfterMS: f.RetryAfterMS, AnswerBytes: f.EnvelopeBytes, GapsFull: true}, nil
	}
	if f.SignInFirst || f.NoList {
		return PageDecision{}, errors.New("mailrules: session has no signed-in list")
	}
	if f.WritingList {
		return PageDecision{}, errors.New("mailrules: list write is not finished")
	}
	out := PageDecision{AnswerBytes: f.EnvelopeBytes}
	seen := make(map[string]bool, len(stretches))
	for _, stretch := range stretches {
		if !stretch.valid || stretch.mailboxID != f.MailboxID || seen[stretch.session] {
			return PageDecision{}, errors.New("mailrules: page has no valid unique stretch")
		}
		if seen[f.Own] {
			return PageDecision{}, errors.New("mailrules: replaced mail follows own mail")
		}
		seen[stretch.session] = true
		if stretch.session != f.Own && len(out.Through) < replacedPlacesMax {
			out.Through = append(out.Through, MailboxPlace{stretch.session, stretch.after})
		}
	}
	own := false
	progress := false
	fetching := false
	wait := func() (PageDecision, error) {
		if f.RetryAfterMS <= 0 {
			return PageDecision{}, errors.New("mailrules: unfinished page has no retry time")
		}
		out.RetryAfterMS = f.RetryAfterMS
		return out, nil
	}
	stop := func() (PageDecision, error) {
		if !progress {
			return wait()
		}
		out.More = true
		return out, nil
	}
	cut := func() (PageDecision, error) {
		if !progress && len(out.Gaps) == 0 {
			return PageDecision{}, errors.New("mailrules: first page item does not fit")
		}
		return stop()
	}
	for i, stretch := range stretches {
		if stretch.session == f.Own && f.OwnBlocked {
			return wait()
		}
		if i == replacedPlacesMax && stretch.session != f.Own {
			return stop()
		}
		if stretch.session == f.Own {
			own = true
			out.Through = append(out.Through, MailboxPlace{stretch.session, stretch.after})
		}
		for _, gap := range f.MailboxGaps[stretch.session] {
			if gap.AnswerBytes < 0 {
				return PageDecision{}, errors.New("mailrules: recorded gap has negative byte cost")
			}
			if hasGapID(out.Gaps, gap.Gap.ID) {
				continue
			}
			if len(out.Gaps) == openGapsMax || gap.AnswerBytes > answerMaxBytes-out.AnswerBytes {
				return cut()
			}
			out.AnswerBytes += gap.AnswerBytes
			out.Gaps = append(out.Gaps, gap.Gap)
		}
		for _, step := range stretch.steps {
			newGap := step.Gap != nil && !hasGapID(out.Gaps, step.Gap.ID)
			bytes := step.AnswerBytes
			if step.Gap != nil && !newGap {
				bytes -= step.GapBytes
			}
			copyFull := step.Disposition == "copy" && len(out.Copies) == 100
			gapFull := newGap && len(out.Gaps) == openGapsMax
			if copyFull || gapFull || bytes > answerMaxBytes-out.AnswerBytes {
				return cut()
			}
			out.AnswerBytes += bytes
			out.Through[i].Position = step.Position
			progress = true
			if step.Disposition == "copy" {
				out.Copies = append(out.Copies, PageCopy{stretch.session, step.Position})
			}
			if newGap {
				out.Gaps = append(out.Gaps, *step.Gap)
			}
		}
		if stretch.stop == StretchCut {
			return stop()
		}
		if stretch.stop != StretchComplete {
			if stretch.stop != StretchFetching || stretch.session == f.Own || f.OwnBlocked {
				return wait()
			}
			fetching = true
		}
	}
	if fetching {
		return wait()
	}
	if !own {
		return wait()
	}
	for _, p := range out.Through {
		if p.Session == f.Own && p.Position.Seq < f.Reach {
			return wait()
		}
	}
	return out, nil
}

func hasGapID(gaps []Gap, id string) bool {
	return slices.ContainsFunc(gaps, func(gap Gap) bool { return gap.ID == id })
}

// InheritedWait tracks the combined wait for fan-out and the old reader, one minute from TakenAt: when the log stored the handover, first or after a loss, never when it was renewed.
// Passed requires the slice place to reach the handover and no present-stay behind mark to remain.
type InheritedWait struct {
	TakenAt int64
	Drained bool
	Passed  bool
}

// OwnMailReady lets own mail proceed after a minute even if inherited mail is still arriving.
func OwnMailReady(now int64, mailboxes []InheritedWait) bool {
	for _, m := range mailboxes {
		if (!m.Drained || !m.Passed) && now-m.TakenAt < 60000 {
			return false
		}
	}
	return true
}
