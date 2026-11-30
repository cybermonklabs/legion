package hold

import (
	"context"
	"time"
)

// The sentinels and Reason are test exports only. Production code uses Gate.Decide and switches
// Verdict.Kind, which is the one decoder of the check's error.
var (
	ErrHeld           = errHeld
	ErrUncheckable    = errUncheckable
	ErrDeadlinePassed = errDeadlinePassed
)

func Reason(err error) string { _, words := decode(err); return words }

func (g *Gate) Check(ctx context.Context, person string) error {
	_, err := g.checkUntil(ctx, person)
	return err
}

func (g *Gate) CheckUntil(ctx context.Context, person string) (time.Time, error) {
	return g.checkUntil(ctx, person)
}

func (g *Gate) HeldWords(person string) string {
	return Verdict{Person: person, requireDeadline: g != nil && g.requireDeadline}.HeldWords()
}
