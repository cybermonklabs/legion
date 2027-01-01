package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func TestConflictNoticeWaitsForThePhaseOwner(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	token := launchedClaim(t, sup, issue, issue, claim.RoleTester)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the tester has no supervised claim")
	}

	pr, payload := recordConflictDelivery(t, runner, token)
	queue := func() {
		t.Helper()
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, payload, time.Now().Add(-time.Minute)))
	}
	queue()
	topic := notify.RoleTopicPrefix + string(token)
	publisher.setAbsent(topic)
	drainAt(t, runner, 0, "the saved conflict row has no current holder")
	if attempts, delivered := publisher.snapshot(); attempts != 1 || len(delivered) != 0 {
		t.Fatalf("without a holder: %d attempts and %+v deliveries, want one attempted publish and no delivery", attempts, delivered)
	}
	if rows := roleMessageRows(t, pool, issue); len(rows) != 1 {
		t.Fatalf("after the first refusal: %+v, want one saved conflict row waiting for the holder", rows)
	}

	publisher.setAbsent()
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the current phase owner holds the role")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || delivered[0].topic != topic || !strings.HasPrefix(delivered[0].message, payload.Body) {
		t.Fatalf("delivered %+v, want one saved conflict notice to the current tester", delivered)
	}
	if rows := roleMessageRows(t, pool, issue); len(rows) != 0 {
		t.Fatalf("after the delivery: %+v, want the saved conflict row settled", rows)
	}

	queue()
	pr.HeadSHA, pr.ConflictingHead, pr.ConflictNotice = "sha-2", "", nil
	putConflictPull(t, runner, pr)
	drainAt(t, runner, 8*time.Minute, "the saved notice no longer matches the recorded head")
	if attempts, delivered := publisher.snapshot(); attempts != 2 || len(delivered) != 1 {
		t.Fatalf("after the recorded head moved: %d attempts and %+v deliveries, want no additional publish", attempts, delivered)
	}
	if rows := roleMessageRows(t, pool, issue); len(rows) != 0 {
		t.Fatalf("after the head changed: %+v, want the stale conflict row settled", rows)
	}
}

func recordConflictDelivery(t *testing.T, runner *outbox, token claim.Token) (record.PullRequest, record.RoleMessage) {
	t.Helper()
	const issue = "LEGION-208"
	pr := record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: 86, Branch: claim.IssueBranch(issue), Base: "main",
		State: record.PullRequestOpen, HeadSHA: "sha-1", ConflictingHead: "sha-1", Failing: []string{}, CheckRuns: []record.AttemptRun{},
		ConflictNotice: &record.ConflictNoticeState{Head: "sha-1", Generation: 1, Phase: phase.Testing, Owner: token}}
	putConflictPull(t, runner, pr)
	payload := record.RoleMessage{Role: string(token), Body: record.ConflictNotice(&pr), Conflict: &record.ConflictDelivery{
		Generation: 1, Phase: phase.Testing, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA,
	}}
	return pr, payload
}

func putConflictPull(t *testing.T, runner *outbox, pr record.PullRequest) {
	t.Helper()
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, pr)
	}); err != nil {
		t.Fatalf("record the pull request: %v", err)
	}
}

func queueConflictNoticeOn(t *testing.T, publisher notify.Roles) (*outbox, int64, string) {
	t.Helper()
	const issue = "LEGION-208"
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	token := launchedClaim(t, sup, issue, issue, claim.RoleTester)
	_, payload := recordConflictDelivery(t, runner, token)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, payload, time.Now().Add(-time.Minute)))
	rows := roleMessageRows(t, pool, issue)
	if len(rows) != 1 {
		t.Fatalf("the saved conflict message rows = %+v, want one", rows)
	}
	return runner, rows[0].ID, notify.RoleTopicPrefix + string(token)
}
