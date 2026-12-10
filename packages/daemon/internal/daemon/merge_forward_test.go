package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The log lines of the merge-forward executor (mergeForwardMessage) these tests read.
const (
	mergeForwardDelivered = "outbox merge-forward message delivered"
	mergeForwardLeftLine  = "outbox merge-forward message finished undelivered: the workflow no longer delivers it"
	mergeForwardEnded     = "outbox merge-forward message finished undelivered: the role's claim has failed or retired"
)

// mergeForwardRunner is an outbox runner over an isolated database holding LEGION-208 in testing
// (runnerIn), its pull request #86 open at head sha-1 on main with asked as the merge forward the
// record holds, and a supervisor with no claim on it yet. It drains on the caller's goroutine
// (RunOnce), as hookRunner's does, and logs to the buffer it answers.
func mergeForwardRunner(t *testing.T, publisher outboxNotices, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerIn(t, publisher, record.PullRequestOpen, asked)
}

// mergeForwardRunnerIn is mergeForwardRunner with the pull request recorded in state.
func mergeForwardRunnerIn(t *testing.T, publisher outboxNotices, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerAt(t, publisher, phase.Testing, "testing", state, asked)
}

// mergeForwardRunnerAt is mergeForwardRunnerIn with LEGION-208 standing in at with status.
func mergeForwardRunnerAt(t *testing.T, publisher outboxNotices, at phase.Phase, status string, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	ctx := context.Background()
	logs := &syncBuffer{}
	runner, sup, pool := runnerIn(t, at, status, publisher, slog.New(slog.NewJSONHandler(logs, nil)))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: time.Now(), Failing: []string{},
			CheckRuns: []record.AttemptRun{}, Base: "main", MergeForward: asked})
	}); err != nil {
		t.Fatalf("seed the pull request: %v", err)
	}
	return runner, sup, pool, logs
}

// The merge forward is a message, not a phase start (dispatch://INFRA-4374 R1), so nothing else
// brings the implementer to the merge: its row wakes a released implementer, waits while no
// session holds the role, and publishes once one does, on the role's own topic under the row's
// key. A message about an ask the record no longer holds at that head (a newer ask replaced it,
// or the workflow dropped it), an ask or a hold still queued once the merge landed, a message of a
// pull request that is not open, and a message to a claim that will never hold its role again end
// with nothing published (workflow.MergeForwardAt); a landed still queued once the merge landed is
// delivered.
func TestAMergeForwardMessageWaitsForItsRoleAndEndsWithItsAsk(t *testing.T) {
	t.Parallel()
	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))

	t.Run("a released implementer is woken, waited for, and told once its session holds the role", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunner(t, publisher, asked)
		publisher.setAbsent(topic)
		machine := recordedReleasedClaim(t, runner, claim.RoleImplementer)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)

		drainAt(t, runner, 0, "the row's first attempt")
		if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 1 {
			t.Fatalf("the first attempt published %d times and left %d rows, want nothing published and the row waiting for the woken pod",
				attempts, outboxRows(t, pool))
		}
		if held := machine.Claim(); held.Released() {
			t.Fatalf("the implementer is %s by %s after the first attempt, want the wake to have resumed it", held.State, held.SuspendedBy)
		}

		// The woken launch comes up and registers the session the claim records, which holds
		// nothing yet: the publish finds no holder, and the row waits. A message to the role's
		// launch is published only once that launch registered its session (deliverHeld).
		sup.deps.Conns.(*fake.Conns).Register(mustClaimToken(t, "LEGION-208", claim.RoleImplementer), fake.NewConn())
		comesUp(t, machine, false)
		drainAt(t, runner, 2*time.Minute, "the row's second attempt")
		if attempts, delivered := publisher.snapshot(); attempts != 1 || len(delivered) != 0 || outboxRows(t, pool) != 1 {
			t.Fatalf("the second attempt made %d publishes, delivered %v and left %d rows; want one refused publish and the row waiting",
				attempts, delivered, outboxRows(t, pool))
		}

		publisher.setAbsent()
		publisher.holdBy(func() string { return machine.View().Claim.Session })
		drainAt(t, runner, 10*time.Minute, "the row's attempt once the session holds the role")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != ask.Message("LEGION-208", "acme/widgets") ||
			delivered[0].key != record.OutboxKey(id) || delivered[0].keep {
			t.Fatalf("delivered %+v, want the ask once to %s under its row's key", delivered, topic)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the delivered row finished", left)
		}
		if lines := loggedLines(t, logs.String(), mergeForwardDelivered); len(lines) != 1 || lines[0]["step"] != string(record.MergeForwardAsk) ||
			lines[0]["role"] != string(claim.RoleImplementer) || lines[0]["head"] != "sha-1" {
			t.Fatalf("the row logged %v, want one delivery of the ask of sha-1 to the implementer", lines)
		}
	})

	landed := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen,
		AskedAt: time.Now(), Landed: "sha-2"}
	hold := record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardHold, Head: "sha-1", Base: "main",
		Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	for _, tc := range []struct {
		name    string
		state   record.PullRequestState
		asked   *record.MergeForward
		message record.MergeForwardMessage
		why     string
	}{
		{name: "an ask of another head ends undelivered", asked: &record.MergeForward{Head: "sha-2", Base: "main", Phase: phase.Testing,
			Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}, message: ask, why: "of head sha-2"},
		{name: "an ask the workflow dropped ends undelivered", message: ask, why: "no merge forward"},
		// Role-message rows run in no order of the issue's: a hold that reached the tester after
		// its landed would tell it to wait for a head that already came.
		{name: "a hold queued behind the merge's landing ends undelivered", asked: landed, message: hold, why: "landed at head sha-2"},
		{name: "an ask queued behind the merge's landing ends undelivered", asked: landed, message: ask, why: "landed at head sha-2"},
		{name: "an ask of a closed pull request ends undelivered", state: record.PullRequestClosed, asked: asked, message: ask,
			why: "the pull request is closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := record.PullRequestOpen
			if tc.state != "" {
				state = tc.state
			}
			publisher := &holderPublisher{}
			runner, _, pool, logs := mergeForwardRunnerIn(t, publisher, state, tc.asked)
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.message, time.Now().Add(-time.Minute)))
			drainAt(t, runner, 0, "the row's attempt")
			if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
				t.Fatalf("the row made %d publishes and %d rows are left, want the row finished with nothing published", attempts, outboxRows(t, pool))
			}
			if lines := loggedLines(t, logs.String(), mergeForwardLeftLine); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["why"]), tc.why) {
				t.Fatalf("the row logged %v, want one line naming %q", lines, tc.why)
			}
		})
	}

	t.Run("a landed queued behind the merge's landing is told to the tester", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunner(t, publisher, landed)
		launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
		told := record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Testing, PullRequest: 86}
		tester := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", told, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != tester || delivered[0].message != told.Message("LEGION-208", "acme/widgets") ||
			delivered[0].key != record.OutboxKey(id) || delivered[0].keep {
			t.Fatalf("delivered %+v, want the landed once to %s under its row's key", delivered, tester)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the delivered row finished", left)
		}
		if lines := loggedLines(t, logs.String(), mergeForwardDelivered); len(lines) != 1 || lines[0]["step"] != string(record.MergeForwardLanded) ||
			lines[0]["role"] != string(claim.RoleTester) || lines[0]["head"] != "sha-1" {
			t.Fatalf("the row logged %v, want one delivery of the landed of sha-1 to the tester", lines)
		}
	})

	// A stored review row is delivered as written: its paired merger task waits for that review's
	// approval, though nothing queues a review (record.MergeForwardReview).
	t.Run("a queued review is told to the reviewer", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, _ := mergeForwardRunner(t, publisher, landed)
		launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleReviewer)
		review := record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardReview, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Testing, PullRequest: 86}
		reviewer := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleReviewer))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", review, time.Now().Add(-time.Minute)))

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != reviewer || delivered[0].message != review.Message("LEGION-208", "acme/widgets") {
			t.Fatalf("delivered %+v, want the review once to %s", delivered, reviewer)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the delivered row finished", left)
		}
	})

	// The merger's landed in merging tells it to merge the new head once the checks the repository
	// requires pass, and to wait for no approval: a forward merge after the reviewer's approval needs
	// no new review.
	t.Run("a landed to the merger in merging waits for no approval", func(t *testing.T) {
		publisher := &holderPublisher{}
		asked := *landed
		asked.Phase = phase.Merging
		// The issue stands in merging, since a message to the merger once the issue left merging
		// ends with nothing published (cybermonklabs/legion#4979).
		runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Merging, "retro", record.PullRequestOpen, &asked)
		launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleMerger)
		told := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Merging, PullRequest: 86}
		merger := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleMerger))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", told, time.Now().Add(-time.Minute)))

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != merger {
			t.Fatalf("delivered %+v, want the landed once to %s", delivered, merger)
		}
		const merge = "at head sha-2 once the checks that the repository requires pass. It needs no new review."
		if said := delivered[0].message; !strings.Contains(said, merge) || strings.Contains(said, "approval") {
			t.Fatalf("the merger was told %q, want it to merge %s with no wait for an approval", said, merge)
		}
	})

	t.Run("a retired implementer is not told", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunner(t, publisher, asked)
		if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer),
			Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateRetired}, ""); err != nil {
			t.Fatalf("create the retired implementer: %v", err)
		}
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
		drainAt(t, runner, 0, "the row's attempt")
		if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
			t.Fatalf("the row made %d publishes and %d rows are left, want the row finished with nothing published", attempts, outboxRows(t, pool))
		}
		if lines := loggedLines(t, logs.String(), mergeForwardEnded); len(lines) != 1 || lines[0]["state"] != string(supervise.StateRetired) {
			t.Fatalf("the row logged %v, want one line naming the retired claim", lines)
		}
	})
}

// A merge forward's hold or landed to a role of the deployment, queued by the daemon before a
// restart whose settings no longer define that role, ends undelivered at the restarted daemon's
// attempt, its released claim not woken: the boot stopped that role's task (the workflow's
// stopLostRoles), so the message is no work of the issue's, and its wake would resume a claim
// whose launch then fails for want of the role (specs' rolePromptPaths). The outbox judges the row
// by the deployment its daemon's running engine holds (attach, workflow.Engine.Deployment), which
// this release does not yet take from the settings (workflow.Config.Deployment), so the test sets
// the outbox's deployment by hand to the one the settings after the restart define
// (config.Config.Deployment); the row is in the store from before the restart. The control is the
// same row under the deployment the settings before the restart define, which holds the role: its
// attempt wakes the released claim, as every held message does.
func TestAMergeForwardMessageQueuedBeforeARestartThatDroppedItsRoleEndsUndelivered(t *testing.T) {
	t.Parallel()
	roles := deploymentRoles(t)
	withoutChecker := slices.DeleteFunc(slices.Clone(roles), func(role config.Role) bool { return role.Name == deploymentChecker })
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Step, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	landed := *asked
	landed.Landed = "sha-2"
	hold := record.MergeForwardMessage{Role: deploymentChecker, Step: record.MergeForwardHold, Head: "sha-1", Base: "main",
		Phase: phase.Step, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	told := record.MergeForwardMessage{Role: deploymentChecker, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
		Base: "main", Phase: phase.Step, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	for _, tc := range []struct {
		name      string
		roles     []config.Role
		asked     *record.MergeForward
		message   record.MergeForwardMessage
		delivered bool
	}{
		{name: "a hold to the checker the restart dropped ends undelivered", roles: withoutChecker, asked: asked, message: hold},
		{name: "a landed to the checker the restart dropped ends undelivered", roles: withoutChecker, asked: &landed, message: told},
		{name: "control: a hold to the checker the deployment defines wakes it", roles: roles, asked: asked, message: hold, delivered: true},
		{name: "control: a landed to the checker the deployment defines wakes it", roles: roles, asked: &landed, message: told, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			logs := &syncBuffer{}
			publisher := &holderPublisher{}
			runner, _, pool := runnerIn(t, phase.Step, "in_progress", publisher, slog.New(slog.NewJSONHandler(logs, nil)))
			runner.deployment = config.Config{Roles: tc.roles}.Deployment()
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return runner.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208",
					Repo: "acme/widgets", Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: time.Now(),
					Failing: []string{}, CheckRuns: []record.AttemptRun{}, Base: "main", MergeForward: tc.asked})
			}); err != nil {
				t.Fatalf("seed the pull request: %v", err)
			}
			// The claim's row is in the store the runner reads, since a delivery wake takes nothing
			// for a claim the record holds no row of (store.Store.TakeDeliveryWake).
			machine := recordedReleasedClaim(t, runner, deploymentChecker)
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.message, time.Now().Add(-time.Minute)))

			drainAt(t, runner, 0, "the row's attempt")
			attempts, _ := publisher.snapshot()
			woken := !machine.Claim().Released()
			if !tc.delivered {
				if attempts != 0 || outboxRows(t, pool) != 0 || woken {
					t.Fatalf("the row made %d publishes, left %d rows and woke the checker: %t; want the row finished with nothing published and the checker still released",
						attempts, outboxRows(t, pool), woken)
				}
				const why = "the deployment no longer defines the role checker"
				if lines := loggedLines(t, logs.String(), mergeForwardLeftLine); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["why"]), why) {
					t.Fatalf("the row logged %v, want one line naming %q", lines, why)
				}
				return
			}
			if !woken || outboxRows(t, pool) != 1 {
				t.Fatalf("the row woke the checker: %t and left %d rows, want the checker woken and the row waiting for its pod", woken, outboxRows(t, pool))
			}
		})
	}
}

// In merging the merge forward is the merger's (cybermonklabs/legion#4979): its ask is published
// on the merger's own topic under the row's key. Once the issue has moved back out of merging, a
// message to the merger still queued ends with nothing published: the phase the issue moved to
// works the workspace now.
func TestAMergeForwardAskInMergingGoesToTheMerger(t *testing.T) {
	t.Parallel()
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
		Why: record.ConflictMergeNext, AskedAt: time.Now()}
	toMerger := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Merging, PullRequest: 86, Why: record.ConflictMergeNext}

	t.Run("the merger's ask is told to the merger", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunnerAt(t, publisher, phase.Merging, "retro", record.PullRequestOpen, asked)
		launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleMerger)
		merger := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleMerger))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", toMerger, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != merger || delivered[0].message != toMerger.Message("LEGION-208", "acme/widgets") ||
			delivered[0].key != record.OutboxKey(id) || delivered[0].keep {
			t.Fatalf("delivered %+v, want the ask once to %s under its row's key", delivered, merger)
		}
		if lines := loggedLines(t, logs.String(), mergeForwardDelivered); len(lines) != 1 || lines[0]["step"] != string(record.MergeForwardAsk) ||
			lines[0]["role"] != string(claim.RoleMerger) || lines[0]["head"] != "sha-1" {
			t.Fatalf("the row logged %v, want one delivery of the ask of sha-1 to the merger", lines)
		}
	})

	t.Run("the merger's ask once the issue moved back to retro ends undelivered", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, _, pool, logs := mergeForwardRunnerAt(t, publisher, phase.Retro, "retro", record.PullRequestOpen, asked)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", toMerger, time.Now().Add(-time.Minute)))
		drainAt(t, runner, 0, "the row's attempt")
		if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRows(t, pool) != 0 {
			t.Fatalf("the row made %d publishes and %d rows are left, want the row finished with nothing published", attempts, outboxRows(t, pool))
		}
		if lines := loggedLines(t, logs.String(), mergeForwardLeftLine); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["why"]), "no longer stands in merging") {
			t.Fatalf("the row logged %v, want one line naming the issue's move out of merging", lines)
		}
	})
}

// A merge forward a fix of the task took as its own (record.MergeForward.Fix) is the fix's work, so
// every ordinary message of that ask still queued ends with nothing published: the ask to the
// implementer and the hold of the tester queued before the fix took it, and a landed or a review
// queued once it landed. The control, kept: each same row of an ask no fix took is published once,
// to its role's launched claim, whose session the listener names as the role's holder: a row with no
// session to hold the role waits for one, and an ask whose delivery reached no launch is sent again
// to the claim's launch (workflow.MergeForwardAskEnded), which queues a row of its own.
// The test reads the rows, the publishes and the executor's log lines by their fields, never a
// message's words.
func TestAFixOwnedMergeForwardMessageEndsUndelivered(t *testing.T) {
	t.Parallel()
	owner := &record.MergeForwardFix{Generation: 1, Task: "a", Number: 1}
	unlanded := record.MergeForward{Head: "sha-1", Base: "main", Role: claim.RoleImplementer, Phase: phase.Testing,
		Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	landed := unlanded
	landed.Landed = "sha-2"
	for _, tc := range []struct {
		name    string
		asked   record.MergeForward
		message record.MergeForwardMessage
	}{
		{name: "the ask", asked: unlanded, message: record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk,
			Head: "sha-1", Base: "main", Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}},
		{name: "the hold", asked: unlanded, message: record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardHold,
			Head: "sha-1", Base: "main", Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}},
		{name: "the landed", asked: landed, message: record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardLanded,
			Head: "sha-1", Landed: "sha-2", Base: "main", Phase: phase.Testing, PullRequest: 86}},
		{name: "the review", asked: landed, message: record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardReview,
			Head: "sha-1", Landed: "sha-2", Base: "main", Phase: phase.Testing, PullRequest: 86}},
	} {
		for _, owned := range []bool{true, false} {
			name := tc.name + " of a fix's own merge ends undelivered"
			if !owned {
				name = "control: " + tc.name + " of a merge no fix took is published"
			}
			t.Run(name, func(t *testing.T) {
				asked := tc.asked
				if owned {
					asked.Fix = owner
				}
				publisher := &holderPublisher{}
				runner, sup, pool, logs := mergeForwardRunner(t, publisher, &asked)
				if !owned {
					session := "ses-" + string(tc.message.Role)
					launchedClaimAs(t, sup, "LEGION-208", "LEGION-208", tc.message.Role, session)
					publisher.holdBy(func() string { return session })
				}
				enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.message, time.Now().Add(-time.Minute)))
				drainAt(t, runner, 0, "the row's attempt")
				attempts, delivered := publisher.snapshot()
				if left := outboxRows(t, pool); left != 0 {
					t.Fatalf("outbox rows left = %d, want the row finished", left)
				}
				leftLines, deliveredLines := loggedLines(t, logs.String(), mergeForwardLeftLine), loggedLines(t, logs.String(), mergeForwardDelivered)
				if owned {
					if attempts != 0 || len(leftLines) != 1 || leftLines[0]["step"] != string(tc.message.Step) || len(deliveredLines) != 0 {
						t.Fatalf("the row made %d publishes and logged %v finished and %v delivered, want it finished with nothing published",
							attempts, leftLines, deliveredLines)
					}
					return
				}
				if len(delivered) != 1 || len(leftLines) != 0 || len(deliveredLines) != 1 || deliveredLines[0]["step"] != string(tc.message.Step) {
					t.Fatalf("delivered %+v and logged %v finished and %v delivered, want the row published once", delivered, leftLines, deliveredLines)
				}
			})
		}
	}
}
