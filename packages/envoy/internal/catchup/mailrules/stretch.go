package mailrules

import "errors"

// PageStep accounts for a copy or explicitly names why its number was passed.
type PageStep struct {
	Position    Position
	Before      uint64
	Disposition string
	AnswerBytes int
	Gap         *Gap
}

// Stretch can be made only by checking every link between its two ends.
type Stretch struct {
	session   string
	mailboxID string
	after     Position
	through   Position
	steps     []PageStep
	end       bool
	valid     bool
}

// NewStretch refuses an unspoken missing number or an unjudged copy.
func NewStretch(session, mailboxID string, after, through Position, steps []PageStep, end bool) (Stretch, error) {
	if session == "" || mailboxID == "" || !validPosition(after) || !validPosition(through) {
		return Stretch{}, errors.New("mailrules: stretch identity or ends are invalid")
	}
	position := after
	for _, step := range steps {
		if !validPosition(step.Position) || step.Position.Seq <= position.Seq || step.Before != position.Seq || step.AnswerBytes < 0 {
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
		default:
			return Stretch{}, errors.New("mailrules: stretch has an unjudged copy")
		}
		position = step.Position
	}
	if position != through {
		return Stretch{}, errors.New("mailrules: stretch does not reach its end")
	}
	out := Stretch{session: session, mailboxID: mailboxID, after: after, through: through, end: end, valid: true, steps: make([]PageStep, len(steps))}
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
		if step.Disposition == "lost" {
			out = append(out, step.Position.Seq)
		}
	}
	return out
}
