package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const owedBound = 30 * time.Minute

func owedIdleSince() time.Time { return stepClock.Add(-time.Hour) }

func engineAt(now time.Time) *Engine {
	engine := stepEngine(nil)
	engine.cfg.Clock = func() time.Time { return now }
	engine.cfg.WorkerSilence = owedBound
	return engine
}

func seedIdleOwner(t *testing.T, pool *pgxpool.Pool, key, tree string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, step_at, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, 'architect', 1, 'ses', '/sessions/ses.jsonl', 'idle', $4, 0, 0, 0, 0)`,
		treeRoleToken(t, key, claim.RoleArchitect), tree, key, owedIdleSince()); err != nil {
		t.Fatalf("seed the idle owner of %s: %v", key, err)
	}
}

func dropNotices(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	execSQL(t, pool, `delete from outbox where kind = $1 and issue = $2`, string(record.OutboxKindNotice), key)
}

func ownerSilence(key string, generation uint64) intake.WorkerSilent {
	return intake.WorkerSilent{Issue: key, Role: claim.RoleArchitect, Generation: generation, LastStep: owedIdleSince(), Bound: owedBound}
}

func applyOwned(t *testing.T, pool store.TxPool, engine *Engine, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "supervise", id, fact, engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

func ownerSteps(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return noticesOf(t, pool, key, record.OwnerStepNotice)
}

func acceptingRoot(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Reviewing)
	seedAt(t, pool, root, phase.Reviewing)
	move(t, pool, stepEngine(nil), root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	if told := ownerSteps(t, pool, root.Key); len(told) != 1 {
		t.Fatalf("the move into accepting told %+v, want one owner-step", told)
	}
	dropNotices(t, pool, root.Key)
	return root
}

func TestTheOwnersAcceptanceIsToldOnceAsAnOwnerStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Reviewing)
	seedAt(t, pool, root, phase.Reviewing)
	move(t, pool, stepEngine(nil), root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})

	told := ownerSteps(t, pool, root.Key)
	want := record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
	if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != want || told[0].Phase != phase.Accepting || told[0].Role != "acceptance" {
		t.Fatalf("the move into accepting told %+v, want one owner-step of run %+v in accepting", told, want)
	}
	for _, part := range []string{"Issue: " + root.Key + ".", string(phase.Accepting), "the step test's move"} {
		if !strings.Contains(told[0].Reason, part) {
			t.Fatalf("the owner-step's task is %q, want the task of the acceptance, holding %q", told[0].Reason, part)
		}
	}
	if finished := noticesOf(t, pool, root.Key, "phase-finished"); len(finished) != 1 || finished[0].Role != claim.RoleReviewer {
		t.Fatalf("the move into accepting told the phase-finished notices %+v, want the reviewer's one", finished)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleArchitect); len(starts) != 0 {
		t.Fatalf("the move into accepting queued the architect starts %+v, want none", starts)
	}
}

func TestTheDefaultAcceptanceNoTurnHeardIsToldAgain(t *testing.T) {
	t.Parallel()
	t.Run("the periodic pass tells the acceptance once", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root := acceptingRoot(t, pool)
		seedIdleOwner(t, pool, root.Key, root.Key)
		later := engineAt(stepClock.Add(time.Hour))

		applyOwned(t, pool, later, "owner-silent:1", ownerSilence(root.Key, 1))
		told := ownerSteps(t, pool, root.Key)
		want := record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
		if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != want || !strings.Contains(told[0].Reason, "Resume the existing phase work.") {
			t.Fatalf("the pass told %+v, want the one owner-step of run %+v with the resume task of the acceptance", told, want)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleArchitect); len(starts) != 0 {
			t.Fatalf("the pass queued the architect starts %+v, want none", starts)
		}
		if result := applyOwned(t, pool, later, "owner-silent:1", ownerSilence(root.Key, 1)); !result.Duplicate {
			t.Fatalf("the same silence again = %+v, want a duplicate", result)
		}
		applyOwned(t, pool, later, "owner-silent:2", ownerSilence(root.Key, 1))
		if told := ownerSteps(t, pool, root.Key); len(told) != 1 {
			t.Fatalf("a later pass with the owner-step still queued told %+v, want the one already queued", told)
		}
	})

	t.Run("a run that started within the bound is not told", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root := acceptingRoot(t, pool)
		seedIdleOwner(t, pool, root.Key, root.Key)
		applyOwned(t, pool, engineAt(stepClock.Add(owedBound/2)), "owner-silent:1", ownerSilence(root.Key, 1))
		if told := ownerSteps(t, pool, root.Key); len(told) != 0 {
			t.Fatalf("the pass within the bound of the acceptance's start told %+v, want nothing", told)
		}
	})
}

type finishingStore struct {
	record.Store
	pool store.TxPool
	end  time.Time
}

func (s finishingStore) OwnerStepPending(ctx context.Context, tx pgx.Tx, issue string, step record.NoticeStep) (bool, error) {
	if err := store.Transact(ctx, s.pool, func(ctx context.Context, finish pgx.Tx) error {
		run, ran, err := s.Store.RunOfNotice(ctx, finish, issue, step)
		if err != nil {
			return err
		}
		if !ran {
			return fmt.Errorf("finish the owner-step of %s %+v: no stored run", issue, step)
		}
		return s.Store.MarkOwnerStepEnded(ctx, finish, run.Ref, s.end)
	}); err != nil {
		return false, err
	}
	return s.Store.OwnerStepPending(ctx, tx, issue, step)
}

func TestAFinishBetweenTheOwedReadsTellsTheOwnerNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	seedIdleOwner(t, pool, root.Key, root.Key)
	now := stepClock.Add(time.Hour)
	engine := engineAt(now)
	counted := testpg.ForProject(pool)
	engine.store = finishingStore{Store: engine.store, pool: counted, end: now.Add(-time.Minute)}

	if result := applyOwned(t, counted, engine, "owner-silent:1", ownerSilence(root.Key, 1)); !result.Unspent {
		t.Fatalf("the pass after the finish = %+v, want the fact left unspent", result)
	}
	if told := ownerSteps(t, pool, root.Key); len(told) != 0 {
		t.Fatalf("the pass after the finish told %+v, want nothing", told)
	}
}

func TestAHandOverCatchUpTellsTheOwnersUntoldStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		queued bool
	}{
		{name: "the owner-step reached no session of the launch"},
		{name: "an owner-step of the run is still queued", queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Reviewing)
			seedAt(t, pool, root, phase.Reviewing)
			move(t, pool, stepEngine(nil), root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
			if !tc.queued {
				dropNotices(t, pool, root.Key)
			}
			seedIdleOwner(t, pool, root.Key, root.Key)
			engine := engineAt(stepClock.Add(time.Hour))
			records := record.NewStore()
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: "dispatch://" + root.Key + "/ask/ask-1",
					Decision: record.DecisionAskAnswered, Actor: "user:alice", At: stepClock})
			})
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				return QueueCatchUp(ctx, tx, records, engine.cfg.Steps, *stored, 1, "", stepClock)
			})
			claimed := noticesOf(t, pool, root.Key, "catch-up")
			if len(claimed) != 1 || claimed[0].CatchUp == nil || claimed[0].CatchUp.Kept == nil {
				t.Fatalf("the catch-up before the hand-over is %+v, want one that claims the kept decision", claimed)
			}
			var from int64
			if err := pool.QueryRow(t.Context(), `select id from outbox where kind = $1 and issue = $2 and payload->>'kind' = 'catch-up'`,
				string(record.OutboxKindNotice), root.Key).Scan(&from); err != nil {
				t.Fatalf("read the catch-up's row: %v", err)
			}

			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.HandOverKept(ctx, tx, from, stepClock.Add(time.Hour))
			})
			if caught := noticesOf(t, pool, root.Key, "catch-up"); len(caught) != 1 || caught[0].CatchUp == nil || caught[0].CatchUp.Kept == nil {
				t.Fatalf("the hand-over left the catch-ups %+v, want one that names the kept decision", caught)
			}
			told := ownerSteps(t, pool, root.Key)
			run := record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
			if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != run {
				t.Fatalf("after the hand-over the outbox holds the owner-steps %+v, want exactly one of run %+v", told, run)
			}
			if !tc.queued && !strings.Contains(told[0].Reason, "Resume the existing phase work.") {
				t.Fatalf("the hand-over's owner-step holds %q, want the resume task of the acceptance", told[0].Reason)
			}
		})
	}
}

func TestAParentReturningFromItsChildrenIsToldItsAcceptance(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	parent := cwSeedWaiting(t, pool, cwParent, phase.Accepting)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: cwParent, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + cwParent, HeadSHA: "head", MergeSHA: "merge", Failing: []string{}})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, cwParent)
		if err != nil {
			return err
		}
		return engine.ReturnFromChildren(ctx, tx, *issue)
	})

	if got := issueAt(t, pool, cwParent); got != phase.Accepting {
		t.Fatalf("%s stands at %s after the return, want accepting", cwParent, got)
	}
	told := ownerSteps(t, pool, cwParent)
	if len(told) != 1 || told[0].OwnerStep == nil || told[0].Phase != phase.Accepting {
		t.Fatalf("the return told %+v, want exactly one owner-step in accepting", told)
	}
	if want := parent.ChildrenWait.Task; told[0].Reason != want {
		t.Fatalf("the owner-step's task is %q, want the task the wait held for the acceptance, line for line: %q", told[0].Reason, want)
	}
	for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
		if starts := roleStartsOf(t, pool, cwParent, role); len(starts) != 0 {
			t.Fatalf("the return queued the %s starts %+v, want none", role, starts)
		}
	}
	if waits := noticesOf(t, pool, cwParent, AwaitingChildrenNoticeKind); len(waits) != 1 {
		t.Fatalf("the return told the awaiting-children notices %+v, want the one that says it waits on the sign_off", waits)
	}
}

func acceptingChildPlan(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	const key = "LEGION-209"
	v := record.PlanVersion{Issue: key, Generation: 3, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: 3, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 5}}
	roles := plan.BuiltinRoles()
	var steps []record.PlanStep
	for i, word := range []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"} {
		role, agentKey, _ := strings.Cut(word, ":")
		steps = append(steps, record.PlanStep{Issue: key, Generation: 3, Task: "a", Position: i + 1, Role: role, AgentKey: agentKey, Type: roles[role].Type})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})
}

func failOwner(t *testing.T, pool *pgxpool.Pool, engine *Engine, n int) (starts []record.SuperviseRequest, died []record.Notice) {
	t.Helper()
	applyOwned(t, pool, engine, "owner-failed:"+string(rune('0'+n)),
		intake.ClaimFailed{Issue: "LEGION-209", Role: claim.RoleArchitect, Reason: "the launch failed", Cause: supervise.CauseDied})
	starts = roleStartsOf(t, pool, "LEGION-209", claim.RoleArchitect)
	died = noticesOf(t, pool, "LEGION-209", "worker-died")
	execSQL(t, pool, `delete from outbox where issue = 'LEGION-209' and (kind = $1 or kind = $2)`,
		string(record.OutboxKindSupervise), string(record.OutboxKindNotice))
	return starts, died
}

func failedOwnerChild(t *testing.T, pool *pgxpool.Pool, session string, planned bool) {
	t.Helper()
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	parent := "LEGION-208"
	child := record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: parent, Project: "LEGION",
		Title: "LEGION-209", Parent: &parent, Phase: phase.Accepting, Generation: 3, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	if planned {
		seedIssue(t, pool, child)
		acceptingChildPlan(t, pool)
	}
	seedAt(t, pool, child, phase.Accepting)
	seedChildPR(t, pool, record.PullRequestOpen)
	seedArchitectClaimIn(t, pool, "LEGION-208", "LEGION-209", 1, supervise.StateFailed, "")
	execSQL(t, pool, `update claims set session = $1 where issue = 'LEGION-209' and role = 'architect'`, session)
}

func TestAChildsOwnArchitectThatFailsAtItsAcceptanceIsStartedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		session string
	}{
		{name: "a claim whose session the store holds", session: "ses"},
		{name: "a claim whose session no store holds", session: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			failedOwnerChild(t, pool, tc.session, false)
			engine := stepEngine(nil)
			for n := 1; n <= 4; n++ {
				starts, died := failOwner(t, pool, engine, n)
				if len(starts) != 1 || starts[0].Op != "start" || starts[0].Tree != "LEGION-208" || starts[0].Generation != 3 ||
					starts[0].Phase != "" || starts[0].Task != "" || starts[0].FreshSession {
					t.Fatalf("failure %d queued the architect starts %+v, want the one plain start of LEGION-209's architect", n, starts)
				}
				if len(died) != 1 || !strings.Contains(died[0].Reason, "the daemon starts it again now") {
					t.Fatalf("failure %d told the worker-died notices %+v, want one that says the daemon starts it again now", n, died)
				}
			}
			if got := issueAt(t, pool, "LEGION-209"); got != phase.Accepting {
				t.Fatalf("LEGION-209 stands at %s after four failures of its architect, want accepting", got)
			}
		})
	}
}

func TestARootsOwnArchitectThatFailsAtItsAcceptanceIsStartedAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	engine := stepEngine(nil)
	for n := 1; n <= 4; n++ {
		applyOwned(t, pool, engine, "root-owner-failed:"+string(rune('0'+n)),
			intake.ClaimFailed{Issue: root.Key, Role: claim.RoleArchitect, Reason: "the launch failed", Cause: supervise.CauseDied})
		starts := roleStartsOf(t, pool, root.Key, claim.RoleArchitect)
		if len(starts) != 1 || starts[0].Op != "start" || starts[0].Tree != root.Key || starts[0].Generation != root.Generation ||
			starts[0].Phase != "" || starts[0].Task != "" || starts[0].FreshSession {
			t.Fatalf("failure %d queued the architect starts %+v, want the one plain start of %s's architect", n, starts, root.Key)
		}
		died := noticesOf(t, pool, root.Key, "worker-died")
		if len(died) != 1 || !strings.Contains(died[0].Reason, "the daemon starts it again now") {
			t.Fatalf("failure %d told the worker-died notices %+v, want one that says the daemon starts it again now", n, died)
		}
		if strings.Contains(died[0].Reason, "ask whether to park") || strings.Contains(died[0].Reason, "backlog") {
			t.Fatalf("failure %d told %q, want no park request or backlog order", n, died[0].Reason)
		}
		if got := died[0].Failure; got == nil || got.Cause != "died" || got.Detail != "the launch failed" {
			t.Fatalf("failure %d carried %+v, want the structured launch failure", n, got)
		}
		if copies := outboxStrings(t, pool, `select payload->>'kind' from outbox where issue = $1
			and kind = 'controller_notice' and payload->>'kind' = 'worker-died'`, root.Key); len(copies) != 0 {
			t.Fatalf("failure %d told the controller %+v, want no copy", n, copies)
		}
		execSQL(t, pool, `delete from outbox where issue = $1 and kind in ('supervise', 'notice')`, root.Key)
	}
	if got := issueAt(t, pool, root.Key); got != phase.Accepting {
		t.Fatalf("%s stands at %s after four failures of its architect, want accepting", root.Key, got)
	}
	for n := 5; n <= 6; n++ {
		applyOwned(t, pool, engine, "root-owner-failed:"+string(rune('0'+n)),
			intake.ClaimFailed{Issue: root.Key, Role: claim.RoleArchitect, Reason: "the launch failed", Cause: supervise.CauseDied})
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleArchitect); len(starts) != 1 {
		t.Fatalf("two failures in a row queued the architect starts %+v, want the one the first queued", starts)
	}
	died := noticesOf(t, pool, root.Key, "worker-died")
	want := "and a start of it is queued already."
	if len(died) != 2 || !strings.Contains(died[1].Reason, want) {
		t.Fatalf("the failure with its start queued told %+v, want a second worker-died that says %q", died, want)
	}
	for _, notice := range died {
		if got := notice.Failure; got == nil || got.Cause != "died" || got.Detail != "the launch failed" {
			t.Fatalf("the queued start's notice carried %+v, want the structured launch failure", got)
		}
	}
	if copies := outboxStrings(t, pool, `select payload->>'kind' from outbox where issue = $1
		and kind = 'controller_notice' and payload->>'kind' = 'worker-died'`, root.Key); len(copies) != 0 {
		t.Fatalf("failures with a queued restart told the controller %+v, want no copy", copies)
	}
	if strings.Contains(died[1].Reason, "ask whether to park") {
		t.Fatalf("worker-died asks the architect to park the root: %q", died[1].Reason)
	}
}

type acceptanceRestartSpecs struct{}

func (acceptanceRestartSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{}, nil
}

func TestARootAcceptanceExhaustingItsRestartBudgetDoesNotAsk(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	engine := stepEngine(nil)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	token, err := record.OwnerClaim(root)
	if err != nil {
		t.Fatal(err)
	}
	limits := supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}
	c := supervise.Claim{Token: token, Project: "legion", Tree: root.Key, Issue: root.Key,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: root.TreeRun(), State: supervise.StateFailed, LastStartRow: 1}
	c, err = st.AdmitClaim(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	readClaim := func() supervise.Claim {
		t.Helper()
		current, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the architect claim: found=%t, error=%v", found, err)
		}
		return current
	}
	fail := func(c supervise.Claim) intake.ClaimFailed {
		t.Helper()
		c.State, c.Locator, c.FailureCause = supervise.StateFailed, nil, supervise.CauseDied
		c.Failure = "the process kept dying"
		c.Budgets = supervise.Budgets{Deaths: limits.LaunchFailures}
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		return intake.ClaimFailedOf(c, limits)
	}
	assertNoAsk := func() {
		t.Helper()
		asks := outboxStrings(t, pool, `select payload->>'question' from outbox where issue = $1 and kind = 'person_ask'`, root.Key)
		if len(asks) != 0 {
			t.Fatalf("park asks = %q, want none", asks)
		}
	}
	retry := func(c supervise.Claim) supervise.Claim {
		t.Helper()
		var rowID int64
		for _, row := range issueOutboxOf(t, pool, root.Key, "supervise") {
			if request := decodeSupervise(t, row); request.Op == "start" && request.Role == claim.RoleArchitect {
				if rowID != 0 {
					t.Fatal("more than one restart was queued")
				}
				rowID = row.id
			}
		}
		if rowID == 0 {
			t.Fatal("no acceptance restart was queued")
		}
		retryCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		machine, err := supervise.NewMachine(retryCtx, supervise.Deps{
			Runtime: fake.NewRuntime(), Store: st, Conns: fake.NewConns(), Specs: acceptanceRestartSpecs{}, Clock: supervise.RealClock{},
			Limits: limits, Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 3,
				RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
			PluginContract: 1, RefreshGate: supervise.NewRefreshGate(0),
		}, c)
		if err != nil {
			t.Fatal(err)
		}
		if err := machine.StartedBy(retryCtx, rowID, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := machine.Handle(retryCtx, supervise.RequestRetry{Claim: token}); err != nil {
			t.Fatal(err)
		}
		machine.Wait()
		current := machine.Claim()
		if current.LastStartRow != rowID || current.Generation <= c.Generation || current.State == supervise.StateFailed {
			t.Fatalf("the accepted start left the claim at %+v, want a new launch from row %d", current, rowID)
		}
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.store.FinishLeasedOutbox(ctx, tx, rowID, "")
		})
		return current
	}

	first := fail(c)
	applyOwned(t, pool, engine, "initial-terminal-failure", first)
	assertNoAsk()
	applyOwned(t, pool, engine, "retry-before-start", first)
	assertNoAsk()
	second := fail(retry(readClaim()))
	applyOwned(t, pool, engine, "stale-terminal-failure", first)
	assertNoAsk()
	applyOwned(t, pool, engine, "exhausted-accepted-restart", second)
	assertNoAsk()
	applyOwned(t, pool, engine, "exhausted-another-accepted-restart", fail(retry(readClaim())))
	assertNoAsk()
	if at := issueAt(t, pool, root.Key); at != phase.Accepting {
		t.Fatalf("park ask moved acceptance to %s", at)
	}
}

func TestTheArchitectAboveStopsAnOwnerThatFailsAtEachStart(t *testing.T) {
	t.Parallel()
	t.Run("the stop of the child's task", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		failedOwnerChild(t, pool, "ses", true)
		engine := stepEngine(nil)
		for n := 1; n <= 4; n++ {
			failOwner(t, pool, engine, n)
		}
		child := storedIssue(t, pool, "LEGION-209")
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, child, "a")); result.Refusal != nil {
			t.Fatalf("the architect above's stop of task a = %+v, want it taken", result.Refusal)
		}
		if held := storedIssue(t, pool, "LEGION-209"); held.Hold == nil || held.Hold.Reason != record.HoldTaskStopped || held.Hold.From != phase.Accepting {
			t.Fatalf("LEGION-209 after the stop = %+v, want it held task-stopped from accepting", held.Hold)
		}
		execSQL(t, pool, `delete from outbox where issue = 'LEGION-209'`)
		if starts, died := failOwner(t, pool, engine, 5); len(starts) != 0 || len(died) != 0 {
			t.Fatalf("the failure after the stop queued the starts %+v and the notices %+v, want neither", starts, died)
		}
	})

	t.Run("the backlog write where the group runs the default steps", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		failedOwnerChild(t, pool, "ses", true)
		drawnInto(t, pool, "LEGION-209", "planning", "b", "default")
		engine := stepEngine(nil)
		for n := 1; n <= 4; n++ {
			failOwner(t, pool, engine, n)
		}
		child := storedIssue(t, pool, "LEGION-209")
		result := applyFacts(t, pool, engine)("stop", ownersStop(t, child, "a"))
		if result.Refusal == nil || result.Refusal.Code != "PLAN_NOT_TAKEN" {
			t.Fatalf("the architect above's stop of task a = %+v, want PLAN_NOT_TAKEN", result.Refusal)
		}
		child.Status = "backlog"
		seedIssue(t, pool, child)
		if starts, _ := failOwner(t, pool, engine, 5); len(starts) != 0 {
			t.Fatalf("the failure after the backlog write queued the starts %+v, want none", starts)
		}
	})
}
