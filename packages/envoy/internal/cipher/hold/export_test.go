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

func Reason(err error) string { return kindWords(decode(err)) }

// AskTimeout is the ask's own bound and ReadReserve what the ask leaves of a caller's deadline, for
// the tests that move the gate's Config.Clock to the moment the ask's timer is armed for.
const (
	AskTimeout  = askTimeout
	ReadReserve = readReserve
)

// Check returns the raw hold error for the tests that exercise fallback.
func (g *Gate) Check(ctx context.Context, person string) error {
	_, err := g.checkUntil(ctx, person, waitingCheck, nil)
	return err
}

// CheckUntil is Check with the deadline of the not-held answer a served person was served on.
func (g *Gate) CheckUntil(ctx context.Context, person string) (time.Time, error) {
	return g.checkUntil(ctx, person, waitingCheck, nil)
}
