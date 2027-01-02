//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func TestARefusalNamesTheBusyIssueOfTwo(t *testing.T) {
	t.Parallel()
	issues := turnIssues(2)
	for _, together := range []bool{true, false} {
		for _, busy := range issues {
			name := busy.Key + " of two locked one after the other"
			opening := lockEach(issues...)
			if together {
				name = busy.Key + " of two locked together"
				opening = func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, issues...) }
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				database := openTestStore(t)
				process := newTurnProcess(t, database, "turn-names", defaultTurnLimits)
				holdOutside(t, database, busy)
				writer := process.start(WithTurnRequest(WithTurnWait(turnBackground(t), time.Second)), "the writer", opening)
				process.awaitCounts("the writer in line", turnCounts{inLine: 1})
				got := testwait.Receive(t, "the writer to be refused", writer)
				var refusal *TurnRefusedError
				if !errors.As(got.err, &refusal) || refusal.Full || refusal.Owner != busy {
					t.Errorf("the writer got %v, want a refusal that names %s", got.err, busy.Key)
				}
				process.requireNobodyLeft()
			})
		}
	}
}
