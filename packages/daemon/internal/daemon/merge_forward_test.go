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
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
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
// (mergeForwardRunnerAt), its pull request #86 open at head sha-1 on main with asked as the merge
// forward the record holds, and a supervisor with no claim on it yet. It drains on the caller's
// goroutine (RunOnce), as hookRunner's does, and logs to the buffer it answers.
func mergeForwardRunner(t *testing.T, publisher outboxNotices, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerIn(t, publisher, record.PullRequestOpen, asked)
}

// mergeForwardRunnerIn is mergeForwardRunner with the pull request recorded in state.
func mergeForwardRunnerIn(t *testing.T, publisher outboxNotices, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerAt(t, publisher, phase.Testing, "testing", state, asked)
}

// mergeForwardRunnerAt is mergeForwardRunnerIn with the issue standing in at with status, a phase
// after implementing. #86 is recorded while the issue stands in implementing, so the implementer's
// open run names it, and the seed at at then ends that run, which keeps it, and starts each later
// run naming it, as newOwedAskRig's move into testing does.
func mergeForwardRunnerAt(t *testing.T, publisher outboxNotices, at phase.Phase, status string, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerOn(t, isolatedOutboxPool(t), record.NewStore(), publisher, at, status, state, asked)
}

// mergeForwardRunnerAtStep is mergeForwardRunnerAt with the issue in step, at the step of role, of
// the type typ, its pull request open. An issue stands at a step only on a plan that names that
// step, so the issue's plan at generation 1 is `implementer role`, its task waiting: the seed in
// implementing places the task at the implementer's step 1, and the seed at step at role's step 2.
func mergeForwardRunnerAtStep(t *testing.T, publisher outboxNotices, role claim.Role, typ planwords.Type, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: "LEGION-208", Generation: 1, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: "plan-artifact", GivenBy: mustClaimToken(t, "LEGION-208", claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: "LEGION-208", Generation: 1, Task: "a", PlanVersion: 1, State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: "LEGION-208", Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: planwords.TypeImplementation},
			{Issue: "LEGION-208", Generation: 1, Task: "a", Position: 2, Role: string(role), Type: typ},
		}
		return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the plan `implementer %s` of LEGION-208: %v", role, err)
	}
	return mergeForwardRunnerOn(t, pool, records, publisher, phase.Step, "in_progress", record.PullRequestOpen, asked)
}

// mergeForwardRunnerOn is mergeForwardRunnerAt over pool and records, which hold the issue's plan
// at generation 1 where its caller wrote one first.
func mergeForwardRunnerOn(t *testing.T, pool *store.Pool, records record.Store, publisher outboxNotices, at phase.Phase, status string, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	ctx := context.Background()
	logs := &syncBuffer{}
	runner, sup := runnerOn(t, pool, records, phase.Implementing, "in_progress", publisher, slog.New(slog.NewJSONHandler(logs, nil)))
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPullRequest(ctx, tx, record.PullRequest{State: state, Issue: "LEGION-208", Repo: "acme/widgets",
			Number: 86, Branch: "legion/LEGION-208", HeadSHA: "sha-1", HeadUpdatedAt: time.Now(), Failing: []string{},
			CheckRuns: []record.AttemptRun{}, Base: "main", MergeForward: asked})
	}); err != nil {
		t.Fatalf("seed the pull request and LEGION-208 in %s: %v", at, err)
	}
	issue := readIssue(t, pool, "LEGION-208")
	issue.Phase, issue.Status = at, status
	putOutboxIssue(t, pool, runner.records, *issue)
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
		key := rowKey(t, pool, id)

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
		if len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) ||
			delivered[0].key != key || delivered[0].keep {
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
		key := rowKey(t, pool, id)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != tester || delivered[0].message != told.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) ||
			delivered[0].key != key || delivered[0].keep {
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
		if len(delivered) != 1 || delivered[0].topic != reviewer || delivered[0].message != review.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, true) {
			t.Fatalf("delivered %+v, want the review once to %s", delivered, reviewer)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the delivered row finished", left)
		}
	})

	// The merger's landed in merging is delivered once to the merger's own role topic, as the
	// message composes it.
	t.Run("a landed to the merger in merging reaches the merger", func(t *testing.T) {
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
		if len(delivered) != 1 || delivered[0].topic != merger || delivered[0].message != told.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) {
			t.Fatalf("delivered %+v, want the landed once to %s", delivered, merger)
		}
	})

	t.Run("a retired implementer is not told", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunner(t, publisher, asked)
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer),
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

// The outbox composes each hold and landed message with its role's review policy, read for the
// row's issue (supervise.Deps.RoleCommits): the deployment's type of the role, and, where the
// issue's plan defines the role, the plan's type over the deployment's. A review role is told that
// its process starts again at the new head, and every other role is told as a writer is.
func TestMergeForwardMessagesUseTheReviewPolicyOfTheirRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		role              claim.Role
		deployed, planned planwords.Type
		reviews           bool
	}{
		{name: "the deployment's review role", role: "critic", deployed: planwords.TypeReview, reviews: true},
		{name: "the deployment's testing role", role: "checker", deployed: planwords.TypeTesting},
		{name: "the plan's review role over the deployment's testing role", role: "critic", deployed: planwords.TypeTesting, planned: planwords.TypeReview, reviews: true},
		{name: "the plan's testing role over the deployment's review role", role: "critic", deployed: planwords.TypeReview, planned: planwords.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The issue stands at the role's step, of the type the role has on the issue.
			planned, typ := map[claim.Role]planwords.Type{}, tc.deployed
			if tc.planned != "" {
				planned[tc.role], typ = tc.planned, tc.planned
			}
			for _, step := range []record.MergeForwardStep{record.MergeForwardHold, record.MergeForwardLanded} {
				t.Run(string(step), func(t *testing.T) {
					t.Parallel()
					deployment, planRole := planRolesFixture("LEGION-208", map[claim.Role]planwords.Type{tc.role: tc.deployed}, planned, nil)
					asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Step,
						Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
					payload := record.MergeForwardMessage{Role: tc.role, Step: step, Head: asked.Head, Base: asked.Base,
						Phase: phase.Step, PullRequest: 86, Why: asked.Why}
					if step == record.MergeForwardLanded {
						asked.Landed, payload.Landed = "sha-2", "sha-2"
					}
					publisher := &holderPublisher{}
					runner, sup, pool, _ := mergeForwardRunnerAtStep(t, publisher, tc.role, typ, asked)
					runner.deployment, sup.deps.RoleCommits = deployment, roleCommits(deployment, planRole)
					token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", tc.role)
					enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", payload, time.Now().Add(-time.Minute)))
					drainAt(t, runner, 0, "the role's merge-forward message")
					_, delivered := publisher.snapshot()
					if len(delivered) != 1 || delivered[0].topic != notify.RoleTopicPrefix+string(token) {
						t.Fatalf("delivered %+v, want one message to %s", delivered, token)
					}
					if want := payload.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, tc.reviews); delivered[0].message != want {
						t.Fatalf("%s's %s message differs from MessageOf with reviews=%t", tc.role, step, tc.reviews)
					}
					if other := payload.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, !tc.reviews); delivered[0].message == other {
						t.Fatalf("%s's %s message equals MessageOf with reviews=%t", tc.role, step, !tc.reviews)
					}
					if left := outboxRows(t, pool); left != 0 {
						t.Fatalf("%d outbox rows remain after delivery, want none", left)
					}
				})
			}
		})
	}
}

// A merge forward's hold or landed to a role of the deployment, queued by the daemon before a
// restart whose settings no longer define that role, ends undelivered at the restarted daemon's
// attempt, its released claim not woken: the boot stopped that role's task (the workflow's
// stopLostRoles), so the message is no work of the issue's, and its wake would resume a claim
// whose launch then fails for want of the role (specs' rolePromptPaths). The restarted daemon's
// outbox is built with the deployment its settings read (attach), which is what the restart
// changes here; the row is in the store from before it. The control is the same row under the
// deployment of the daemon before the restart, which defines the role: its attempt wakes the
// released claim, as every held message does.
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
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			seedCheckerStep(t, pool, records, "LEGION-208", 1)
			runner, _ := runnerOn(t, pool, records, phase.Step, "in_progress", publisher, slog.New(slog.NewJSONHandler(logs, nil)))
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
		key := rowKey(t, pool, id)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != merger || delivered[0].message != toMerger.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) ||
			delivered[0].key != key || delivered[0].keep {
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

func TestScopedMergeForwardDeliveryUsesTheConfirmedEntryOnTheSameLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		entry int64
		sends int
	}{
		{"a later sibling turn cannot publish or earn credit", 3, 0},
		{"the target turn publishes and earns its exact receipt", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			const session = "ses-merger"
			now := time.Now().UTC()
			publisher := &holderPublisher{}
			publisher.holdBy(func() string { return session })
			asked := record.MergeForward{Head: "sha-1", Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
				Why: record.ConflictMergeNext, AskedAt: now, SentLaunch: 7}
			runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Merging, "retro", record.PullRequestOpen, &asked)
			token := mustClaimToken(t, key, claim.RoleMerger)
			place := record.TaskPlace{Kind: record.PlaceMerge}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				runs, err := runner.records.OpenRuns(ctx, tx, []string{key})
				if err != nil {
					return err
				}
				for _, run := range runs {
					if run.Role == claim.RoleMerger {
						if _, _, err := runner.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
							return err
						}
					}
				}
				if _, err := tx.Exec(ctx, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, branch)
					select issue, generation, 'other', plan_version, 'The later sibling.', 'running', 'merge', 'legion/LEGION-208/other'
					from plan_tasks where issue = $1 and generation = 1 and task = $2`, key, planwords.DefaultTask); err != nil {
					return err
				}
				for index, id := range []string{planwords.DefaultTask, "other"} {
					entry := int64(index + 2)
					task := storedTaskID(t, tx, runner.records, key, 1, id)
					if _, err := runner.records.StartRun(ctx, tx, task, place, record.RunStart{
						Claim: token, StartedAt: now, Entry: record.RunEntry{Entry: entry, Task: "Merge " + id},
						Record: func(record.StepRef) record.StepRecord {
							return record.StepRecord{Kind: record.PlaceMerge, Task: id, Role: string(claim.RoleMerger),
								Agent: string(token), Generation: 1, StartedAt: &now}
						},
					}); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			c := supervise.Claim{Token: token, Project: "legion", Issue: key, Tree: key, Role: claim.RoleMerger, State: supervise.StateIdle,
				Generation: 7, ServingGeneration: 1, ServedEntry: tc.entry, GivenEntry: tc.entry,
				Session: session, SessionFile: t.TempDir() + "/session.jsonl"}
			m, err := supervise.NewMachine(sup.ctx, sup.deps, c)
			if err != nil {
				t.Fatal(err)
			}
			sup.mu.Lock()
			sup.add(token, m)
			sup.mu.Unlock()
			target := record.ScopedForwardEntry{Generation: 1, Task: planwords.DefaultTask, Place: place, Entry: 2}
			ask := record.ScopedForwardAsk{Target: target, AskedAt: now, MergeForwardMessage: record.MergeForwardMessage{
				Role: claim.RoleMerger, Step: record.MergeForwardAsk, Phase: phase.Merging, Repo: "acme/widgets", PullRequest: 86,
				Head: "sha-1", Base: "main", Why: record.ConflictMergeNext, SentLaunch: 7,
			}}
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, key, ask, now.Add(-time.Minute)))
			row := claimedRow(t, runner, noticeRowID(t, pool))
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			if attempts, _ := publisher.snapshot(); attempts != tc.sends {
				t.Fatalf("publishes = %d; want %d for serving entry %d", attempts, tc.sends, tc.entry)
			}
			if _, kept := outboxRowOf(t, pool, row.ID); kept {
				t.Fatal("the scoped row did not finish")
			}
			if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := runner.records.PullRequestByNumber(ctx, tx, ask.Repo, ask.PullRequest)
				if err != nil {
					return err
				}
				if pr == nil || pr.MergeForward == nil {
					t.Fatal("the live ask disappeared")
				}
				receipt := pr.MergeForward.ScopedReceipt
				if tc.sends == 0 && receipt != nil || tc.sends == 1 &&
					(receipt == nil || *receipt != (record.ScopedForwardReceipt{Target: target, Recipient: token, Launch: 7})) {
					t.Fatalf("receipt = %+v for serving entry %d", receipt, tc.entry)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
