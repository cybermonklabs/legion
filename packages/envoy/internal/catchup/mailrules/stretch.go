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

// StretchStop distinguishes a complete read, a pending fetch and an unjudged copy.
// StretchFetching permits later mailboxes when OwnBlocked is false. StretchUnjudged ends the page.
type StretchStop string

// StretchComplete, StretchFetching and StretchUnjudged name why the checked stretch stops.
const (
	StretchComplete StretchStop = "complete"
	StretchFetching StretchStop = "fetching"
	StretchUnjudged StretchStop = "unjudged"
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

// NewStretch checks each link and requires notedLost to cover every noted_lost interval.
// A noted_fanout_gap needs coverage of its own number, not the copies below it.
// notedLost belongs to this session's record under mailboxID.
func NewStretch(session, mailboxID string, after, through Position, steps []PageStep, stop StretchStop, notedLost []NumberRange) (Stretch, error) {
	if session == "" || mailboxID == "" || !validPosition(after) || !validPosition(through) {
		return Stretch{}, errors.New("mailrules: stretch identity or ends are invalid")
	}
	if stop != StretchComplete && stop != StretchFetching && stop != StretchUnjudged {
		return Stretch{}, errors.New("mailrules: stretch stop is invalid")
	}
	position := after
	for _, step := range steps {
		if !validPosition(step.Position) || step.Position.Seq <= position.Seq || step.Before != position.Seq || step.AnswerBytes < 0 || step.GapBytes < 0 || step.GapBytes > step.AnswerBytes || (step.Gap == nil && step.GapBytes != 0) {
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
			if step.Gap != nil || !GapAlreadyNoted(GapCauseFacts{MailboxID: mailboxID, RecordMailboxID: mailboxID, Fanout: &step.Position, Place: after.Seq, NotedLost: notedLost}) {
				return Stretch{}, errors.New("mailrules: fan-out gap entry is not covered by noted ranges")
			}
		case "noted_lost":
			if step.Gap != nil || !GapAlreadyNoted(GapCauseFacts{MailboxID: mailboxID, RecordMailboxID: mailboxID, Previous: step.Before, LostThrough: step.Position.Seq, Place: after.Seq, NotedLost: notedLost}) {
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

// Missing names every lost copy accounted for by this stretch.
func (s Stretch) Missing() []uint64 {
	var out []uint64
	for _, step := range s.steps {
		if step.Disposition == "lost" || step.Disposition == "noted_lost" {
			out = append(out, step.Position.Seq)
		}
	}
	return out
}
