package logindb

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// TurnUnseen is how long no answer names another copy before AwaitTurn returns.
const TurnUnseen = time.Minute

// turnUnseen differs from TurnUnseen in the tests of a rollout alone (test_time.go).
var turnUnseen = TurnUnseen

// AwaitTurn returns nil once this copy of the auth service has to go on though the tables of the login are not as its
// release needs them or cannot be read, and an error where ctx ends first.
//
// While another copy serves, this one would keep out each session that the hub gives it. anotherServes asks for that
// one. This copy goes on a minute after its start or after the last answer that named another one, whatever the
// questions since then got: a copy that serves can need half of that to write its word again after an outage, and
// where nobody can say, the operator has to get in.
func AwaitTurn(ctx context.Context, anotherServes func(context.Context) (bool, error)) error {
	pause, limit := turnUnseen/30, turnUnseen/12
	seen, told := time.Now(), ""
	for {
		left := turnUnseen - time.Since(seen)
		if left <= 0 {
			slog.Warn("the NATS login's database: this copy goes on before its tables are ready", "reason", told)
			return nil
		}
		reading, cancel := context.WithTimeout(ctx, min(limit, left))
		serves, err := anotherServes(reading)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		reason := "no other copy serves"
		switch {
		case err != nil:
			reason = "nobody says whether another copy serves"
		case serves:
			seen, reason = time.Now(), "another copy serves"
		}
		if reason != told {
			slog.Info("the NATS login's database", "state", "waiting", "reason", reason)
			told = reason
		}
		if err := clock.Real().Sleep(ctx, min(pause, turnUnseen-time.Since(seen))); err != nil {
			return err
		}
	}
}
