package intake

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A GitHub fact whose handler fails is naked to wait out its delay, and the GitHub durable hands
// on the messages stored after it meanwhile: a push to an issue's branch whose handler fails, at a
// nak delay longer than the row, holds up no base push stored after it, which applies while the
// failing push stands as an open failure, neither applied nor given up. The durable keeps no order
// of its own: githubConsumerConfig names no MaxAckPending, so the server's default, far above one
// message, sets the naked message aside for its delay, and the consumer's next pull
// (consumerFetchBatch) takes the message after it. A fact that fails on every delivery so delays
// itself alone, and the oldest age Consumers.Lag reports meanwhile is that fact's own, since a
// message delivered again keeps the time it was first stored (lagWatch says nothing of it).
//
// The fault it catches is a GitHub durable that delivers one unacknowledged message at a time,
// under which a fact whose handler fails holds every later fact of every pull request until it is
// given up (its control: the durable's MaxAckPending set to 1, under which the base push waits out
// the failing push's hour and the row's wait gives up).
func TestAFailingGitHubFactHoldsUpNoFactStoredAfterIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedOwnedIntakeIssue(t, pool, "CAPTURE-208")
	createWrites(t, pool)
	js, _ := testJetStream(t)
	spec := boundSpec(&lockedBuffer{}, 1000, time.Hour)
	spec.NakDelay, spec.NakDelayCap = time.Hour, time.Hour
	// The failing push must come back only by its nak: a lapsed acknowledgement window is a second
	// way a message falls due, which a loaded machine can reach inside consumerSpec's 200 ms and which
	// would deliver the push again before the base push. So the window is testwait.Remaining, as
	// TestAMessageWhoseHandlerAlwaysFailsIsGivenUpAfterItsCountAndItsHour's is, and the handler
	// limit stays the one the 200 ms window derives.
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
	stop := startConsume(t, js, spec, pool, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, failing := fact.(Push); failing {
			return Result{}, errAlwaysFails
		}
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('behind')`)
		return Result{}, err
	}))
	defer stop()

	failing := publish(t, js, "notifications.github.sjawhar.legion.push.branch.legion/CAPTURE-208",
		bytes.ReplaceAll(capturedGitHubEnvelope(t, "push.json"), []byte("LEGION-208"), []byte("CAPTURE-208")))
	publish(t, js, "notifications.github.sjawhar.legion.push.branch.main", capturedGitHubEnvelope(t, "push-base.json"))
	testwait.Eventually(t, "the base push stored after the failing push applied", func() bool { return writeCount(t, pool) == 1 })
	if open, ok := intakeRecordOf(t, pool, githubConsumerName(spec.Project), failing.Sequence); !ok || open.GivenUp() || open.EndedDelivery != 1 {
		t.Fatalf("the failing push's record = %+v (recorded: %t), want an open failure of its one delivery: the base push applied while it waited", open, ok)
	}
}
