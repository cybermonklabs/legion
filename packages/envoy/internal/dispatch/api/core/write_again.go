package core

import (
	"context"
	"net/http"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type firstRunKey struct{}

// WriteAgainAfterDeadlock runs write once more where a deadlock ended its transaction, so nothing of the first run is
// stored. The write answers every error through WriteHandlerError, which leaves a deadlock of the first run unanswered, and
// has rolled its transaction back when it returns. A keyed write holds its key over both runs.
func WriteAgainAfterDeadlock(r *http.Request, write func(*http.Request)) {
	deadlocked := false
	write(r.WithContext(context.WithValue(r.Context(), firstRunKey{}, &deadlocked)))
	if deadlocked {
		write(r)
	}
}

func leftToTheSecondRun(ctx context.Context, err error) bool {
	deadlocked, first := ctx.Value(firstRunKey{}).(*bool)
	if !first || !store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		return false
	}
	*deadlocked = true
	return true
}
