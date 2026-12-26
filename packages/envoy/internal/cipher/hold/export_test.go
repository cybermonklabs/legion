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

func Reason(err error) string { return kindWords(decode(err)) }

const (
	AskTimeout  = askTimeout
	ReadReserve = readReserve
)

func (g *Gate) Check(ctx context.Context, person string) error {
	_, err := g.checkUntil(ctx, person, waitingCheck, nil)
	return err
}

func (g *Gate) CheckUntil(ctx context.Context, person string) (time.Time, error) {
	return g.checkUntil(ctx, person, waitingCheck, nil)
}
