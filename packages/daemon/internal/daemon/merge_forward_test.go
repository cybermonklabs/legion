package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	mergeForwardDelivered = "outbox merge-forward message delivered"
	mergeForwardLeftLine  = "outbox merge-forward message finished undelivered: the workflow no longer delivers it"
	mergeForwardEnded     = "outbox merge-forward message finished undelivered: the role's claim has failed or retired"
)

func mergeForwardRunner(t *testing.T, publisher outboxNotices, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerIn(t, publisher, record.PullRequestOpen, asked)
}

func mergeForwardRunnerIn(t *testing.T, publisher outboxNotices, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerAt(t, publisher, phase.Testing, "testing", state, asked)
}

func mergeForwardRunnerAt(t *testing.T, publisher outboxNotices, at phase.Phase, status string, state record.PullRequestState, asked *record.MergeForward) (*outbox, *supervisor, *store.Pool, *syncBuffer) {
	t.Helper()
	return mergeForwardRunnerOn(t, isolatedOutboxPool(t), record.NewStore(), publisher, at, status, state, asked)
}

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
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil || claim.IsBuiltin(role) {
			return err
		}
		return records.PutPlanRoles(ctx, tx, "LEGION-208", 1, 1, []record.PlanRole{{Issue: "LEGION-208", Generation: 1, PlanVersion: 1,
			Role: string(role), Type: typ, Prompt: "# " + string(role)}})
	}); err != nil {
		t.Fatalf("seed the plan `implementer %s` of LEGION-208: %v", role, err)
	}
	return mergeForwardRunnerOn(t, pool, records, publisher, phase.Step, "in_progress", record.PullRequestOpen, asked)
}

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

	t.Run("a landed to the merger in merging reaches the merger", func(t *testing.T) {
		publisher := &holderPublisher{}
		asked := *landed
		asked.Phase = phase.Merging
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

func TestMergeForwardMessagesUseTheReviewPolicyOfTheirRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		role    claim.Role
		planned planwords.Type
		reviews bool
	}{
		{name: "the plan's review role", role: "critic", planned: planwords.TypeReview, reviews: true},
		{name: "the plan's testing role", role: "checker", planned: planwords.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			planned, typ := map[claim.Role]planwords.Type{tc.role: tc.planned}, tc.planned
			for _, step := range []record.MergeForwardStep{record.MergeForwardHold, record.MergeForwardLanded} {
				t.Run(string(step), func(t *testing.T) {
					t.Parallel()
					deployment, planRole := planRolesFixture("LEGION-208", planned, nil)
					asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Step,
						Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
					payload := record.MergeForwardMessage{Role: tc.role, Step: step, Head: asked.Head, Base: asked.Base,
						Phase: phase.Step, PullRequest: 86, Why: asked.Why}
					if step == record.MergeForwardLanded {
						asked.Landed, payload.Landed = "sha-2", "sha-2"
					}
					publisher := &holderPublisher{}
					runner, sup, pool, _ := mergeForwardRunnerAtStep(t, publisher, tc.role, typ, asked)
					sup.deps.RoleCommits = roleCommits(deployment, planRole)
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

func TestLinkedMergeForwardNamesItsOwnCheckoutWithoutMovingTheTaskPull(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	const head = "linked-head"
	const branch = "topic/prerequisite"
	for _, tc := range []struct {
		name, repo string
		unlink     bool
		refuse     bool
		retarget   bool
	}{
		{name: "same repository, different branch", repo: "acme/widgets"},
		{name: "different repository", repo: "acme/gadgets"},
		{name: "link removed before delivery", repo: "acme/widgets", unlink: true},
		{name: "foreign link removed before delivery", repo: "acme/gadgets", unlink: true},
		{name: "link refused before delivery", repo: "acme/widgets", refuse: true},
		{name: "linked base changed before delivery", repo: "acme/gadgets", retarget: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher := &holderPublisher{}
			runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Implementing, "in_progress", record.PullRequestOpen, nil)
			launchedClaim(t, sup, key, key, claim.RoleImplementer)
			ctx := t.Context()
			asked := &record.MergeForward{Head: head, Base: "main", Phase: phase.Implementing, Role: claim.RoleImplementer,
				Own: true, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
			var before *record.PullRequest
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				before, err = runner.records.PullRequestByNumber(ctx, tx, "acme/widgets", 86)
				if err != nil {
					return err
				}
				if err := runner.records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{
					Issue: key, Repo: tc.repo, Number: 87,
				}}); err != nil {
					return err
				}
				return runner.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: tc.repo, Number: 87,
					Branch: branch, Base: "main", HeadSHA: head, State: record.PullRequestOpen, MergeForward: asked})
			}); err != nil || before == nil {
				t.Fatalf("seed linked target and read own pull request: %+v, %v", before, err)
			}
			ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: head, Base: "main",
				Phase: phase.Implementing, Repo: tc.repo, PullRequest: 87, Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}}
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, key, ask, time.Now().Add(-time.Minute)))
			if tc.unlink {
				runtime := &workflowRuntime{pool: pool, records: runner.records}
				engine := workflow.New(runner.records, workflow.Config{Project: "LEGION"}, runner.log, runtime.workflowCore)
				fact := intake.DispatchIssue{Key: key, Seq: 6, Type: "issue.updated", Status: "in_progress", LinksKnown: true}
				if result, err := intake.ApplyFact(ctx, pool, "dispatch", "link-removed", fact, engine); err != nil || result.Refusal != nil {
					t.Fatalf("apply the unlink: %+v, %v", result.Refusal, err)
				}
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				pr, err := runner.records.PullRequestByNumber(ctx, tx, tc.repo, 87)
				if err != nil {
					return err
				}
				switch {
				case tc.unlink:
					if pr != nil {
						t.Fatal("unlink kept the pull request row on a branch the issue does not hold")
					}
				case pr == nil || !pr.Linked:
					t.Fatal("the pull request row was never linked")
				case tc.refuse:
					return runner.records.SetPullRequestLinkRefused(ctx, tx, tc.repo, 87, record.LinkRefusedUnreadable)
				case tc.retarget:
					pr.Base = "release"
					return runner.records.PutPullRequest(ctx, tx, *pr)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			drainAt(t, runner, 0, "the linked conflict notice")
			_, delivered := publisher.snapshot()
			if tc.unlink || tc.refuse || tc.retarget {
				var pending int
				if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
					key, string(record.OutboxKindMergeForward)).Scan(&pending); err != nil {
					t.Fatal(err)
				}
				if len(delivered) != 0 || pending != 0 {
					t.Errorf("the stale notice delivered %+v and left %d merge-forward rows", delivered, pending)
				}
			} else {
				if len(delivered) != 1 {
					t.Fatalf("the current linked notice delivered %+v, want one", delivered)
				}
				msg := delivered[0].message
				for _, want := range []string{tc.repo + "#87", "use a checkout of " + tc.repo + ` on branch "` + branch + `" at head ` + head,
					`Merge main from that repository into "` + branch + `"`, `push only "` + branch + `" to ` + tc.repo,
					"no matching checkout", "Write no handoff"} {
					if !strings.Contains(msg, want) {
						t.Errorf("linked message omits %q: %s", want, msg)
					}
				}
				for _, wrong := range []string{"$LEGION_WORKSPACE", "push the issue branch", "legion/" + key} {
					if strings.Contains(msg, wrong) {
						t.Errorf("linked message targets the implementing task's checkout via %q: %s", wrong, msg)
					}
				}
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				own, err := runner.records.PullRequestByNumber(ctx, tx, "acme/widgets", 86)
				if err == nil && !reflect.DeepEqual(own, before) {
					t.Errorf("the task's own pull request changed from %+v to %+v", before, own)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if issue := readIssue(t, pool, key); issue.Phase != phase.Implementing {
				t.Errorf("the issue moved to %s", issue.Phase)
			}
		})
	}
}

func TestMergeForwardStillTellsTheOwnPullOnANonstandardBranch(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	asked := &record.MergeForward{Head: "sha-1", Base: "main", Phase: phase.Implementing,
		Role: claim.RoleImplementer, Own: true, Why: record.ConflictCheckNotGreen, AskedAt: time.Now()}
	runner, sup, pool, _ := mergeForwardRunnerAt(t, publisher, phase.Implementing, "in_progress", record.PullRequestOpen, asked)
	const key = "LEGION-208"
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, err := runner.records.PullRequestByNumber(ctx, tx, "acme/widgets", 86)
		if err != nil {
			return err
		}
		pr.Branch = "topic/own"
		return runner.records.PutPullRequest(ctx, tx, *pr)
	}); err != nil {
		t.Fatal(err)
	}
	launchedClaim(t, sup, key, key, claim.RoleImplementer)
	ask := record.MergeForwardMessage{Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: "sha-1", Base: "main",
		Phase: phase.Implementing, Repo: "acme/widgets", PullRequest: 86, Why: record.ConflictCheckNotGreen}
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, key, ask, time.Now().Add(-time.Minute)))
	drainAt(t, runner, 0, "the issue's own pull request")
	_, delivered := publisher.snapshot()
	if len(delivered) != 1 || !strings.Contains(delivered[0].message, "acme/widgets#86") {
		t.Fatalf("the issue's own pull request lost its notice: %+v", delivered)
	}
}
