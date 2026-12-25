package intake

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAFailingGitHubFactHoldsUpNoFactStoredAfterIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedOwnedIntakeIssue(t, pool, "CAPTURE-208")
	createWrites(t, pool)
	js, _ := testJetStream(t)
	spec := boundSpec(&lockedBuffer{}, 1000, time.Hour)
	spec.NakDelay, spec.NakDelayCap = time.Hour, time.Hour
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
