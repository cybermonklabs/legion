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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The log lines of the merge-forward executor (mergeForwardMessage) these tests read.
const (
	mergeForwardDelivered = "outbox merge-forward message delivered"
	mergeForwardLeftLine  = "outbox merge-forward message finished undelivered: the workflow no longer delivers it"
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
// brings the implementer to the merge: its row is published to the role's own topic under the
// row's key, and Envoy keeps one copy for that role's next holder. The row is not credited or
// finished until the launch takes it. An ask or hold whose workflow rule no longer holds before the
// first attempt is not published; a landed message still reaches its role. A failed recipient's
// message goes to the issue and alert.
func TestAMergeForwardMessageWaitsForItsRoleAndEndsWithItsAsk(t *testing.T) {
	t.Parallel()
	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Testing, PullRequest: 86, Why: record.ConflictCheckNotGreen}
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Testing, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))

	t.Run("an implementer is waited for, and told once its session holds the role", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, logs := mergeForwardRunner(t, publisher, asked)
		// The launch's ready is applied as the daemon applies it (workflowRuntime.terminal): it
		// marks the launch ready in the store, which is what lets a take of a kept copy credit that
		// launch (creditNoticeTake), and the workflow sends the ask again at a launch only where no
		// row of it is queued (askAgainAtLaunch). The row is queued before the launch is ready, as an
		// ask raised during a launch is.
		engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
		sup.OnDurableState((&workflowRuntime{pool: pool, records: runner.records, handlers: []intake.Handler{engine}, log: quietLogger()}).terminal)
		publisher.setAbsent(topic)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)
		key := rowKey(t, pool, id)
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleImplementer)

		drainAt(t, runner, 0, "the row's first attempt")
		// The listener names no holder yet: the core's tries are refused or kept for the role's
		// next holder, nothing is stored, and the row waits.
		if attempts, stored := publisher.snapshot(); attempts == 0 || len(stored) != 0 || mergeForwardRowID(t, pool) != id {
			t.Fatalf("the first attempt made %d publishes and stored %+v, want unstored tries and the original row %d still owed",
				attempts, stored, id)
		}

		publisher.setAbsent()
		held := runner.supervisedClaim(token).Claim
		if held.Session == "" {
			t.Fatalf("the launched implementer records no session")
		}
		publisher.holdBy(func() string { return held.Session })
		drainAt(t, runner, 10*time.Minute, "the session holds the role but has not taken the ask")
		if mergeForwardRowID(t, pool) != id {
			t.Fatalf("the original ask row %d did not wait for its take", id)
		}
		// The session takes the one copy the ask reached it by: the copy Envoy kept for it, or the
		// one the core stored once the session held the role.
		tries, delivered := publisher.snapshot()
		copies := append(publisher.keptCopies(), delivered...)
		if len(copies) != 1 || copies[0].key != key || copies[0].topic != topic {
			t.Fatalf("once the session holds the role the ask reached it as %+v, want one copy under %q", copies, key)
		}
		// The launch's own session takes it, so the take credits that launch and ends the row.
		reportNoticeTakenBy(t, runner, copies[0], held, runner.now())
		runNoticeRuntime(t, runner)
		drainAt(t, runner, 20*time.Minute, "a later pass after the take")
		if attempts, after := publisher.snapshot(); attempts != tries || outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward) != 0 {
			var readyMarks int
			if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = $1 and event_id = $2`,
				terminalSource, terminalEventID(held, supervise.StateReady)).Scan(&readyMarks); err != nil {
				t.Fatalf("read the launch's ready mark: %v", err)
			}
			t.Fatalf("after the take there were %d publish attempts (%d before it; stored %+v, kept %+v) or the ask is still queued (%d rows: %q); "+
				"the outbox asked again %v; the store holds %d ready marks of launch %d; want no further publish and no ask row",
				attempts, tries, after, publisher.keptCopies(), outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward), standingRows(t, pool),
				loggedLines(t, logs.String(), "outbox merge-forward ask sent again, to a launch its row did not reach"), readyMarks, held.Generation)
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
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleTester)
		publisher.holdBy(func() string { return runner.supervisedClaim(token).Session })
		told := record.MergeForwardMessage{Role: claim.RoleTester, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Testing, PullRequest: 86}
		tester := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", told, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)
		key := rowKey(t, pool, id)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != tester || delivered[0].message != told.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) ||
			delivered[0].key != key || !delivered[0].keep || delivered[0].holder != "ses-tester" {
			t.Fatalf("stored %+v, want the landed once for ses-tester on %s under its row's key", delivered, tester)
		}
		if _, found := outboxRowOf(t, pool, id); !found {
			t.Fatalf("storage finished landed row %d before its take", id)
		}
		sessionsTakeDelivered(t, runner, delivered, runner.now())
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			t.Fatalf("the landed was published %d times, want one", attempts)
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
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleReviewer)
		publisher.holdBy(func() string { return runner.supervisedClaim(token).Session })
		review := record.MergeForwardMessage{Role: claim.RoleReviewer, Step: record.MergeForwardReview, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Testing, PullRequest: 86}
		reviewer := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleReviewer))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", review, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)
		key := rowKey(t, pool, id)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != reviewer || delivered[0].message != review.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, true) ||
			delivered[0].key != key || delivered[0].holder != "ses-reviewer" || !delivered[0].keep {
			t.Fatalf("delivered %+v, want the review once to %s", delivered, reviewer)
		}
		sessionsTakeDelivered(t, runner, delivered, runner.now())
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			t.Fatalf("the review was published %d times, want one", attempts)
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
		token := launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleMerger)
		publisher.holdBy(func() string { return runner.supervisedClaim(token).Session })
		told := record.MergeForwardMessage{Role: claim.RoleMerger, Step: record.MergeForwardLanded, Head: "sha-1", Landed: "sha-2",
			Base: "main", Phase: phase.Merging, PullRequest: 86}
		merger := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleMerger))
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", told, time.Now().Add(-time.Minute)))
		id := noticeRowID(t, pool)
		key := rowKey(t, pool, id)

		drainAt(t, runner, 0, "the row's attempt")
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != merger || delivered[0].message != told.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false) ||
			delivered[0].key != key || delivered[0].holder != "ses-merger" || !delivered[0].keep {
			t.Fatalf("delivered %+v, want the landed once to %s", delivered, merger)
		}
		sessionsTakeDelivered(t, runner, delivered, runner.now())
		if attempts, _ := publisher.snapshot(); attempts != 1 || outboxRows(t, pool) != 0 {
			t.Fatalf("after the merger's take: %d publishes and %d rows, want one publish and no row", attempts, outboxRows(t, pool))
		}
	})

	t.Run("a failed implementer is not told", func(t *testing.T) {
		publisher := &holderPublisher{}
		runner, sup, pool, _ := mergeForwardRunner(t, publisher, asked)
		outputs := captureNoticeOutputs(t, runner)
		machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer),
			Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateFailed}, "")
		if err != nil {
			t.Fatalf("create the failed implementer: %v", err)
		}
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", ask, time.Now().Add(-time.Minute)))
		drainAt(t, runner, 0, "the row's attempt")
		if attempts, _ := publisher.snapshot(); attempts != 0 || outboxRowsOfKind(t, pool, "LEGION-208", record.OutboxKindMergeForward) != 0 {
			t.Fatalf("the retired claim's row made %d publishes or still stands; want no role publish and the row finished", attempts)
		}
		posts := outputs.requireCount(t, "LEGION-208", 1)
		want := ask.MessageOf("LEGION-208", record.PullRequest{Repo: "acme/widgets"}, false)
		if !strings.Contains(posts[0], want) || machine.Claim().State != supervise.StateFailed || recordedSentLaunch(t, pool) != 0 {
			t.Fatalf("the failed implementer's ask got credit, started the claim, or is missing from the issue message: %q", posts)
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
					sessionsTakeDelivered(t, runner, delivered, runner.now())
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
// attempt, its suspended claim left suspended: the boot stopped that role's task (the workflow's
// stopLostRoles), so the message is no work of the issue's. The restarted daemon's outbox is built
// with the deployment its settings read (attach), which is what the restart changes here; the row
// is in the store from before it. The control is the same row under the deployment of the daemon
// before the restart, which defines the role: its attempt publishes to the role, which no session
// holds, and the row waits for one, as every held message does.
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
		name    string
		roles   []config.Role
		asked   *record.MergeForward
		message record.MergeForwardMessage
		waits   bool
	}{
		{name: "a hold to the checker the restart dropped ends undelivered", roles: withoutChecker, asked: asked, message: hold},
		{name: "a landed to the checker the restart dropped ends undelivered", roles: withoutChecker, asked: &landed, message: told},
		{name: "control: a hold to the checker the deployment defines waits for its role", roles: roles, asked: asked, message: hold, waits: true},
		{name: "control: a landed to the checker the deployment defines waits for its role", roles: roles, asked: &landed, message: told, waits: true},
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
			machine := recordedQueuedClaim(t, runner, deploymentChecker)
			publisher.setAbsent(notify.RoleTopicPrefix + string(machine.Claim().Token))
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", tc.message, time.Now().Add(-time.Minute)))

			drainAt(t, runner, 0, "the row's attempt")
			attempts, _ := publisher.snapshot()
			still := machine.Claim()
			if still.State != supervise.StateQueued {
				t.Fatalf("the row left the checker %s, want it still queued: the message queues its start and does not run it", still.State)
			}
			if !tc.waits {
				if attempts != 0 || outboxRows(t, pool) != 0 {
					t.Fatalf("the row made %d publishes and left %d rows; want the row finished with nothing published",
						attempts, outboxRows(t, pool))
				}
				const why = "the deployment no longer defines the role checker"
				if lines := loggedLines(t, logs.String(), mergeForwardLeftLine); len(lines) != 1 || !strings.Contains(fmt.Sprint(lines[0]["why"]), why) {
					t.Fatalf("the row logged %v, want one line naming %q", lines, why)
				}
				return
			}
			// The notice core starts a role whose session ended: the row publishes once and waits,
			// beside the one start it queued for the checker (startSessionEnded).
			if starts := startRequestsOf(t, pool, "LEGION-208"); attempts != 1 || outboxRows(t, pool) != 2 || len(starts) != 1 {
				t.Fatalf("the row made %d publishes, left %d rows and queued starts %+v, want one publish, the row waiting for the role and one start of it",
					attempts, outboxRows(t, pool), starts)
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
			delivered[0].key != key || !delivered[0].keep {
			t.Fatalf("delivered %+v, want the ask once to %s under its row's key", delivered, merger)
		}
		sessionsTakeDelivered(t, runner, delivered, runner.now())
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("after the merger's take %d rows remain, want none", left)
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
