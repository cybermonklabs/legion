package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seededStall is the stall LEGION-208's record owes its tester at #86's head sha-1, and the row of
// it the outbox holds, as a producer of the workflow leaves them (workflow's tellStall): the held
// delivery is the same for every cause, so these tests seed it rather than drive one producer.
func seededStall(t *testing.T, runner *outbox, pool *store.Pool, owner claim.Role, at phase.Phase, body string) record.StallDelivery {
	t.Helper()
	token := mustClaimToken(t, "LEGION-208", owner)
	since := time.Now().Add(-10 * time.Minute).UTC()
	notice := record.StallNoticeState{Cause: "test-stall", Detail: "unit", Head: "sha-1", Generation: 1, Since: since,
		Body: body, Phase: at, Owner: token}
	stall := record.StallDelivery{Generation: 1, Phase: at, Repo: "acme/widgets", Number: 86, Head: "sha-1",
		Cause: notice.Cause, Detail: notice.Detail, Since: since}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := runner.records.PutStallNotices(ctx, tx, "LEGION-208", "sha-1", []record.StallNoticeState{notice}); err != nil {
			return err
		}
		row, err := record.NewOutboxRow("LEGION-208", record.RoleMessage{Role: string(token), Body: body, Stall: &stall}, time.Now().Add(-time.Minute))
		if err != nil {
			return err
		}
		return runner.records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("seed the stall: %v", err)
	}
	return stall
}

// recordedStalls is the stall notices LEGION-208's pull request records.
func recordedStalls(t *testing.T, runner *outbox, pool *store.Pool) []record.StallNoticeState {
	t.Helper()
	_, pr, err := issueRecord(context.Background(), pool, runner.records, "LEGION-208")
	if err != nil || pr == nil {
		t.Fatalf("read LEGION-208's pull request: %v", err)
	}
	return pr.StallNotices
}

// A stall the daemon owes is no ordinary role message: its row waits while no session holds the
// owner's role, is delivered once the owner's launch does, and is sent once more to each later
// launch while it stands; a new head ends it, and nothing stale is sent.
func TestAStallNoticeWaitsForItsOwnerAndTellsEachLaterLaunch(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
	publisher.setAbsent(topic)
	seededStall(t, runner, pool, claim.RoleTester, phase.Testing, "check unit failed")
	drainAt(t, runner, 0, "nobody holds the tester role")
	if _, delivered := publisher.snapshot(); len(delivered) != 0 {
		t.Fatalf("published %+v before a session held the tester role", delivered)
	}
	if rows := roleMessageRows(t, pool, "LEGION-208"); len(rows) != 1 {
		t.Fatalf("role message rows after an attempt with no holder = %d, want the stall's row waiting", len(rows))
	}

	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	publisher.setAbsent()
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the tester's launch holds the role")
	drainAt(t, runner, 8*time.Minute, "the tester's launch was told")
	if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != "check unit failed" {
		t.Fatalf("delivered %+v, want the stall once to the tester", delivered)
	}
	if stalls := recordedStalls(t, runner, pool); len(stalls) != 1 || !stalls[0].Delivered {
		t.Fatalf("recorded stalls after the delivery = %+v, want the one stall delivered", stalls)
	}

	if err := endedAndRetried(machine, true); err != nil {
		t.Fatal(err)
	}
	drainAt(t, runner, 12*time.Minute, "a later tester launch holds the role")
	drainAt(t, runner, 16*time.Minute, "the later launch has been told")
	if _, delivered := publisher.snapshot(); len(delivered) != 2 || delivered[1].topic != topic || delivered[1].message != "check unit failed" {
		t.Fatalf("delivered %+v, want the stall once at each of the two launches", delivered)
	}

	if err := endedAndRetried(machine, true); err != nil {
		t.Fatal(err)
	}
	applyFact(t, pool, "github", "head-replaced", intake.PullRequestSynchronized{
		Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "sha-2", Before: "sha-1",
	}, engine)
	drainAt(t, runner, 20*time.Minute, "the stall no longer applies")
	if _, delivered := publisher.snapshot(); len(delivered) != 2 {
		t.Fatalf("delivered %+v after the head moved, want no stale stall", delivered)
	}
	if stalls := recordedStalls(t, runner, pool); len(stalls) != 0 {
		t.Fatalf("recorded stalls after the head moved = %+v, want none", stalls)
	}
}

// A stall nobody received follows the phase: the tester's pass leaves its row to end undelivered
// and assigns the stall to the reviewer, who is told once its session holds the role.
func TestAnUndeliveredStallNoticeFollowsThePhase(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool, _ := mergeForwardRunner(t, publisher, nil)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleTester, Claim: "tester-claim", Entry: 1})
	}); err != nil {
		t.Fatalf("record the tester's phase: %v", err)
	}
	publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester)))
	seededStall(t, runner, pool, claim.RoleTester, phase.Testing, "check unit failed")
	applyFact(t, pool, "api", "tester-passed", intake.HandoffComplete{Issue: "LEGION-208", Generation: 1, Role: claim.RoleTester,
		Claim: "tester-claim", Commit: "sha-1", Verdict: "pass", Summary: "tested", HandoffRecord: "test-1", HandoffVersion: 1}, engine)
	if issue, _, err := issueRecord(ctx, pool, runner.records, "LEGION-208"); err != nil || issue == nil || issue.Phase != phase.Reviewing {
		t.Fatalf("issue after the tester's pass: %+v, %v; want reviewing", issue, err)
	}

	token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleReviewer)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the reviewer has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the reviewer owns the stalled head")
	_, delivered := publisher.snapshot()
	var topics []string
	for _, message := range delivered {
		if message.message == "check unit failed" {
			topics = append(topics, message.topic)
		}
	}
	if len(topics) != 1 || topics[0] != notify.RoleTopicPrefix+string(token) {
		t.Fatalf("stall notice topics = %v, want one to the new phase owner", topics)
	}
}
