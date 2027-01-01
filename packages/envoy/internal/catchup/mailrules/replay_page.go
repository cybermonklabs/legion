package mailrules

import "errors"

// ReplayPageCopy has already passed the current visibility and replay-kind checks.
type ReplayPageCopy struct {
	Receipt     ReplayReceipt
	Position    Position
	AnswerBytes int
}

// AddReplayCopies uses only space left after ordinary mail and changes no through or more.
func AddReplayCopies(page PageDecision, copies []ReplayPageCopy) ([]ReplayPageCopy, error) {
	if page.AnswerBytes < 0 || page.AnswerBytes > answerMaxBytes {
		return nil, errors.New("mailrules: replay page has invalid byte cost")
	}
	if page.GapsFull {
		return nil, nil
	}
	left := answerMaxBytes - page.AnswerBytes
	var out []ReplayPageCopy
	for _, copy := range copies {
		if copy.AnswerBytes < 0 {
			return nil, errors.New("mailrules: replay copy has negative byte cost")
		}
		if len(out) == 16 || copy.AnswerBytes > left {
			break
		}
		out = append(out, copy)
		left -= copy.AnswerBytes
	}
	return out, nil
}
