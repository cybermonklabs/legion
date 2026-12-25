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

func TestTheOwedReadSeesANoticeThatJustFinished(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	now := stepClock.Add(time.Hour)
	ended := now.Add(-time.Minute)
	engine := engineAt(now)
	counted := testpg.ForProject(pool)
	engine.store = finishingStore{Store: engine.store, pool: counted, end: ended}

	if err := store.Transact(t.Context(), counted, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		if issue == nil {
			t.Fatalf("read %s: no issue record", root.Key)
		}
		owed, ok, err := engine.owedOwnersStep(ctx, tx, *issue)
		if err != nil {
			return err
		}
		if !ok || !owed.run.NoticeEndedAt.Equal(ended) {
			t.Fatalf("owed = %t, ended at %s; want true and the notice end %s", ok, owed.run.NoticeEndedAt, ended)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the owed owner step of %s: %v", root.Key, err)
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

func TestASameSessionCatchUpTellsTheOwnersAcceptanceOnlyAfterItsWaitEnds(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	seedIdleOwner(t, pool, root.Key, root.Key)
	owner := treeRoleToken(t, root.Key, claim.RoleArchitect)
	sessionOf := func() string {
		t.Helper()
		var session string
		if err := pool.QueryRow(t.Context(), `select session from claims where token = $1`, owner).Scan(&session); err != nil {
			t.Fatalf("read the session of %s: %v", owner, err)
		}
		return session
	}
	catchUp := func(engine *Engine, id string) {
		t.Helper()
		applyWaitFacts(t, pool, engine, id, intake.ClaimReady{Issue: root.Key, Role: claim.RoleArchitect, Launch: 1, Paced: true})
	}
	run := claimRunOf(t, pool, root.Key, root.Generation, claim.Token(owner))
	declared := stepClock.Add(time.Hour)
	waiting := engineAt(declared)
	session := sessionOf()
	declaration := declareWaitOn(t, pool, waiting, run, session, "owner-acceptance-wait", declared)

	catchUp(waiting, "start-running:"+owner+":during-the-wait")
	if caught := noticesOf(t, pool, root.Key, "catch-up"); len(caught) != 1 || caught[0].CatchUp == nil || caught[0].CatchUp.Launch != 1 {
		t.Fatalf("the ready during the wait queued the catch-ups %+v, want one of launch 1", caught)
	}
	if standing := runWaitOf(t, pool, run.Ref); standing.Wait == nil || standing.Wait.EndedAt != nil {
		t.Fatalf("after the catch-up the acceptance's wait is %+v, want it still standing", standing.Wait)
	}
	if told := ownerSteps(t, pool, root.Key); len(told) != 0 {
		t.Fatalf("the catch-up during the wait queued the owner-steps %+v, want none before %s", told, declaration.Wait.WakeAt)
	}

	ended := engineAt(declaration.Wait.WakeAt)
	applyWaitFacts(t, pool, ended, "owner-acceptance-wait-due", intake.WaitDue{Issue: root.Key, ID: declaration.Wait.ID})
	kept := runWaitOf(t, pool, run.Ref)
	if kept.Wait == nil || kept.Wait.EndedAt == nil || !kept.Wait.EndedAt.Equal(declaration.Wait.WakeAt) {
		t.Fatalf("the wait's deadline left the wait %+v, want it ended at %s", kept.Wait, declaration.Wait.WakeAt)
	}
	if kept.Mark != record.RunOpen {
		t.Fatalf("the wait's deadline left the acceptance's attempt %s, want it open", kept.Mark)
	}
	if told := ownerSteps(t, pool, root.Key); len(told) != 0 {
		t.Fatalf("the wait's end queued the owner-steps %+v before any catch-up, want none", told)
	}

	catchUp(ended, "start-running:"+owner+":after-the-wait")
	told := ownerSteps(t, pool, root.Key)
	if len(told) != 1 {
		t.Fatalf("the catch-up after the wait queued the owner-steps %+v, want exactly one", told)
	}
	want := run.Ref.Notice()
	if told[0].OwnerStep == nil || *told[0].OwnerStep != want {
		t.Fatalf("the catch-up after the wait told the owner-step of %+v, want the acceptance attempt %+v", told[0].OwnerStep, want)
	}
	if after := sessionOf(); after != session {
		t.Fatalf("the owner runs session %q after the catch-up, want the session %q its wait was declared in", after, session)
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
		if !strings.Contains(died[0].Reason, "ask whether to park "+root.Key) || strings.Contains(died[0].Reason, "backlog") {
			t.Fatalf("failure %d told %q, want the ask whether to park %s, and no backlog order", n, died[0].Reason, root.Key)
		}
		var controller int
		if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'controller_notice'
			and payload->>'kind' = 'worker-died'`, root.Key).Scan(&controller); err != nil || controller != 1 {
			t.Fatalf("failure %d told the controller %d worker-died notices (%v), want one", n, controller, err)
		}
		execSQL(t, pool, `delete from outbox where issue = $1 and kind in ('supervise', 'notice', 'controller_notice')`, root.Key)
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
	want := "and a start of it is queued already. Where it fails at each start for a cause that stays, ask whether to park " + root.Key + "."
	if len(died) != 2 || !strings.Contains(died[1].Reason, want) {
		t.Fatalf("the failure with its start queued told %+v, want a second worker-died that says %q", died, want)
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
