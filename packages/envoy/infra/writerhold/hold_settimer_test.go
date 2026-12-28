package writerhold

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// Step 2 waits one authorization timeout from the moment the row is held, so no new connection is
// decided under the old row: a decision the auth service started before the row turned held has
// ended before the probe's refusal and the writer census are read. With the preflight's last read,
// the serving broker's, slower than that timeout, the set still waits after its row move: the wait
// it asks for ends at least the declared servers' auth_timeout after the held row was signed. The
// control is the wait timed from step 1's discovery, before the claims, the stream reads, the
// broker read, the admission and the move, which the slow read uses up, so the set waits nothing.
func TestHoldSetWaitsAnAuthTimeoutAfterTheRowIsHeld(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	h.awaitStreamLeaders()
	declared, err := Discover(context.Background(), h.op.Hub)
	require.NoError(t, err)
	authTimeout := declared.AuthTimeout()
	read := h.d.ServingBroker
	h.d.ServingBroker = func(ctx context.Context, sel BrokerSelection) (BrokerReading, error) {
		// The stand-in read's latency, past the authorization timeout: a span of the wall clock,
		// since the set times its step-2 wait from the row move on that clock (time.Since), with no
		// clock a test hands it. It ends early with the read's context, as a real read does.
		if _, cut := testwait.Within(ctx.Done(), authTimeout+time.Second); cut {
			return BrokerReading{}, ctx.Err()
		}
		return read(ctx, sel)
	}
	type asked struct {
		at time.Time
		d  time.Duration
	}
	var mu sync.Mutex
	var waits []asked
	h.op.Wait = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		waits = append(waits, asked{at: time.Now(), d: d})
		mu.Unlock()
		return pause(ctx, d)
	}

	code, _, stderr := h.run(actionSet, "--workflow", string(holdrecord.WorkflowBucketsRestore), "--reason", "a slow preflight")
	require.Zero(t, code, "hold set: %s", stderr)
	held := h.row()
	require.Equal(t, natsgrant.OperatorPhaseHeld, held.Phase)
	mu.Lock()
	defer mu.Unlock()
	// The step-2 wait is the one wait of at most an authorization timeout: the report's waits are
	// a second longer, and the census's pauses longer still.
	var step2 *asked
	for i := range waits {
		if waits[i].d <= authTimeout {
			step2 = &waits[i]
			break
		}
	}
	require.NotNil(t, step2, "the set waited no authorization timeout after its row move (its waits: %v)", waits)
	end := step2.at.Add(step2.d)
	require.False(t, end.Before(held.SignedAt.Add(authTimeout)),
		"the wait ended %s after the held row was signed, under the authorization timeout %s", end.Sub(held.SignedAt), authTimeout)
}
