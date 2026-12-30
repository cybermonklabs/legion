package core

import (
	"time"
)

type LegionObservationBound struct {
	Whole    time.Time `json:"-" dispatch:"private"`
	Fraction string    `json:"-" dispatch:"private"`
}

func (b LegionObservationBound) After(other LegionObservationBound) bool {
	if !b.Whole.Equal(other.Whole) {
		return b.Whole.After(other.Whole)
	}
	return b.Fraction > other.Fraction
}

func (b LegionObservationBound) CeilToMicrosecond() time.Time {
	count := 0
	for index := range 6 {
		count *= 10
		if index < len(b.Fraction) {
			count += int(b.Fraction[index] - '0')
		}
	}
	at := b.Whole.Add(time.Duration(count) * time.Microsecond)
	if len(b.Fraction) > 6 {
		at = at.Add(time.Microsecond)
	}
	return at
}
