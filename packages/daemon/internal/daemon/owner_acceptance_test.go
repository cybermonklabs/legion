package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// ownerBound is the silence bound of the owner's tests below (config.Config.WorkerSilence).
const ownerBound = 30 * time.Minute

// acceptanceRig is LEGION-208, a root of its own, standing at its acceptance on the default steps
// with the run of step 5 open since started, and its own architect's claim, the owner of the
// acceptance, in the state the case gives it, its last step at stepped. task is the task the
// plan's rows name, "default" for a run with no plan rows.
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
	planRows         bool
}

func newOwnerRig(t *testing.T, at ownerAt) *acceptanceRig {
	t.Helper()
	issue := ownerRoot(phase.Accepting, "needs_review")
	base := newOwnerBase(t)
	r := &acceptanceRig{ownerBase: base, issue: issue,
		token: mustClaimToken(t, issue.Key, claim.RoleArchitect), task: "default"}
	if at.planRows {
		r.task = "a"
		r.seedPlan()
	}
	putOutboxIssue(t, r.pool, r.records, issue)
	r.st = outboxTreeStore(t, r.pool, issue.Key)
	putOwnerClaim(t, r.st, r.token, issue.Tree, issue.Key, at.state, at.by, "ses-owner")
	r.exec(`update claims set step_at = $1 where token = $2`, at.stepped, string(r.token))
	seedAcceptanceRun(t, r.pool, issue.Key, r.task, 1, r.token, record.RunOpen, at.started)
	return r
}

// seedPlan writes the default steps as the issue's owner-given plan, task a waiting for the
// issue's seed (seedIssueAt) to place it at its acceptance, step 5.
func (r *acceptanceRig) seedPlan() {
	r.t.Helper()
	v := record.PlanVersion{Issue: r.issue.Key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: r.token, GivenAt: time.Now().UTC()}
	task := record.PlanTask{Issue: r.issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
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
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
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
		Pods: tables, Clock: func() time.Time { return at }, WorkerSilence: ownerBound}, quietLogger(), workflowtest.Core)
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

// ownerBaseBeforeRuns holds the schema before the step runs' migration. Its callers write
// historical issues and runs with that schema's columns, then migrate before any current reader.
func ownerBaseBeforeRuns(t *testing.T, issues ...record.Issue) (ownerBase, *store.Store) {
	t.Helper()
	st, _ := storeBefore(t, migrationsFrom(t, stepRunsMigrationSuffix)...)
	b := ownerBase{t: t, ctx: context.Background(), pool: st.Pool(), records: record.NewStore(),
		at: time.Now().UTC().Truncate(time.Second)}
	for _, issue := range issues {
		if _, err := b.pool.Exec(b.ctx, `insert into issues
			(key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, repo, default_branch, github_repo)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
			issue.Key, issue.Tree, issue.Parent, issue.Project, issue.Title, string(issue.Phase), int64(issue.Generation),
			issue.Status, issue.Rank, issue.LastDispatchSeq, issue.Repo, issue.DefaultBranch, issue.GitHubRepo); err != nil {
			t.Fatalf("seed %s before the step runs' migration: %v", issue.Key, err)
		}
	}
	return b, st
}

// Leave the sign-off requeue out while a fixture exercises an earlier boot repair.
func migrateOwnerFixtureBeforeSignoff(t *testing.T, st *store.Store) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return m.Version < stepRunsMigration || m.Version >= signoffNoticeMigrationVersion
	}))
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

// seedAcceptanceRun dates the acceptance's first run from the issue's seed (seedIssueAt), or starts the next run after its
// predecessor ended. It keeps the store-issued identity and the exact requested attempt and claim.
func seedAcceptanceRun(t *testing.T, pool *store.Pool, key, task string, starts int64, agent claim.Token, mark record.StepRun, started time.Time) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		place := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 5}
		run, found, err := records.LatestRun(ctx, tx, key, place)
		if err != nil {
			return err
		}
		if !found || run.Ref.Starts() != starts {
			if found && (run.Ref.Starts()+1 != starts || run.Mark != record.RunEnded) {
				return fmt.Errorf("before attempt %d the acceptance stands at %+v", starts, run)
			}
			run, err = records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task),
				record.TaskPlace{Kind: record.PlaceStep, Position: 5}, record.RunStart{Claim: agent, StartedAt: started,
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: workflow.StepID(key, 1, place, ref.Starts()), Task: task, Step: 5, Kind: record.PlaceStep,
							Role: "acceptance", Agent: string(agent), Generation: 1, StartedAt: &started}
					}})
			if err != nil {
				return err
			}
		}
		if run.Ref.Starts() != starts || run.Claim != agent || run.Ref.Generation() != 1 {
			return fmt.Errorf("the acceptance's run %+v does not name attempt %d under %s at generation 1", run, starts, agent)
		}
		ref := run.Ref
		if _, err := tx.Exec(ctx, `update step_starts set started_at = $7, record = jsonb_set(record, '{started_at}', to_jsonb($7::timestamptz))
			where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
			ref.Issue(), int64(ref.Generation()), ref.Task().String(), ref.Kind(), ref.Position(), ref.Starts(), started); err != nil {
			return err
		}
		if mark == record.RunEnded && run.Mark == record.RunOpen {
			_, _, err = records.EndRun(ctx, tx, ref, "")
			return err
		}
		if run.Mark != mark {
			return fmt.Errorf("the acceptance's run %v is %s, want %s", ref, run.Mark, mark)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed run %d of %s's acceptance: %v", starts, key, err)
	}
}

// ownerRunner is the daemon's executor over pool and records on the clock now, with publisher
// answering each publish and sup supervising the owner's claim.
func ownerRunner(pool *store.Pool, records record.Store, publisher outboxNotices, sup *supervisor, now func() time.Time) *outbox {
	return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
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
		log: quietLogger(), backstop: backstop, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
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
// background work. The same sweep before the bound has passed mints none for the owner. A later
// run of LEGION-1's acceptance, with the owner still silent, is a fact under another id. A phase
// worker's silence is minted as before.
//
// The control: tellSilentPhaseWorkers with its append of a silent architect to the owners dropped,
// and the architect branch's continue kept, skips every architect's claim and mints the tester's
// fact alone.
func TestTheSweepMintsAnOwnersSilenceOverItsOpenAcceptance(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	idle := func(issue string, role claim.Role) supervise.Claim {
		return supervise.Claim{Token: mustClaimToken(t, issue, role), Issue: issue, Role: role, Generation: 4, State: supervise.StateIdle,
			Step: supervise.StepRecord{At: start.Add(-time.Hour)}}
	}
	background := idle("LEGION-4", claim.RoleArchitect)
	background.ActivityBackground = true
	claims := []supervise.Claim{idle("LEGION-1", claim.RoleArchitect), idle("LEGION-2", claim.RoleArchitect), background, idle("LEGION-5", claim.RoleTester)}
	acceptance := record.StepPlace{Task: "default", Kind: "step", Place: 5}
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	// begin starts a run of key's acceptance at start under its own architect, as the store keeps
	// it, and answers it as the store reads it.
	begin := func(key string) record.Run {
		t.Helper()
		var run record.Run
		if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
			steps := slices.Clone(record.TodaysSteps)
			for i := range steps {
				steps[i].Issue, steps[i].Generation = key, 1
			}
			stored, err := records.Plan(ctx, tx, key, 1)
			if err != nil {
				return err
			}
			if stored == nil {
				if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: start},
					[]record.PlanTask{{Issue: key, Generation: 1, Task: "default", BlockText: "The project's default steps.", StepsByDefault: true, State: record.TaskWaiting}},
					record.NameAgents(nil, nil, nil, steps)); err != nil {
					return err
				}
				stored, err = records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
			}
			task, found := stored.TaskOf(planwords.DefaultTask)
			if !found {
				t.Fatalf("read task %s of %s at generation 1: the plan holds no such task", planwords.DefaultTask, key)
			}
			run, err = records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: acceptance.Kind, Position: acceptance.Place}, record.RunStart{Claim: mustClaimToken(t, key, claim.RoleArchitect),
				StartedAt: start, Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "default", Step: 5, Kind: "step", Generation: 1}
				}})
			return err
		}); err != nil {
			t.Fatalf("start the run of %s's acceptance: %v", key, err)
		}
		return run
	}
	runs := map[string]record.Run{"LEGION-1": begin("LEGION-1"), "LEGION-4": begin("LEGION-4")}
	clock := &heldClock{at: start.Add(ownerBound / 2)}
	var minted []sweptFact
	// The supervisor's store answers the tester's read of the issues waiting on another issue
	// (issuesReleasedForWait), none here. The open runs are the store's own read
	// (workflowRuntime.openRuns).
	s := &supervision{cfg: config.Config{WorkerSilence: ownerBound, WorkerBackground: 4 * time.Hour}, log: quietLogger(),
		plan: plan{clock: clock}, supervisor: &supervisor{store: outboxTreeStore(t, pool)},
		applySweepFacts: func(_ context.Context, facts []sweptFact) error {
			minted = append(minted, facts...)
			return nil
		},
		openRuns: (&workflowRuntime{pool: pool, records: records}).openRuns,
	}
	ownerFacts := func() []sweptFact {
		var owners []sweptFact
		for _, fact := range minted {
			if silent, ok := fact.Fact.(intake.WorkerSilent); ok && silent.Role == claim.RoleArchitect {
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
		Fact: intake.WorkerSilent{Issue: "LEGION-1", Role: claim.RoleArchitect, Generation: owner.ServingRun(), LastStep: owner.Step.At, Bound: ownerBound}}
	if owners := ownerFacts(); len(owners) != 1 || owners[0] != want {
		t.Fatalf("the sweep past the bound minted the owners' silences %+v, want LEGION-1's alone, %+v", owners, want)
	}
	if !slices.ContainsFunc(minted, func(fact sweptFact) bool {
		silent, ok := fact.Fact.(intake.WorkerSilent)
		return ok && silent.Role == claim.RoleTester
	}) {
		t.Fatalf("the sweep minted %+v, want the tester's silence beside the owner's", minted)
	}

	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := records.EndRun(ctx, tx, runs["LEGION-1"].Ref, "")
		return err
	}); err != nil {
		t.Fatalf("end LEGION-1's first run of its acceptance: %v", err)
	}
	if later := begin("LEGION-1"); later.Ref.Starts() != 2 {
		t.Fatalf("the later run of LEGION-1's acceptance = %+v, want its second", later.Ref)
	}
	minted = nil
	s.tellSilentPhaseWorkers(context.Background(), claims)
	if owners := ownerFacts(); len(owners) != 1 || owners[0].ID == want.ID {
		t.Fatalf("the sweep over a later run of LEGION-1's acceptance minted %+v, want one owner's silence under another id than %s", owners, want.ID)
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
			var r *acceptanceRig
			if tc.planRows {
				r = newOwnerRig(t, ownerAt{state: supervise.StateSuspended, by: supervise.SuspendedByReleased,
					stepped: base.Add(-3 * time.Hour), started: base.Add(-2 * time.Hour), planRows: true})
			} else {
				issue := ownerRoot(phase.Accepting, "needs_review")
				legacy, old := ownerBaseBeforeRuns(t, issue)
				token := mustClaimToken(t, issue.Key, claim.RoleArchitect)
				if _, err := legacy.pool.Exec(legacy.ctx, `insert into step_starts
					(issue, task, kind, place, starts, agent, run, started_at, record)
					values ($1, 'default', 'step', 5, 1, $2, 'open', $3, jsonb_build_object('generation', 1))`,
					issue.Key, string(token), base.Add(-2*time.Hour)); err != nil {
					t.Fatalf("seed the released owner's run with no plan rows in the earlier schema: %v", err)
				}
				migrateOwnerFixtureBeforeSignoff(t, old)
				r = &acceptanceRig{ownerBase: legacy, st: outboxTreeStore(t, legacy.pool, issue.Key), issue: issue, token: token, task: "default"}
				putOwnerClaim(t, r.st, token, issue.Tree, issue.Key, supervise.StateSuspended, supervise.SuspendedByReleased, "ses-owner")
				r.exec(`update claims set step_at = $1 where token = $2`, base.Add(-3*time.Hour), string(token))
			}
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

// A forward admitted to one launch is not proof that a resumed session read the notice before
// that launch ended. A new launch gets the outstanding acceptance once, even when it resumes
// the session. The launch already told and an older session-only receipt still suppress repeats.
// An operator retry clears the mark, so its launch also gets the outstanding acceptance.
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
			return markOwnerStepTold(ctx, tx, r.records, r.issue.Key,
				record.NoticeStep{Task: r.task, Kind: "step", Place: 5, Starts: 1}, told)
		}); err != nil {
			t.Fatalf("mark the owner-step told: %v", err)
		}
	}
	idle := ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)}

	t.Run("a relaunch that resumed the session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, ownerToldMarkOf(1, "ses-owner"))
		ready(r, "ready-2", 2)
		ready(r, "ready-2-again", 2)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("a replacement in the same session queued %d owner-steps, want one", told)
		}
	})
	t.Run("the same registration", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, ownerToldMarkOf(1, "ses-owner"))
		ready(r, "ready-1", 1)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("readiness at the launch already told queued %d owner-steps, want none", told)
		}
	})
	t.Run("a legacy receipt that named only the session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, record.OwnerTold{Session: "ses-owner"})
		ready(r, "ready-2", 2)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("a legacy receipt of the same session queued %d owner-steps, want none", told)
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

func TestAReplacementReadyBeforeTheOldNoticeSettlesStillGetsTheAcceptance(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Second)
	r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, stepped: now, started: now})
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, ownerStepOf("default", 1, 0), now))
	owner, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("read the owner: found %t, error %v", found, err)
	}
	publisher := &registeredReplyHook{}
	publisher.afterStored = func(registration notify.Registration) error {
		if registration.Launch != owner.Generation {
			return nil
		}
		replacement := owner
		replacement.Generation++
		replacement.ServingGeneration = replacement.Generation
		if err := r.st.PutClaim(r.ctx, replacement); err != nil {
			return fmt.Errorf("record the replacement: %w", err)
		}
		if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", "replacement-ready-before-publish-answer",
			intake.ClaimReady{Issue: r.issue.Key, Role: claim.RoleArchitect, Launch: replacement.Generation},
			ownerEngine(t, r.st, r.records, now)); err != nil {
			return fmt.Errorf("apply the replacement's ready: %w", err)
		}
		if queued, _ := r.told(); queued != 1 {
			t.Errorf("while the old publish is in flight, %d acceptance notices are queued, want the original row only", queued)
		}
		return nil
	}
	run := func(registered supervise.Claim, at time.Time) {
		t.Helper()
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		if _, _, err := createPinnedForTest(t, sup, r.ctx, registered, ""); err != nil {
			t.Fatalf("supervise launch %d: %v", registered.Generation, err)
		}
		if err := ownerRunner(r.pool, r.records, publisher, sup, func() time.Time { return at }).RunOnce(r.ctx); err != nil {
			t.Fatalf("run the outbox at launch %d: %v", registered.Generation, err)
		}
	}
	run(owner, now)
	if queued, _ := r.told(); queued != 1 {
		t.Errorf("after the old publish returned, %d acceptance notices are queued, want one owed to the replacement", queued)
	}
	if at := noticeEndedOf(t, r.pool, r.issue.Key, 1); !at.IsZero() {
		t.Errorf("the old forward ended the notice at %v before the replacement received it", at)
	}
	replacement, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil || !found || replacement.Generation != owner.Generation+1 {
		t.Fatalf("the replacement did not finish ready before settlement: %+v, found %t, error %v", replacement, found, err)
	}
	run(replacement, now.Add(time.Minute))
	want := []notify.Registration{{Session: owner.Session, Launch: owner.Generation}, {Session: replacement.Session, Launch: replacement.Generation}}
	if !slices.Equal(publisher.registered, want) {
		t.Fatalf("without the silence sweep, the publishes reached %+v, want %+v", publisher.registered, want)
	}
	if queued, _ := r.told(); queued != 0 {
		t.Fatalf("after the replacement receives its acceptance, %d notices are still queued", queued)
	}
	var got record.OwnerTold
	if err := r.pool.QueryRow(r.ctx, `select owner_told_launch, owner_told_session from step_starts
		where issue = $1 and task = 'default' and place = 5 and starts = 1`, r.issue.Key).
		Scan(&got.Launch, &got.Session); err != nil || got != (record.OwnerTold{Launch: replacement.Generation, Session: replacement.Session}) {
		t.Fatalf("durable receipt = %+v (%v), want the replacement %s at launch %d", got, err, replacement.Session, replacement.Generation)
	}
}

type registeredReplyHook struct {
	outboxPublisher
	registered  []notify.Registration
	afterStored func(notify.Registration) error
}

func (p *registeredReplyHook) PublishRegistered(ctx context.Context, topic, message string, payload any, key string, registration notify.Registration) (string, error) {
	holder, err := p.outboxPublisher.PublishRegistered(ctx, topic, message, payload, key, registration)
	if err != nil {
		return holder, err
	}
	p.registered = append(p.registered, registration)
	return holder, p.afterStored(registration)
}

// markOwnerStepTold records the recipient of notice, refusing a notice with no stored run.
func markOwnerStepTold(ctx context.Context, tx pgx.Tx, records record.Store, issue string, notice record.NoticeStep, told record.OwnerTold) error {
	run, found, err := records.RunOfNotice(ctx, tx, issue, notice)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("the store holds no run of the owner-step")
	}
	return records.MarkOwnerStepTold(ctx, tx, run.Ref, told)
}

// ownerToldMarkOf is the mark the outbox writes for a publish the listener forwarded to session,
// read from the owner's claim at launch in that session (ownerToldMark).
func ownerToldMarkOf(launch uint64, session string) record.OwnerTold {
	told, _ := ownerToldMark(supervise.NoticeRegistration{Generation: launch, Session: session}, session)
	return told
}

// seedAcceptanceReview supplies the completed review for a fixture that starts at acceptance.
func seedAcceptanceReview(t *testing.T, pool *store.Pool, issue string) string {
	t.Helper()
	const head = "b0dc4ca5cb2e8aafa69f09b256be02d69eb8d5ef"
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{
			Issue:         issue,
			Role:          claim.RoleReviewer,
			HandoffCommit: head,
			Decision:      &record.ReviewDecision{State: "approved", Head: head},
			CompletedAt:   time.Now().Add(-time.Minute),
		})
	}); err != nil {
		t.Fatalf("record the completed review of %s: %v", issue, err)
	}
	return head
}

// ownerToldMigration is the migration that adds the three told columns of step_starts.
const ownerToldMigration = 20261128211638

// stepRunsMigration is the migration that makes step_starts one row for each run of a step, which
// stands above the told migration, so the release before the told migration holds none of it.
const stepRunsMigration = 20261207052831

// legacyReviewerRunsMigration is the migration that writes the ended run of a reviewer's step that
// no start recorded, on the run rows the step runs make (20261210084214_legacy_reviewer_runs), so
// it stands above the told migration too, the release before holds none of it, and it applies only
// after the step runs.
const legacyReviewerRunsMigration = 20261210084214

// generationBoundsMigration bounds step_starts.generation, a column the step runs add
// (20261215102522_plan_run_generation_bounds), so it applies only after the step runs and the
// release before holds none of it either.
const generationBoundsMigration = 20261215102522

// signOffTimeMigration adds the moment of each sign-off to step_sign_offs, a table the step runs
// make (20261217084900_step_sign_off_time), so it applies only after the step runs and the release
// before holds none of it either.
const signOffTimeMigration = 20261217084900

// noRoundCountMigration drops the round counts of phases and plan_tasks
// (20261217084908_no_round_count), columns the step runs copy, so it applies only after the step
// runs; the release before writes those columns.
const noRoundCountMigration = 20261217084908

// ownerPlanSelectionMigration reads each run's generation and plan version, columns the step runs
// add to step_starts (20261221115720_experiment_owner_plan_selections), so it applies only after
// the step runs.
const ownerPlanSelectionMigration = 20261221115720

// A database the release before wrote, filled by plain SQL in the columns of that release, holds
// one issue at accepting on the default steps and another at retro, each with its open run that
// an earlier release started with no agent. The told columns and step-run backfill let the
// silent pass queue the acceptance and mark it told (record.Store.MarkOwnerStepTold). The
// sign-off migration leaves that pending notice alone. The root architect's sign_off takes the
// accepting issue to its retro; the other issue's implementer moves it back to implementing.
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
	withheld := func(migration migrations.Migration) bool {
		return migration.Version == ownerToldMigration || migration.Version == stepRunsMigration ||
			migration.Version == legacyReviewerRunsMigration || migration.Version == generationBoundsMigration ||
			migration.Version == signOffTimeMigration || migration.Version == noRoundCountMigration ||
			migration.Version == ownerPlanSelectionMigration || migration.Version == signoffNoticeMigrationVersion
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(slices.Clone(all), withheld))
	pool := st.Pool()
	records := record.NewStore()
	// The two issues in the release before's columns, as that release writes them: it names no
	// issues.issue_state and no plan task column the step runs add (plan_tasks.hold_origin_unknown),
	// so no writer of this release seeds them. Neither holds plan rows: the step runs' fill writes
	// each its plan of one task, default, of today's steps, standing where it stands.
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, default_branch, github_repo) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'accepting', 1, 'needs_review', 'U', 1, 'acme/widgets', 'main', 'acme/widgets'),
		('LEGION-210', 'LEGION-210', 'LEGION', 'other', 'retro', 1, 'in_progress', 'V', 1, 'acme/widgets', 'main', 'acme/widgets')`); err != nil {
		t.Fatalf("seed the issues with the columns of the release before: %v", err)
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
	applyMigrationsByHand(t, st, slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return !withheld(m) || m.Version == signoffNoticeMigrationVersion
	}))
	owner := mustClaimToken(t, "LEGION-208", claim.RoleArchitect)
	putOwnerClaim(t, st, owner, "LEGION-208", "LEGION-208", supervise.StateIdle, "", "ses-owner")
	if _, err := pool.Exec(ctx, `update claims set step_at = $1 where token = $2`, before, string(owner)); err != nil {
		t.Fatalf("seed the owner's last step: %v", err)
	}
	now := time.Now().UTC()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return now }, WorkerSilence: ownerBound}, quietLogger(), workflowtest.Core)
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "api", id, fact, engine)
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}

	if before := signoffMigrationOwnerRows(t, pool); len(before) != 0 {
		t.Fatalf("before the silent pass, owner-steps are queued for %v, want none", signoffMigrationIssues(before))
	}
	apply("owner-silent", intake.WorkerSilent{Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 1, LastStep: before, Bound: ownerBound})
	queued := signoffMigrationOwnerRows(t, pool)
	if len(queued) != 1 || queued[0].Issue != "LEGION-208" {
		t.Fatalf("the silent pass queued owner-steps for %v, want one for LEGION-208", signoffMigrationIssues(queued))
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return markOwnerStepTold(ctx, tx, records, "LEGION-208",
			record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}, record.OwnerTold{Launch: 1, Session: "ses-owner"})
	}); err != nil {
		t.Fatalf("mark the owner-step told on the migrated columns: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("upgrade to commit-bound sign-off: %v", err)
	}
	if after := signoffMigrationOwnerRows(t, pool); len(after) != 1 || after[0].ID != queued[0].ID {
		t.Fatalf("the sign-off migration left owner-steps %+v, want only row %d from the silent pass", after, queued[0].ID)
	}
	var entry record.StepEntry
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, records, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read the open step of LEGION-208: %v", err)
	}
	head := seedAcceptanceReview(t, pool, "LEGION-208")
	if result := apply("sign-off", intake.SignOff{Issue: "LEGION-208", By: owner, Generation: 1, Entry: entry, Commit: head}); result.Refusal != nil {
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
