package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// ownerBound is the silence bound of the owner's tests below (config.Config.WorkerSilence).
const ownerBound = 30 * time.Minute

// acceptanceRig is LEGION-208, a root of its own, standing at its acceptance on the default steps
// with the run of step 5 open since started, and its own architect's claim, the owner of the
// acceptance, in the state the case gives it, its last step at stepped and its report's next
// reminder at reminder. task is the task the plan's rows name, "default" for a run with no plan
// rows.
type acceptanceRig struct {
	ownerBase
	st    *store.Store
	issue record.Issue
	token claim.Token
	task  string
}

// ownerAt is how newOwnerRig seeds the owner's claim and the run of its acceptance.
type ownerAt struct {
	state            supervise.ClaimState
	by               supervise.SuspendSource
	stepped, started time.Time
	reminder         time.Time
	planRows         bool
}

func newOwnerRig(t *testing.T, at ownerAt) *acceptanceRig {
	t.Helper()
	issue := ownerRoot(phase.Accepting, "needs_review")
	base := newOwnerBase(t, issue)
	r := &acceptanceRig{ownerBase: base, st: outboxTreeStore(t, base.pool, issue.Key), issue: issue,
		token: mustClaimToken(t, issue.Key, claim.RoleArchitect), task: "default"}
	if at.planRows {
		r.task = "a"
		r.seedPlan()
	}
	putOwnerClaim(t, r.st, r.token, issue.Tree, issue.Key, at.state, at.by, "ses-owner")
	var reminder *time.Time
	if !at.reminder.IsZero() {
		reminder = &at.reminder
	}
	r.exec(`update claims set step_at = $1, activity_next_reminder_at = $2 where token = $3`, at.stepped, reminder, string(r.token))
	seedAcceptanceRun(t, r.pool, issue.Key, r.task, 1, r.token, record.RunOpen, at.started)
	return r
}

// seedPlan writes the default steps as the plan rows of LEGION-208's run, task a, running at its
// acceptance, step 5.
func (r *acceptanceRig) seedPlan() {
	r.t.Helper()
	v := record.PlanVersion{Issue: r.issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: r.token, GivenAt: time.Now().UTC()}
	task := record.PlanTask{Issue: r.issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskRunning,
		Place: record.TaskPlace{Kind: record.PlaceStep, Position: 5}}
	roles := planwords.BuiltinRoles()
	var steps []record.PlanStep
	for i, role := range []string{"planner", "implementer", "tester", "reviewer", "acceptance"} {
		key := ""
		if role == "acceptance" {
			key = "owner"
		}
		steps = append(steps, record.PlanStep{Issue: r.issue.Key, Generation: 1, Task: "a", Position: i + 1, Role: role, AgentKey: key, Type: roles[role].Type})
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		r.t.Fatalf("seed the plan rows: %v", err)
	}
}

func (r *acceptanceRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, sql, args...); err != nil {
		r.t.Fatalf("exec %q: %v", sql, err)
	}
}

// ownerEngine is the workflow engine of the owner's tests over records and st's pod tables, at the
// moment at, as the daemon builds it (engineConfig), with the silence bound ownerBound.
func ownerEngine(t *testing.T, st *store.Store, records record.Store, at time.Time) *workflow.Engine {
	t.Helper()
	tables, err := st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatalf("read the pod tables: %v", err)
	}
	return workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Pods: tables, Clock: func() time.Time { return at }, WorkerSilence: ownerBound}, quietLogger())
}

// ownerRoot is LEGION-208, a root of its own, standing in phase at with status.
func ownerRoot(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
}

// ownerChild is LEGION-209, the child of LEGION-208, at its acceptance.
func ownerChild() record.Issue {
	return record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Parent: new("LEGION-208"), Title: "child", Phase: phase.Accepting, Generation: 1, Status: "needs_review",
		Rank: "V", LastDispatchSeq: 1}
}

// ownerBase is what each rig of the owner's tests stands on: a pool of its own that holds the rig's
// issues, the record store, and the moment at the rig starts at.
type ownerBase struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	at      time.Time
}

// newOwnerBase is an ownerBase whose pool holds issues.
func newOwnerBase(t *testing.T, issues ...record.Issue) ownerBase {
	t.Helper()
	b := ownerBase{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		at: time.Now().UTC().Truncate(time.Second)}
	for _, issue := range issues {
		putOutboxIssue(t, b.pool, b.records, issue)
	}
	return b
}

// putOwnerClaim stores token's claim, the own architect of issue in tree, in state (suspended by by
// where it is suspended) and in session, as the store holds a claim the daemon launched.
func putOwnerClaim(t *testing.T, st *store.Store, token claim.Token, tree, issue string, state supervise.ClaimState,
	by supervise.SuspendSource, session string) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue,
		Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: state, SuspendedBy: by,
		Session: session, SessionFile: "/tmp/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatalf("seed the claim of %s's own architect: %v", issue, err)
	}
}

// seedAcceptanceRun writes run starts of key's acceptance, step 5 of task, begun at started under
// agent, as the place's latest run, in state run.
func seedAcceptanceRun(t *testing.T, pool *store.Pool, key, task string, starts int64, agent claim.Token, run record.StepRun, started time.Time) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
		values ($1, $2, 'step', 5, $3, $4, $5, $6, jsonb_build_object('generation', 1))
		on conflict (issue, task, kind, place) do update set starts = excluded.starts, run = excluded.run`,
		key, task, starts, string(agent), string(run), started); err != nil {
		t.Fatalf("seed run %d of %s's acceptance: %v", starts, key, err)
	}
}

// ownerRunner is the daemon's executor over pool and records on the clock now, with publisher
// answering each publish and sup supervising the owner's claim.
func ownerRunner(pool *store.Pool, records record.Store, publisher outboxNotices, sup *supervisor, now func() time.Time) *outbox {
	return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: now}
}

// architectStarts is how many starts of key's architect the outbox holds: a relaunch of the owner.
func architectStarts(t *testing.T, pool *store.Pool, key string) int {
	t.Helper()
	var starts int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'architect'`, key).Scan(&starts); err != nil {
		t.Fatalf("count the starts of %s's architect: %v", key, err)
	}
	return starts
}

// release arms the backstops the release of LEGION-208's pod arms (outbox.armBackstops), with a
// backstop_minutes of an hour.
func (r *acceptanceRig) release() { r.releaseWith(time.Hour) }

// releaseWith is release with backstop as backstop_minutes.
func (r *acceptanceRig) releaseWith(backstop time.Duration) {
	r.t.Helper()
	runner := &outbox{pool: r.pool, records: r.records, project: "legion", dispatchProject: "LEGION", trees: r.st,
		log: quietLogger(), backstop: backstop, now: time.Now}
	if err := runner.armBackstops(r.ctx, r.issue); err != nil {
		r.t.Fatalf("arm the release's backstops: %v", err)
	}
}

// backstops is each open backstop of the owner, by id, with the moment it comes due.
func (r *acceptanceRig) backstops() map[int64]time.Time {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, due_at from pod_wake_backstops where issue = $1 and role = 'architect' and not fired`, r.issue.Key)
	if err != nil {
		r.t.Fatalf("read the owner's backstops: %v", err)
	}
	defer rows.Close()
	open := map[int64]time.Time{}
	for rows.Next() {
		var id int64
		var due time.Time
		if err := rows.Scan(&id, &due); err != nil {
			r.t.Fatalf("read the owner's backstops: %v", err)
		}
		open[id] = due.UTC()
	}
	return open
}

// fire applies the fire of the owner's one open backstop at the moment at, as the wake tick does
// (fireDueBackstops), and answers the moment it was due.
func (r *acceptanceRig) fire(at time.Time) time.Time {
	r.t.Helper()
	open := r.backstops()
	if len(open) != 1 {
		r.t.Fatalf("the owner has the open backstops %v, want one to fire", open)
	}
	for id, due := range open {
		if _, err := intake.ApplyFact(r.ctx, r.pool, "wake", fmt.Sprintf("pod-backstop:%d", id),
			intake.PodBackstopDue{ID: id, Issue: r.issue.Key, Claim: mustClaimToken(r.t, r.issue.Key, claim.RoleArchitect), Role: claim.RoleArchitect},
			ownerEngine(r.t, r.st, r.records, at)); err != nil {
			r.t.Fatalf("fire the owner's backstop: %v", err)
		}
		return due
	}
	return time.Time{}
}

// told is how many owner-steps of LEGION-208 the outbox holds, and wakes how many starts of its
// architect a backstop's wake queued.
func (r *acceptanceRig) told() (told, wakes int) {
	r.t.Helper()
	if err := r.pool.QueryRow(r.ctx, `select
		(select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step'),
		(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
			and payload->>'role' = 'architect' and payload->>'wakeKind' = 'backstop')`, r.issue.Key).Scan(&told, &wakes); err != nil {
		r.t.Fatalf("count the owner-steps and the wakes: %v", err)
	}
	return told, wakes
}

// The sweep mints an owner's silence for an architect idle past the bound over the open run of
// its acceptance, past the bound too, keyed on that run: the real sweep (tellSilentPhaseWorkers),
// on a clock moved past the bound, mints one fact naming LEGION-1's architect, and none for
// LEGION-2's, whose issue holds no open run, or LEGION-4's, whose own session says it waits on
// background work. The claim of a task's sub-owner is an owner too: LEGION-6's sub-owner of f,
// idle over the open run of its issue, gets an owner's silence that names its claim, and no
// worker's. The same sweep before the bound has passed mints none for an owner. A later
// run of LEGION-1's acceptance, with the owner still silent, is a fact under another id. A phase
// worker's silence is minted as before.
//
// The controls: tellSilentPhaseWorkers with its append of a silent architect to the owners dropped,
// and the architect branch's continue kept, skips every architect's claim and mints the tester's
// fact alone; with its owner branch for the architect alone, the sub-owner's silence is minted as
// a worker's, and its owner's fact is missing.
func TestTheSweepMintsAnOwnersSilenceOverItsOpenAcceptance(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	idle := func(issue string, role claim.Role) supervise.Claim {
		return supervise.Claim{Token: mustClaimToken(t, issue, role), Issue: issue, Role: role, Generation: 4, State: supervise.StateIdle,
			Step: supervise.StepRecord{At: start.Add(-time.Hour)}}
	}
	background := idle("LEGION-4", claim.RoleArchitect)
	background.ActivityBackground = true
	subOwner := supervise.Claim{Token: agentClaimToken(t, "LEGION-6", "sub-owner-f"), Issue: "LEGION-6", Role: claim.RoleSubOwner,
		Generation: 4, State: supervise.StateIdle, Step: supervise.StepRecord{At: start.Add(-time.Hour)}}
	claims := []supervise.Claim{idle("LEGION-1", claim.RoleArchitect), idle("LEGION-2", claim.RoleArchitect), background, idle("LEGION-5", claim.RoleTester), subOwner}
	acceptance := record.StepPlace{Task: "default", Kind: "step", Place: 5}
	runs := map[string]record.IssueStepRun{
		"LEGION-1": {Issue: "LEGION-1", Place: acceptance, StepStart: record.StepStart{Starts: 1, StartedAt: start, Run: record.RunOpen}},
		"LEGION-4": {Issue: "LEGION-4", Place: acceptance, StepStart: record.StepStart{Starts: 1, StartedAt: start, Run: record.RunOpen}},
		"LEGION-6": {Issue: "LEGION-6", Place: record.StepPlace{Task: "f1", Kind: "step", Place: 2}, StepStart: record.StepStart{Starts: 1, StartedAt: start, Run: record.RunOpen}},
	}
	clock := &heldClock{at: start.Add(ownerBound / 2)}
	var minted []sweptFact
	// The supervisor's store answers the tester's read of the issues waiting on another issue
	// (issuesReleasedForWait), none here.
	s := &supervision{cfg: config.Config{WorkerSilence: ownerBound, WorkerBackground: 4 * time.Hour}, log: quietLogger(),
		plan: plan{clock: clock}, supervisor: &supervisor{store: outboxTreeStore(t, isolatedOutboxPool(t))},
		applySweepFacts: func(_ context.Context, facts []sweptFact) error {
			minted = append(minted, facts...)
			return nil
		},
		openRuns: func(_ context.Context, issues []string) (map[string]record.IssueStepRun, error) {
			open := map[string]record.IssueStepRun{}
			for _, issue := range issues {
				if run, ok := runs[issue]; ok {
					open[issue] = run
				}
			}
			return open, nil
		},
	}
	ownerFacts := func() []sweptFact {
		var owners []sweptFact
		for _, fact := range minted {
			if silent, ok := fact.Fact.(intake.WorkerSilent); ok && (silent.Role == claim.RoleArchitect || silent.Role == claim.RoleSubOwner) {
				owners = append(owners, fact)
			}
		}
		return owners
	}

	s.tellSilentPhaseWorkers(context.Background(), claims)
	if owners := ownerFacts(); len(owners) != 0 {
		t.Fatalf("the sweep within the bound of the acceptance's start minted %+v, want no owner's silence", owners)
	}

	clock.advance(ownerBound)
	minted = nil
	s.tellSilentPhaseWorkers(context.Background(), claims)
	owner := claims[0]
	want := sweptFact{ID: ownerSilentEventID(owner.Token, owner.Generation, workflow.OwnerSilentSince(owner.Step.At, runs["LEGION-1"]), runs["LEGION-1"]),
		Fact: intake.WorkerSilent{Issue: "LEGION-1", Role: claim.RoleArchitect, Claim: owner.Token, Generation: owner.ServingRun(), LastStep: owner.Step.At, Bound: ownerBound}}
	wantSubOwner := sweptFact{ID: ownerSilentEventID(subOwner.Token, subOwner.Generation, workflow.OwnerSilentSince(subOwner.Step.At, runs["LEGION-6"]), runs["LEGION-6"]),
		Fact: intake.WorkerSilent{Issue: "LEGION-6", Role: claim.RoleSubOwner, Claim: subOwner.Token, Generation: subOwner.ServingRun(), LastStep: subOwner.Step.At, Bound: ownerBound}}
	if owners := ownerFacts(); !slices.Equal(owners, []sweptFact{want, wantSubOwner}) {
		t.Fatalf("the sweep past the bound minted the owners' silences %+v, want LEGION-1's and LEGION-6's sub-owner's, %+v and %+v", owners, want, wantSubOwner)
	}
	if !slices.ContainsFunc(minted, func(fact sweptFact) bool {
		silent, ok := fact.Fact.(intake.WorkerSilent)
		return ok && silent.Role == claim.RoleTester
	}) {
		t.Fatalf("the sweep minted %+v, want the tester's silence beside the owner's", minted)
	}

	later := runs["LEGION-1"]
	later.Starts = 2
	runs["LEGION-1"] = later
	minted = nil
	s.tellSilentPhaseWorkers(context.Background(), claims)
	if owners := ownerFacts(); len(owners) != 2 || owners[0].ID == want.ID || owners[1] != wantSubOwner {
		t.Fatalf("the sweep over a later run of LEGION-1's acceptance minted %+v, want one owner's silence of LEGION-1 under another id than %s, and the sub-owner's as before", owners, want.ID)
	}
}

// The release of the owner's pod while its acceptance waits arms the owner's backstop, as a
// release arms a phase worker's at its phase, and the backstop's fire, with the owner silent past
// the bound, queues exactly one owner-step and the wake of the owner's claim.
//
// The control: armBackstops with its accepting branch deleted arms no backstop for an architect,
// so the owner has none and nothing wakes it.
func TestAReleasedOwnersAcceptanceIsWokenAndToldAgain(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	r := newOwnerRig(t, ownerAt{state: supervise.StateSuspended, by: supervise.SuspendedByReleased,
		stepped: base.Add(-2 * time.Hour), started: base.Add(-time.Hour)})
	r.release()
	open := r.backstops()
	if len(open) != 1 {
		t.Fatalf("the release armed the owner's backstops %v, want one", open)
	}
	r.fire(base.Add(time.Hour))
	if told, wakes := r.told(); told != 1 || wakes != 1 {
		t.Fatalf("the fire queued %d owner-steps and %d wakes of the owner, want one of each", told, wakes)
	}
}

// The owner's last report explains its wait until T, its next reminder. The backstop fires
// before T: no owner-step is queued, no wake, and the backstop is armed again at T. On a clock
// moved past T, its fire queues exactly one owner-step and the wake of the owner's claim.
//
// The control: a fire that does not read the owner's report tells the acceptance at its first
// fire, before T.
func TestAReleasedOwnersBackstopWaitsOutTheWaitItsReportExplains(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	reminder := base.Add(3 * time.Hour)
	r := newOwnerRig(t, ownerAt{state: supervise.StateSuspended, by: supervise.SuspendedByReleased,
		stepped: base.Add(-2 * time.Hour), started: base.Add(-time.Hour), reminder: reminder})
	r.release()
	r.fire(base.Add(time.Hour))
	if told, wakes := r.told(); told != 0 || wakes != 0 {
		t.Fatalf("the fire before the report's reminder queued %d owner-steps and %d wakes, want none", told, wakes)
	}
	again := r.backstops()
	if len(again) != 1 {
		t.Fatalf("after the fire the owner has the open backstops %v, want the one armed again", again)
	}
	for _, due := range again {
		if !due.Equal(reminder) {
			t.Fatalf("the backstop is armed again for %s, want the report's reminder %s", due, reminder)
		}
	}
	r.fire(reminder.Add(time.Minute))
	if told, wakes := r.told(); told != 1 || wakes != 1 {
		t.Fatalf("the fire after the report's reminder queued %d owner-steps and %d wakes, want one of each", told, wakes)
	}
}

// A store the release before wrote holds LEGION-208 at the default acceptance:owner, whose
// owner's pod that release released with no backstop and no queued notice, in two rows: an issue
// with plan rows, and an issue of a run with no plan rows. After the boot, on a clock moved past
// the bound, the first wake tick arms the owner's backstop, and its fire queues exactly one
// owner-step and the wake of the owner's claim, with no act of the operator. The next tick adds
// nothing.
//
// The controls: the boot with no repair of a missing backstop leaves the owner with nothing that
// wakes it; and an owner-step sent only on plan rows fails the row of no plan rows.
func TestAnOwnerReleasedByTheReleaseBeforeIsWokenAndToldOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		planRows bool
	}{
		{name: "an issue with plan rows", planRows: true},
		{name: "a run with no plan rows", planRows: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := time.Now().UTC().Truncate(time.Second)
			r := newOwnerRig(t, ownerAt{state: supervise.StateSuspended, by: supervise.SuspendedByReleased,
				stepped: base.Add(-3 * time.Hour), started: base.Add(-2 * time.Hour), planRows: tc.planRows})
			at := base.Add(time.Minute)
			w := &workflowRuntime{pool: r.pool, idleStore: r.st, projectID: "legion", log: quietLogger(),
				handlers: []intake.Handler{ownerEngine(t, r.st, r.records, at)}}
			w.wakeTick(r.ctx, at, true)
			if told, wakes := r.told(); told != 1 || wakes != 1 {
				t.Fatalf("the first tick after the boot queued %d owner-steps and %d wakes of the owner, want one of each", told, wakes)
			}
			w.wakeTick(r.ctx, at.Add(time.Minute), false)
			if told, wakes := r.told(); told != 1 || wakes != 1 {
				t.Fatalf("the next tick left %d owner-steps and %d wakes, want the one of each", told, wakes)
			}
		})
	}
}

func TestAnOwnersBackstopDoesNotMatchAnotherClaimOfItsRole(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC()
	r := newOwnerRig(t, ownerAt{state: supervise.StateSuspended, by: supervise.SuspendedByReleased,
		stepped: now, started: now})
	other, err := claim.AgentToken("legion", r.issue.Key, "architect-2")
	if err != nil {
		t.Fatal(err)
	}
	putOwnerClaim(t, r.st, other, r.issue.Tree, r.issue.Key, supervise.StateSuspended, supervise.SuspendedByReleased, "ses-other")
	if err := r.st.ArmPodBackstop(r.ctx, store.PodWakeBackstop{Project: "legion", Issue: r.issue.Key,
		Claim: other, Role: claim.RoleArchitect, ArmedAt: now, DueAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if missing, err := r.st.ReleasedOwnersWithNoBackstop(r.ctx, "legion"); err != nil ||
		!slices.Equal(missing, []store.ReleasedOwner{{Issue: r.issue.Key, Token: r.token}}) {
		t.Fatalf("owners with no backstop = %+v, %v; want only %s", missing, err, r.token)
	}
	r.exec(`insert into pod_wake_backstops (project, issue, role, due_at) values ('legion', $1, 'architect', $2)`,
		r.issue.Key, now.Add(time.Hour))
	if missing, err := r.st.ReleasedOwnersWithNoBackstop(r.ctx, "legion"); err != nil || len(missing) != 0 {
		t.Fatalf("owners with no backstop after the old writer's arm = %+v, %v; want none", missing, err)
	}
}

// An owner's launch tells its acceptance again only to a session that was not told it. The mark
// of whom the owner-step reached (record.Store.MarkOwnerStepTold, which the outbox writes at the
// publish by ownerToldMark) names the owner's session ses-owner at launch 1. Then:
//
//   - a ready of launch 2 in the same session, a relaunch that resumed it, tells nothing;
//   - a ready in a fresh session is told the acceptance once;
//   - a ready of a launch that does not resume the session told, where the mark names a launch
//     and no session, is told once, and a ready of the launch the mark names tells nothing;
//   - the launch after the operator's retry of the failed owner is told once, whatever session it
//     resumes, since the failure forgets the mark (workflow's forgetOwnerTold).
//
// The control: a catch-up that reads no mark tells every launch, the one that resumed the session
// told among them.
func TestALaunchTellsTheOwnersAcceptanceAgainOnlyToASessionNotToldIt(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	ready := func(r *acceptanceRig, id string, launch uint64) {
		t.Helper()
		if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", id, intake.ClaimReady{Issue: r.issue.Key, Role: claim.RoleArchitect, Launch: launch},
			ownerEngine(t, r.st, r.records, base)); err != nil {
			t.Fatalf("apply the owner's ready %s: %v", id, err)
		}
	}
	mark := func(r *acceptanceRig, told record.OwnerTold) {
		t.Helper()
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.MarkOwnerStepTold(ctx, tx, r.issue.Key, record.NoticeStep{Task: r.task, Kind: "step", Place: 5, Starts: 1}, told)
		}); err != nil {
			t.Fatalf("mark the owner-step told: %v", err)
		}
	}
	idle := ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)}

	t.Run("a relaunch that resumed the session told", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, ownerToldMarkOf(1, "ses-owner"))
		ready(r, "ready-2", 2)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the ready in the session told queued %d owner-steps, want none", told)
		}
	})
	t.Run("a fresh session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, ownerToldMarkOf(1, "ses-owner"))
		r.exec(`update claims set session = 'ses-fresh' where token = $1`, string(r.token))
		ready(r, "ready-2", 2)
		ready(r, "ready-2-again", 2)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the ready of a fresh session queued %d owner-steps, want one", told)
		}
	})
	t.Run("a launch that does not resume the session told", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, record.OwnerTold{Launch: 1})
		ready(r, "ready-1", 1)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the ready of the launch told queued %d owner-steps, want none", told)
		}
		ready(r, "ready-2", 2)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the ready of a later launch queued %d owner-steps, want one", told)
		}
	})
	t.Run("the launch after the operator's retry", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, ownerToldMarkOf(1, "ses-owner"))
		if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", "owner-failed", intake.ClaimFailed{Issue: r.issue.Key, Role: claim.RoleArchitect,
			Reason: "the launch failed", Cause: supervise.CauseDied}, ownerEngine(t, r.st, r.records, base)); err != nil {
			t.Fatalf("apply the owner's failure: %v", err)
		}
		ready(r, "ready-2", 2)
		ready(r, "ready-2-again", 2)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the ready after the retry queued %d owner-steps, want one", told)
		}
	})
}

// ownerToldMarkOf is the mark the outbox writes for a publish the listener forwarded to session,
// read from the owner's claim at launch in that session (ownerToldMark).
func ownerToldMarkOf(launch uint64, session string) record.OwnerTold {
	told, _ := ownerToldMark(supervise.Claim{Generation: launch, Session: session}, session)
	return told
}

// ownerToldMigration is the migration that adds the three told columns of step_starts.
const ownerToldMigration = 20261128211638

// A database the release before wrote, filled by plain SQL in the columns of that release, holds
// LEGION-208 at accepting on the default steps and LEGION-210 at retro, each with its open run.
// It boots on this release (Store.Migrate applies the told migration), and each issue goes on:
// the silent pass queues LEGION-208's owner-step; the test then marks it told on the new columns,
// as the outbox does at a publish (record.Store.MarkOwnerStepTold), and the root architect's
// sign_off takes LEGION-208 to its retro; LEGION-210's implementer moves it back to implementing,
// a new start that resets the told columns.
//
// The control: the same database booted with no told migration fails the mark, whose columns it
// lacks.
func TestTheOwnersAcceptanceUpgradeGoesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := store.Open(ctx, testdb.Database(t, "legion_owner_told_upgrade"))
	if err != nil {
		t.Fatalf("open the database of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(slices.Clone(all), func(migration migrations.Migration) bool {
		return migration.Version == ownerToldMigration
	}))
	pool := st.Pool()
	records := record.NewStore()
	for _, issue := range []record.Issue{
		ownerRoot(phase.Accepting, "needs_review"),
		{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-210", Title: "other",
			Phase: phase.Retro, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1},
	} {
		putOutboxIssue(t, pool, records, issue)
	}
	before := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	for _, run := range []struct {
		issue, kind string
		place       int
	}{{"LEGION-208", "step", 5}, {"LEGION-210", "retro", 0}} {
		if _, err := pool.Exec(ctx, `insert into step_starts (issue, task, kind, place, starts, agent, run, started_at, record)
			values ($1, 'default', $2, $3, 1, '', 'open', $4, jsonb_build_object('generation', 1))`, run.issue, run.kind, run.place, before); err != nil {
			t.Fatalf("seed the open run of %s with the columns of the release before: %v", run.issue, err)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("boot on this release: %v", err)
	}
	owner := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	putOwnerClaim(t, st, owner, "LEGION-208", "LEGION-208", supervise.StateIdle, "", "ses-owner")
	if _, err := pool.Exec(ctx, `update claims set step_at = $1 where token = $2`, before, string(owner)); err != nil {
		t.Fatalf("seed the owner's last step: %v", err)
	}
	now := time.Now().UTC()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return now }, WorkerSilence: ownerBound}, quietLogger())
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "api", id, fact, engine)
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}

	apply("owner-silent", intake.WorkerSilent{Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, LastStep: before, Bound: ownerBound})
	var told int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'kind' = 'owner-step'`).Scan(&told); err != nil || told != 1 {
		t.Fatalf("the pass after the boot queued %d owner-steps (%v), want one", told, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.MarkOwnerStepTold(ctx, tx, "LEGION-208", record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1},
			record.OwnerTold{Launch: 1, Session: "ses-owner"})
	}); err != nil {
		t.Fatalf("mark the owner-step told on the migrated columns: %v", err)
	}
	var entry record.StepEntry
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = records.OpenStep(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read the open step of LEGION-208: %v", err)
	}
	if result := apply("sign-off", intake.SignOff{Issue: "LEGION-208", By: owner, Generation: 1, Entry: entry}); result.Refusal != nil {
		t.Fatalf("the sign-off of LEGION-208 = %+v, want it taken", result.Refusal)
	}
	if result := apply("move-back", intake.BackwardMove{Issue: "LEGION-210", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a missing case"}); result.Refusal != nil {
		t.Fatalf("the move back of LEGION-210 = %+v, want it taken", result.Refusal)
	}
	for key, want := range map[string]phase.Phase{"LEGION-208": phase.Retro, "LEGION-210": phase.Implementing} {
		var at string
		if err := pool.QueryRow(ctx, `select phase from issues where key = $1`, key).Scan(&at); err != nil || phase.Phase(at) != want {
			t.Fatalf("%s stands at %s (%v) after the upgrade, want %s", key, at, err, want)
		}
	}
}
