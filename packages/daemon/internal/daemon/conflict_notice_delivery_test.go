package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func TestConflictNoticeReplaysWhenTheFirstDeliveryNamesNoHolder(t *testing.T) {
	t.Parallel()
	const issue, session = "LEGION-208", "ses-tester"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	token := mustClaimToken(t, issue, claim.RoleTester)
	machine := launchedClaimAs(t, sup, issue, issue, claim.RoleTester, session, token)
	launch := machine.Claim()
	if launch.Session != session || launch.Generation == 0 {
		t.Fatalf("tester claim = %+v, want a registered launch for %s", launch, session)
	}
	pr, payload := recordConflictDelivery(t, runner, token)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, payload, time.Now().Add(-time.Minute)))
	first := soleConflictNoticeRow(t, runner, issue)
	firstKey := publishKey(t, pool, first.ID)
	topic := notify.RoleTopicPrefix + string(token)

	drainAt(t, runner, 0, "the first publish succeeds without a named holder")
	if attempts, published := publisher.snapshot(); attempts != 1 || len(published) != 1 ||
		published[0].holder != "" || published[0].topic != topic || published[0].key != firstKey || published[0].message != payload.Body {
		t.Fatalf("first row %d sent %d attempts and %+v, want one successful publish to %s with an empty holder", first.ID, attempts, published, topic)
	}
	want := *pr.ConflictNotice
	if got := readConflictNoticeState(t, runner, pr); got != want {
		t.Fatalf("conflict notice after the empty holder = %+v, want %+v without a credited launch", got, want)
	}
	replay := soleConflictNoticeRow(t, runner, issue)
	if replay.ID == first.ID {
		t.Fatalf("row %d stayed queued after the successful publish, want a new replay row", first.ID)
	}
	resend, err := record.DecodeOutboxPayload(replay)
	wantReplay := *payload.Conflict
	wantReplay.SentLaunch = launch.Generation
	message, ok := resend.(record.RoleMessage)
	if err != nil || !ok || message.Role != payload.Role || message.Body != payload.Body ||
		message.Conflict == nil || *message.Conflict != wantReplay {
		t.Fatalf("replay row %d has payload %+v (%v), want the notice for %s at %+v", replay.ID, resend, err, token, wantReplay)
	}
	replayKey := publishKey(t, pool, replay.ID)

	publisher.holdBy(func() string { return session })
	drainAt(t, runner, 4*time.Minute, "the current tester takes the replay")
	drainAt(t, runner, 8*time.Minute, "the tester has already taken the notice")
	if attempts, published := publisher.snapshot(); attempts != 2 || len(published) != 2 ||
		published[1].holder != session || published[1].topic != topic || published[1].key != replayKey || published[1].message != payload.Body {
		t.Fatalf("replay row %d ended with %d attempts and %+v, want the second publish to %s under its own key, held by %s", replay.ID, attempts, published, topic, session)
	}
	want.Delivered, want.SentLaunch = true, launch.Generation
	if got := readConflictNoticeState(t, runner, pr); got != want {
		t.Fatalf("conflict notice after replay = %+v, want %+v for the current tester", got, want)
	}
	if rows := roleMessageRows(t, pool, issue); len(rows) != 0 {
		t.Fatalf("after replay: %+v, want both conflict rows settled", rows)
	}
}

func soleConflictNoticeRow(t *testing.T, runner *outbox, issue string) record.OutboxRow {
	t.Helper()
	rows := roleMessageRows(t, runner.pool, issue)
	if len(rows) != 1 {
		t.Fatalf("conflict notice rows of %s = %+v, want exactly one", issue, rows)
	}
	return rows[0]
}

func readConflictNoticeState(t *testing.T, runner *outbox, pr record.PullRequest) record.ConflictNoticeState {
	t.Helper()
	saved, err := store.ReadOnly(t.Context(), runner.pool, "read the conflict notice", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return runner.records.PullRequestRowByNumber(ctx, tx, pr.Repo, pr.Number)
	})
	if err != nil || saved == nil || saved.ConflictNotice == nil {
		t.Fatalf("conflict notice for %s#%d is missing: %+v, %v", pr.Repo, pr.Number, saved, err)
	}
	return *saved.ConflictNotice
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
