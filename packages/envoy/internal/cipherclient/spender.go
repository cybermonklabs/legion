package cipherclient

import (
	"context"
	"time"
)

// Spender is a Source whose subject token is spent under a lock of its own. Spend takes the lock,
// makes the subject token live for at least leastLife (0: the source's own least life), and calls
// trade with it; it may renew the subject and call trade once more when the broker refuses the
// subject as not honoured. Client.trade spends such a subject through Spend.
type Spender interface {
	Source
	Spend(ctx context.Context, leastLife time.Duration, trade func(subject, subjectType string) error) error
}
