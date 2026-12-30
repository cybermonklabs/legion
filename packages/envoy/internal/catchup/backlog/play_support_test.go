package backlog

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"time"
)

const (
	fullOldTick      = 100 * time.Millisecond
	fullOldAhead     = 3300
	fullOldNear      = 4_000_000
	fullRowNames     = 256
	fullOldPage      = PageMinimum
	fullOldHolds     = QuestionHold
	fullOldMost      = RetryMost
	fullOldHandsOut  = HandsOut
	fullAsks         = LookupTries
	fullAnswerWithin = 2 * time.Second
	fullQuestionIn   = 2 * time.Second
	fullFarWaits     = FarWait
)

type fullText struct{ Number, Before uint64 }

func (text fullText) BacklogNumber() uint64 { return text.Number }
func (text fullText) BacklogBefore() uint64 { return text.Before }

func playSID(session int) string { return fmt.Sprintf("present%06d", session) }

func playWait() time.Duration { return RetryLeast + rand.N(RetryMost-RetryLeast) }

func fullAbove(listed []uint64, after uint64) ([]uint64, bool) {
	for i, number := range listed {
		if number <= after {
			return slices.Clone(listed[:i]), true
		}
	}
	return slices.Clone(listed), false
}
