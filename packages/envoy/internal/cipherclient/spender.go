package cipherclient

import (
	"context"
	"time"
)

const readTradeSubjectLife = 5*time.Minute + time.Second

// Spender holds the source's own lock through the exchange. A zero leastLife
// uses the source's default. A source may refresh a refused subject and trade again.
type Spender interface {
	Source
	Spend(ctx context.Context, leastLife time.Duration, trade func(subject, subjectType string) error) error
}
