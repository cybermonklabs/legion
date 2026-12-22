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
)

// owedBound is the silence bound the owner's facts below carry (config.Config.WorkerSilence).
const owedBound = 30 * time.Minute

// owedIdleSince is the moment the owner last stepped: an hour before stepClock, the moment the
// steps below start at (stepEngine's clock), so the owner was idle when its acceptance started.
func owedIdleSince() time.Time { return stepClock.Add(-time.Hour) }

// engineAt is stepEngine with its clock at now and the silence bound owedBound: the pass and the
// fire that read an owner idle past the bound run after the acceptance's start.
func engineAt(now time.Time) *Engine {
	engine := stepEngine(nil)
	engine.cfg.Clock = func() time.Time { return now }
	engine.cfg.WorkerSilence = owedBound
	return engine
}

// seedIdleOwner writes the claim of key's own architect, idle since owedIdleSince: the owner an
// owner-step reached no turn of.
func seedIdleOwner(t *testing.T, pool *pgxpool.Pool, key, tree string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, step_at, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $3, 'architect', 1, 'ses', '/sessions/ses.jsonl', 'idle', $4, 0, 0, 0, 0)`,
		treeRoleToken(t, key, claim.RoleArchitect), tree, key, owedIdleSince()); err != nil {
		t.Fatalf("seed the idle owner of %s: %v", key, err)
	}
}

// dropNotices deletes every notice key's outbox holds: a notice that reached no turn.
func dropNotices(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	execSQL(t, pool, `delete from outbox where kind = $1 and issue = $2`, string(record.OutboxKindNotice), key)
}

// ownerSilence is the fact the daemon's sweep mints for key's architect idle since owedIdleSince.
func ownerSilence(key string, generation uint64) intake.WorkerSilent {
	return intake.WorkerSilent{Issue: key, Role: claim.RoleArchitect, Generation: generation, LastStep: owedIdleSince(), Bound: owedBound}
}

// applyOwned applies fact under id through engine on pool counted (countedFixturePool), failing the
// test on an error. A pool counted already is used as it is, so a store that writes on the same
// pool joins the fact's transaction.
func applyOwned(t *testing.T, pool store.TxPool, engine *Engine, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "supervise", id, fact, engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
	return result
}

// ownerSteps is every owner-step notice key's outbox holds, in order.
func ownerSteps(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	return noticesOf(t, pool, key, record.OwnerStepNotice)
}

// acceptingRoot is LEGION-208 on the default steps, moved into accepting by the review's approval
// at stepClock, with every notice of that move dropped: an acceptance whose phase-finished and
// owner-step reached no turn.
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

// The move into accepting of an issue on the default steps queues one owner-step to the issue's
// own architect, beside the reviewer's phase-finished, which goes as before: the owner-step names
// the run of step 5 the move started and holds the task of the acceptance, the text a start of
// the step's agent is given, here with the move's reason. It starts no claim.
//
// The control: before the owner-step, the move queued the phase-finished alone.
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

// An issue on the default steps stands at acceptance:owner, its phase-finished and owner-step
// reached no turn, and its architect is silent past worker_silence_minutes: the periodic pass
// (ownerSilent) tells the acceptance once, with the resume task of the step, and starts no claim.
// The same silence again is a duplicate, and a second pass while that notice waits tells nothing.
// A run that started within the bound is not told either: its start told it.
//
// The control: workerSilent with its architect branch deleted (silence.go), so it reads an
// architect's silence as a phase worker's, tells nothing in each case.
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

// finishingStore is the record store with a finish of a queued owner-step that commits, on a
// connection of its own, just before the owed read asks whether that owner-step is still queued:
// the end of the run's notice at end, as the outbox's finish writes it with the row's delete.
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

// The owner of an acceptance is idle past the bound since its step, and the last owner-step of its
// run finishes, a minute before the pass, between the pass's read of the run and its read of the
// queue. The pass reads the run again after the queue, so it sees that end, judges the owner within
// the bound since it, tells nothing and leaves the fact unspent.
//
// The control: an owed read that keeps the run its first read returned tells the owner again at
// once.
func TestAFinishBetweenTheOwedReadsTellsTheOwnerNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	seedIdleOwner(t, pool, root.Key, root.Key)
	now := stepClock.Add(time.Hour)
	engine := engineAt(now)
	counted := countedFixturePool(pool)
	engine.store = finishingStore{Store: engine.store, pool: counted, end: now.Add(-time.Minute)}

	if result := applyOwned(t, counted, engine, "owner-silent:1", ownerSilence(root.Key, 1)); !result.Unspent {
		t.Fatalf("the pass after the finish = %+v, want the fact left unspent", result)
	}
	if told := ownerSteps(t, pool, root.Key); len(told) != 0 {
		t.Fatalf("the pass after the finish told %+v, want nothing", told)
	}
}

// The owner of a root stands at its own acceptance:owner with an open run whose owner-step reached
// no session of its claim's launch, and a person's decision kept for its tree is handed over
// (Engine.HandOverKept), as the outbox hands over what a catch-up that reached no architect named.
// Exactly one catch-up and exactly one owner-step, with the resume task of the acceptance, are
// queued: Engine.CatchUpTheTreesOwed, which the hand-over writes its catch-up through, tells the
// owed step after it by the ready's one rule (tellOwedAfterCatchUp), as claimReady does. Where an
// owner-step of the run is still queued, the hand-over queues the catch-up and no second
// owner-step.
//
// The control: CatchUpTheTreesOwed with its telling deleted queues no owner-step in the first row.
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
			// A catch-up that claims the kept decision, as one that reaches no architect would.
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

func TestRenewedOwnerAcceptanceRecoversWithoutLeavingTheMerge(t *testing.T) {
	t.Parallel()
	f := approvedAcceptanceFixture(t)
	key := f.issue.Key
	f.signOff()
	f.answerOwnRead()
	deliverStart(t, f.pool, key, "d", claim.RoleMerger)
	dropNotices(t, f.pool, key)

	const pushed = "new-work"
	f.push(pushed)
	w := &returnWalk{attestationFixture: f.attestationFixture, apply: applyFactsRaw(t, f.pool, f.engine)}
	review := w.take("d", claim.RoleReviewer, 2)
	pr := f.pulls["d"]
	mustTake(t, "read the new head", w.apply("review-head-clean", intake.PullRequestMergeability{
		Repo: pr.Repo, Number: pr.Number, Base: "main", HeadSHA: pushed,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, HeadChecks: record.HeadChecksConcluded,
		ReadAt: stepClock.Add(2 * time.Minute),
	}))
	mustTake(t, "reviewer approves the new head", w.apply("renewed-review", intake.HandoffComplete{
		Issue: key, Generation: f.issue.Generation, Task: "d", Role: review.Role, Claim: review.Claim, Entry: review.Entry.Entry,
		Commit: pushed, Verdict: "pass", HandoffRecord: "renewed-review", HandoffVersion: 1,
		Summary: "Approved the replacement head.", Report: `{"decision":"approve"}`,
		AttestationRead: &intake.AttestationRead{Task: "d", Position: 2, Entry: review.Entry.Entry,
			Attempt: w.tasks()["d"].JoinAttempt, Head: pushed, Inputs: map[string]string{"d": pushed}},
	}))
	owner := claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
	acceptance := w.run("d", 3)
	if acceptance.Mark != record.RunOpen || acceptance.Role != claim.RoleArchitect || acceptance.Claim != owner ||
		acceptance.Ref.Starts() != 2 || acceptance.StartCommit != pushed {
		t.Fatalf("renewed acceptance = %+v; want the original architect's second run open at %s", acceptance, pushed)
	}
	wantRun := acceptance.Ref.Notice()
	checkNotice := func(when string) {
		t.Helper()
		told := ownerSteps(t, f.pool, key)
		if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != wantRun ||
			told[0].Role != "acceptance" || told[0].Phase != phase.Accepting || told[0].Reason == "" {
			t.Errorf("%s queued owner-steps %+v; want one acceptance notice for the renewed run %+v", when, told, wantRun)
		}
	}
	checkNotice("the initial start")
	dropNotices(t, f.pool, key)

	seedArchitectClaimIn(t, f.pool, key, key, f.issue.Generation, supervise.StateFailed, "")
	mustTake(t, "owner failure", applyOwned(t, f.pool, f.engine, "owner-failed-at-renewal",
		intake.ClaimFailed{Issue: key, Claim: owner, Role: claim.RoleArchitect, Reason: "the launch failed", Cause: supervise.CauseDied}))
	starts := roleStartsOf(t, f.pool, key, claim.RoleArchitect)
	if len(starts) != 1 || starts[0].Tree != key || starts[0].Generation != f.issue.Generation ||
		starts[0].Phase != "" || starts[0].Task != "" || starts[0].FreshSession {
		t.Errorf("the failed architect queued starts %+v; want one plain restart of the original claim", starts)
	}
	architectLive(t, f.pool, key)

	const launch = 2
	mustTake(t, "owner relaunch ready", applyOwned(t, f.pool, f.engine, "owner-ready-at-renewal",
		intake.ClaimReady{Issue: key, Role: claim.RoleArchitect, Claim: owner, Launch: launch}))
	caught := noticesOf(t, f.pool, key, "catch-up")
	if len(caught) != 1 || caught[0].CatchUp == nil || caught[0].CatchUp.Launch != launch {
		t.Fatalf("the ready fact queued catch-ups %+v; want one for launch %d", caught, launch)
	}
	checkNotice("the relaunch catch-up")
	if got := w.run("d", 3); got.Ref != acceptance.Ref || got.Mark != record.RunOpen || got.Claim != owner {
		t.Errorf("acceptance after recovery = %+v; want the same open run and owner", got)
	}
	if got := w.tasks()["d"]; got.State != record.TaskRunning || got.Place.Kind != record.PlaceMerge ||
		got.Counts.Pass != 0 || len(got.Reruns) != 1 || got.Reruns[0] != 3 {
		t.Fatalf("task after recovery = %+v; want its open merge with only owner acceptance owed and no return", got)
	}

	if got := w.apply("reviewer-signs-off", intake.SignOff{Issue: key, Generation: f.issue.Generation, Task: "d", By: review.Claim,
		Entry: record.StepEntry{Place: acceptance.Ref.Place(), Starts: acceptance.Ref.Starts()},
	}); got.Refusal == nil || got.Refusal.Code != "ISSUE_OUTSIDE_TREE" {
		t.Fatalf("the reviewer tried to sign off: %+v; want ISSUE_OUTSIDE_TREE", got)
	}
	mustTake(t, "the recovered owner signs off", w.signOff("renewed-signoff", "d", pushed))
	if got := w.run("d", 3); got.Ref != acceptance.Ref || got.Mark != record.RunEnded || got.EndCommit != pushed {
		t.Fatalf("acceptance after sign-off = %+v; want the renewed run ended at %s", got, pushed)
	}
	if got := w.tasks()["d"]; got.State != record.TaskRunning || got.Place.Kind != record.PlaceMerge || len(got.Reruns) != 0 {
		t.Fatalf("task after sign-off = %+v; want the same merge with no reruns", got)
	}
}

// A parent waits in awaiting_children holding the start of its acceptance:owner, and its last
// child is done, its pull request merged during the wait: the return takes the parent to its
// acceptance, queues exactly one owner-step with the whole task of the acceptance, the task the
// wait held, which holdForChildren built for the place of the acceptance, and starts no claim of a
// step's worker. The awaiting-children notice that the parent waits on its sign_off goes as before.
//
// The control: ReturnFromChildren that gives Engine.start its empty task text at an architect's
// place queues an owner-step that holds no task.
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

// acceptingChildPlan writes the plan of LEGION-209 at generation 3, the default steps as task a,
// running at its acceptance, step 5: a child whose task stop_task can stop there.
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

// failOwner applies the failure of LEGION-209's own architect's claim, the n-th of the test, and
// answers the architect starts and the worker-died notices it queued, then finishes them, as the
// outbox does once it ran them, so the next failure reads a store with none queued.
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

// failedOwnerChild is a child at generation 3 standing at its acceptance under the root
// (seedAt), its own architect's claim failed with session: "" for a claim whose session no store
// holds. The child walks the plan acceptingChildPlan writes where planned, which needs the child's
// record first, and today's plan otherwise.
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

// Each failure of the child's own architect's claim at its acceptance queues, in the fact's one
// transaction, the plain start of that claim (childArchitectStart) and one worker-died to the
// architect above, whose reason says the daemon starts it again now. The fourth failure of one run
// does the same as the first: no count of restarts stops it. A claim whose session no store holds
// gets the same plain start of the same claim, which the outbox's start runs in a fresh session.
//
// The control: a restart bounded at three queues no start at the fourth failure.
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

// A root's own architect is the owner of the root's acceptance, as a child's own architect is of
// the child's, and nothing else starts it while the root waits in accepting. So each failure of its
// claim while the root stands at its own acceptance:owner queues, in the fact's one transaction,
// the plain start of that same claim and one worker-died, with its copy to the controller, whose
// reason says the daemon starts it again now. The fourth failure does the same as the first.
//
// The control: claimFailed's tree-architect branch with its restart deleted, so it only queues the
// worker-died, queues no start.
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
		// The controller writes a root's backlog only on a person's word, so the reason has it ask.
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
	// A failure while the start the one before it queued still waits queues no second start, and
	// its notice to the controller says the start is queued and how the owner is stopped.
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

// The architect above stops a child's own architect that fails at each start of its acceptance.
// After the fourth failure, its stop_task of the child's task at acceptance:owner is taken and the
// task is held task-stopped, and the next failure of the owner's claim queues no start and no
// worker-died. For a child whose experiment's group runs the project's default steps, stop_task
// answers PLAN_NOT_TAKEN; the child's move to backlog, on a person's word, takes it out of the
// workflow, and the next failure queues no start.
//
// The control: a restart that does not read a stopped task or a child out of the workflow starts
// the owner again after the stop.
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
