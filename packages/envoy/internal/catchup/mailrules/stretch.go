package mailrules

import "errors"

// PageStep accounts for a copy or explicitly names why its number was passed.
// AnswerBytes includes GapBytes, which is omitted when the gap ID is already on the page.
// noted_fanout_gap passes a confirmed gap entry; noted_lost passes a missing interval.
type PageStep struct {
	Position    Position
	Before      uint64
	Disposition string
	AnswerBytes int
	GapBytes    int
	Gap         *Gap
}

// StretchStop distinguishes a complete read, a pending fetch, an unjudged copy and a read that the next page goes on with.
// StretchFetching permits later mailboxes when OwnBlocked is false. StretchUnjudged and StretchCut end the page.
type StretchStop string

// StretchComplete, StretchFetching, StretchUnjudged and StretchCut name why the checked stretch stops. StretchCut says
// that the mailbox goes on behind the stretch, and that the next page can read on at once. BuildPage gives more for it if
// a number in through has risen, and else a wait.
const (
	StretchComplete StretchStop = "complete"
	StretchFetching StretchStop = "fetching"
	StretchUnjudged StretchStop = "unjudged"
	StretchCut      StretchStop = "cut"
)

// Stretch can be made only by checking every link between its two ends.
type Stretch struct {
	session   string
	mailboxID string
	after     Position
	through   Position
	steps     []PageStep
	stop      StretchStop
	valid     bool
}

// StartEntry is the answer of the one read at the number where a page begins. An entry that has
// ended or cannot be read is not Readable. A nil StartEntry is a read without an answer, and
// after ten minutes without one the caller supplies an entry that is not Readable.
type StartEntry struct {
	Readable       bool
	SessionMatches bool
	Before         uint64
}

// CopyPassedBy decides whether the chain has two branches and a page that begins at start has
// passed by named, the number that the page's first copy or fan-out gap entry names. known is
// false while the decision needs the entry at start and has no answer: the page waits. A copy
// that has ended since was passed by unread all the same. The gap takes LostGapStart without a
// stored time.
func CopyPassedBy(start, named uint64, at *StartEntry) (passed, known bool) {
	if named == 0 || named >= start {
		return false, true
	}
	if at == nil {
		return false, false
	}
	return at.Readable && at.SessionMatches && at.Before != named, true
}

// NewStretch checks each link and requires notedLost to cover every noted_lost interval.
// A noted_fanout_gap needs coverage of its own number, not the copies below it.
// place is the mailbox's saved place, which another connection can have moved above after.
// notedLost belongs to this session's record under mailboxID.
// start is the entry at after. The first copy or fan-out gap entry can name a number below after:
// that takes the answer of CopyPassedBy, and notedLost must cover a number that was passed by.
// A lost first step names no copy, so its Before is after.
func NewStretch(session, mailboxID string, place uint64, after, through Position, steps []PageStep, stop StretchStop, notedLost []NumberRange, start *StartEntry) (Stretch, error) {
	if session == "" || mailboxID == "" || !validPosition(after) || !validPosition(through) {
		return Stretch{}, errors.New("mailrules: stretch identity or ends are invalid")
	}
	if stop != StretchComplete && stop != StretchFetching && stop != StretchUnjudged && stop != StretchCut {
		return Stretch{}, errors.New("mailrules: stretch stop is invalid")
	}
	position := after
	for i, step := range steps {
		linked := step.Before == position.Seq
		if i == 0 && step.Before < after.Seq && step.Disposition != "lost" && step.Disposition != "noted_lost" {
			passed, known := CopyPassedBy(after.Seq, step.Before, start)
			if !known {
				return Stretch{}, errors.New("mailrules: the entry at the stretch's beginning has no answer")
			}
			if passed && !GapAlreadyNoted(GapCauseFacts{MailboxID: mailboxID, RecordMailboxID: mailboxID, LostThrough: step.Before, Place: place, PageStart: after.Seq, NotedLost: notedLost}) {
				return Stretch{}, errors.New("mailrules: passed copy is not covered by noted ranges")
			}
			linked = true
		}
		if !linked || !validPosition(step.Position) || step.Position.Seq <= position.Seq || step.AnswerBytes < 0 || step.GapBytes < 0 || step.GapBytes > step.AnswerBytes || (step.Gap == nil && step.GapBytes != 0) {
			return Stretch{}, errors.New("mailrules: stretch has a broken chain")
		}
		switch step.Disposition {
		case "copy", "hidden", "before_move", "daemon":
			if step.Position.LogSeq == 0 {
				return Stretch{}, errors.New("mailrules: ordinary copy has no log number")
			}
		case "lost", "fanout_gap":
			if step.Gap == nil || step.Gap.Kind != "lost" || step.Gap.Session != session || step.Gap.MailboxID != mailboxID {
				return Stretch{}, errors.New("mailrules: missing copy has no matching gap")
			}
		case "noted_fanout_gap":
			if step.Gap != nil || !GapAlreadyNoted(GapCauseFacts{MailboxID: mailboxID, RecordMailboxID: mailboxID, Fanout: &step.Position, Place: place, PageStart: after.Seq, NotedLost: notedLost}) {
				return Stretch{}, errors.New("mailrules: fan-out gap entry is not covered by noted ranges")
			}
		case "noted_lost":
			if step.Gap != nil || !GapAlreadyNoted(GapCauseFacts{MailboxID: mailboxID, RecordMailboxID: mailboxID, Previous: step.Before, LostThrough: step.Position.Seq, Place: place, PageStart: after.Seq, NotedLost: notedLost}) {
				return Stretch{}, errors.New("mailrules: lost step is not covered by noted ranges")
			}
		default:
			return Stretch{}, errors.New("mailrules: stretch has an unjudged copy")
		}
		position = step.Position
	}
	if position != through {
		return Stretch{}, errors.New("mailrules: stretch does not reach its end")
	}
	out := Stretch{session: session, mailboxID: mailboxID, after: after, through: through, stop: stop, valid: true, steps: make([]PageStep, len(steps))}
	copy(out.steps, steps)
	for i := range out.steps {
		if out.steps[i].Gap != nil {
			gap := *out.steps[i].Gap
			out.steps[i].Gap = &gap
		}
	}
	return out, nil
}

func validPosition(p Position) bool {
	return p.Seq != 0 || p.LogSeq == 0
}
