package mailrules

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// ReplayPageCopy has already passed the current visibility and replay-kind checks.
type ReplayPageCopy struct {
	Receipt     ReplayReceipt
	Position    Position
	AnswerBytes int
}

// AddReplayCopies uses only space left after ordinary mail and changes no through or more.
func AddReplayCopies(page PageDecision, copies []ReplayPageCopy) ([]ReplayPageCopy, error) {
	if page.AnswerBytes < 0 || page.AnswerBytes > AnswerMaxBytes {
		return nil, errors.New("mailrules: replay page has invalid byte cost")
	}
	if page.GapsFull {
		return nil, nil
	}
	left := AnswerMaxBytes - page.AnswerBytes
	var out []ReplayPageCopy
	for _, copy := range copies {
		if copy.AnswerBytes < 0 {
			return nil, errors.New("mailrules: replay copy has negative byte cost")
		}
		if len(out) == native.SessionMailPageMaxGivenAgain || copy.AnswerBytes > left {
			break
		}
		out = append(out, copy)
		left -= copy.AnswerBytes
	}
	return out, nil
}
