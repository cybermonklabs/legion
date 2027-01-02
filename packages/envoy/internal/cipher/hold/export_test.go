package hold

import (
	"context"
	"time"
)

var (
	ErrHeld           = errHeld
	ErrUncheckable    = errUncheckable
	ErrDeadlinePassed = errDeadlinePassed
)

func Reason(err error) string { _, words := decode(err); return words }

const (
	AskTimeout  = askTimeout
	ReadReserve = readReserve
)

func (g *Gate) Check(ctx context.Context, person string) error {
	_, err := g.checkUntil(ctx, person)
	return err
}

func (g *Gate) CheckUntil(ctx context.Context, person string) (time.Time, error) {
	return g.checkUntil(ctx, person)
}

func (g *Gate) HeldWords(person string) string {
	return Verdict{Person: person, requireDeadline: g != nil && g.access.RequireDeadline}.HeldWords()
}
