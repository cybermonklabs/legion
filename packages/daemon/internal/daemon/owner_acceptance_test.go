package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const ownerBound = 30 * time.Minute

type acceptanceRig struct {
	ownerBase
	st    *store.Store
	issue record.Issue
	token claim.Token
	task  string
}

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

func ownerEngine(t *testing.T, st *store.Store, records record.Store, at time.Time) *workflow.Engine {
	t.Helper()
	tables, err := st.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatalf("read the pod tables: %v", err)
	}
	return workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Pods: tables, Clock: func() time.Time { return at }, WorkerSilence: ownerBound}, quietLogger(), workflowtest.Core)
}

func TestCountedOwnerSettlementWaitsBeforeWritingTheRun(t *testing.T) {
	t.Parallel()
	r, owner, run := newCountedOwnerRun(t)
	ctx := testwait.Context(t)
	ownerWriting := make(chan int, 1)
	releaseOwner := make(chan struct{})
	resumeOwner := sync.OnceFunc(func() { close(releaseOwner) })
	defer resumeOwner()
	deliveries := ownerNoticeRead{Store: r.records, before: func(tx pgx.Tx) {
		ownerWriting <- int(tx.Conn().PgConn().PID())
		<-releaseOwner
	}}
	delivery := supervise.Delivery{ID: "owner-count-contention", Task: "accept the change", Phase: phase.Accepting,
		Generation: r.issue.Generation, QueuedAt: r.at, DeliveredAt: r.at, ConfirmedAt: r.at,
		OwnerStep: &supervise.OwnerStepRun{Task: r.task, Kind: string(run.Ref.Kind()), Place: run.Ref.Position(), Starts: run.Ref.Starts()}}
	told := make(chan error, 1)
	go func() {
		told <- recordingOwnerTold(r.st, deliveries).PutClaimAndDelivery(ctx, owner, delivery)
	}()
	holder := testwait.Receive(t, "the owner delivery to write its claim and delivery", ownerWriting)

	engine := ownerCountEngine(r, r.records, nil)
	ended := make(chan error, 1)
	go func() {
		ended <- store.TransactScoped(ctx, r.pool, "settle the owner step", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			if err := r.records.MarkOwnerStepEnded(ctx, tx, run.Ref, r.at); err != nil {
				return err
			}
			return engine.EndRun(engine.OpenFact(ctx), tx, r.issue, run)
		})
	}()
	waitForCountedRunLock(t, r.pool, holder, "settlement waiting for the owner's claim", ended)
	resumeOwner()
	if err := testwait.Receive(t, "the owner delivery to mark its real run", told); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the owner's run to settle", ended); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		got, found, err := r.records.Run(ctx, tx, run.Ref)
		want := record.OwnerTold{Launch: owner.Generation, Session: owner.Session}
		if err == nil && (!found || got.Mark != record.RunEnded || got.OwnerTold != want) {
			err = fmt.Errorf("settled run %s has mark %s and told %+v, want ended and told %+v", run.Kept.ID, got.Mark, got.OwnerTold, want)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCountedSettlementFencesAClaimReplacementThroughTheWaiterWrite(t *testing.T) {
	t.Parallel()
	r, owner, run := newCountedOwnerRun(t)
	ctx := testwait.Context(t)
	var finals pendingFinals
	finals.accept(owner.Token, owner.Generation)
	if writes := finals.underWay([]claim.Token{owner.Token}); len(writes) != 0 {
		t.Fatalf("the queued final counts as %d in-flight writes before the pump starts it, want zero", len(writes))
	}
	read := make(chan int, 1)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	records := countedLaunchRead{Store: r.records, after: func(tx pgx.Tx, launches record.AgentLaunches) {
		if launches.Generation == owner.Generation && launches.Live {
			read <- int(tx.Conn().PgConn().PID())
			<-release
		}
	}}
	engine := ownerCountEngine(r, records, finals.seen)
	ended := make(chan error, 1)
	go func() {
		ended <- store.TransactScoped(ctx, r.pool, "settle before the owner relaunches", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			return engine.EndRun(engine.OpenFact(ctx), tx, r.issue, run)
		})
	}()
	holder := testwait.Receive(t, "settlement to read the live launch before writing the waiter", read)
	replacement := owner
	replacement.Generation++
	locator := *owner.Locator
	locator.Incarnation = "4242:2"
	replacement.Locator = &locator
	replaced := make(chan error, 1)
	go func() { replaced <- r.st.PutClaim(ctx, replacement) }()
	waitForCountedRunLock(t, r.pool, holder, "claim replacement waiting for the exact generation read", replaced)
	resume()
	if err := testwait.Receive(t, "settlement to write the waiter", ended); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the replacement claim to commit", replaced); err != nil {
		t.Fatal(err)
	}
	var generation int64
	var awaits []int64
	if err := r.pool.QueryRow(ctx, `select c.generation, l.awaits from claims c join step_late_counts l on l.agent = c.token
		where c.token = $1 and l.id = $2`, string(owner.Token), run.Kept.ID).Scan(&generation, &awaits); err != nil ||
		generation != 2 || !slices.Equal(awaits, []int64{1}) {
		t.Fatalf("replacement left generation %d and run %s waiting for %v (%v), want generation 2 and waiter [1]", generation, run.Kept.ID, awaits, err)
	}
}

func TestCountedComposedSettlementLetsAStartFailureReleaseTheComposition(t *testing.T) {
	t.Parallel()
	r, owner, run := newCountedOwnerRun(t)
	ctx := testwait.Context(t)
	r.exec(`insert into core_obligation_tables (core, project, state) values ('workflow', $1, '{}')`, r.issue.Project)

	replay, allowReplay := make(chan struct{}), make(chan struct{})
	resumeReplay := sync.OnceFunc(func() { close(allowReplay) })
	defer resumeReplay()
	pool := &countedReplayPool{Pool: r.pool, beforeReplay: func() {
		close(replay)
		<-allowReplay
	}}
	var events workflowcore.Events
	engine := workflow.New(r.records, workflow.Config{
		Project: r.issue.Project, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return r.at },
		OpenTotals: func(context.Context) workflow.TotalsWindow {
			return workflow.TotalsWindow{}
		},
	}, quietLogger(), func(records record.Store, engine *workflow.Engine) workflow.CoreEvents {
		adapter := workflowcore.New(records, engine)
		events = workflowcore.NewEvents(workflowcore.Runner(r.pool, adapter).WithClock(engine), adapter)
		return events
	})
	settled := make(chan error, 1)
	const eventKey = "settle-start-beside-a-live-start-failure"
	go func() {
		settled <- store.TransactScoped(ctx, pool, "settle a counted run through the composition", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			ctx = engine.OpenFact(ctx)
			return events.SettleStart(ctx, tx, r.issue.Key, eventKey, r.task, run.Ref.Place().TaskPlace(), 0, "")
		})
	}()
	select {
	case <-replay:
	case err := <-settled:
		t.Fatalf("the composed settlement answered before replaying with a claim fence: %v", err)
	case <-ctx.Done():
		t.Fatal("the composed settlement did not reach its claim-fence replay")
	}

	holding, allowFailure := make(chan int, 1), make(chan struct{})
	resumeFailure := sync.OnceFunc(func() { close(allowFailure) })
	defer resumeFailure()
	failure := make(chan error, 1)
	identity := supervise.StartObligation{Project: r.issue.Project, Issue: r.issue.Key, Generation: r.issue.Generation,
		Kind: "step", Subject: r.issue.Key + "/default/5/architect/1", Episode: 1}
	go func() {
		failure <- store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			held := startFailureClaimGate{Tx: tx, beforeClaim: func() {
				holding <- int(tx.Conn().PgConn().PID())
				<-allowFailure
			}}
			written, err := r.records.RecordLiveStartFailure(ctx, held, owner.Token, identity, owner.Generation, "late launcher failure")
			if err == nil && written {
				return errors.New("a stale start failure was recorded against the live owner")
			}
			return err
		})
	}()
	var holder int
	select {
	case holder = <-holding:
	case err := <-failure:
		t.Fatalf("the failure answered before locking the composition: %v", err)
	case <-ctx.Done():
		t.Fatal("the failure did not lock the composition")
	}
	resumeReplay()
	testwait.Until(t, "the composed settlement to wait on the failure's composition row", func() (bool, bool) {
		select {
		case err := <-settled:
			t.Fatalf("the composed settlement answered before it waited for the composition: %v", err)
		default:
		}
		var blocked bool
		if err := r.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%core_obligation_tables%'
			and $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
	resumeFailure()
	if err := testwait.Receive(t, "the stale failure to release the composition", failure); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the composed settlement to end the counted run", settled); err != nil {
		t.Fatal(err)
	}
	var mark record.StepRun
	var applied bool
	if err := r.pool.QueryRow(ctx, `select s.run, c.now > 0 from step_starts s
		join core_obligation_tables c on c.core = 'workflow' and c.project = $2
		where s.issue = $1 and s.generation = $3 and s.task = $4 and s.kind = $5 and s.place = $6 and s.starts = $7`,
		r.issue.Key, r.issue.Project, int64(run.Ref.Generation()), r.task, run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts()).Scan(&mark, &applied); err != nil ||
		mark != record.RunEnded || !applied {
		t.Fatalf("counted run %s has mark %q and composition advanced %t (%v), want ended with the composition advanced", run.Kept.ID, mark, applied, err)
	}
}

type countedReplayPool struct {
	*store.Pool
	begins       int
	beforeReplay func()
}

func (p *countedReplayPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	p.begins++
	if p.begins == 2 {
		p.beforeReplay()
	}
	return p.Pool.BeginTx(ctx, options)
}

type startFailureClaimGate struct {
	pgx.Tx
	beforeClaim func()
}

func (tx startFailureClaimGate) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "from claims") {
		tx.beforeClaim()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

type ownerNoticeRead struct {
	record.Store
	before func(pgx.Tx)
}

func (r ownerNoticeRead) RunOfNotice(ctx context.Context, tx pgx.Tx, issue string, notice record.NoticeStep) (record.Run, bool, error) {
	r.before(tx)
	return r.Store.RunOfNotice(ctx, tx, issue, notice)
}

type countedLaunchRead struct {
	record.Store
	after func(pgx.Tx, record.AgentLaunches)
}

func (r countedLaunchRead) AgentLaunches(ctx context.Context, tx pgx.Tx, token claim.Token, since uint64) (record.AgentLaunches, error) {
	launches, err := r.Store.AgentLaunches(ctx, tx, token, since)
	if err == nil {
		r.after(tx, launches)
	}
	return launches, err
}

func newCountedOwnerRun(t *testing.T) (*acceptanceRig, supervise.Claim, record.Run) {
	t.Helper()
	r := newOwnerRig(t, ownerAt{state: supervise.StateIdle, started: time.Now().UTC().Add(-time.Minute)})
	owner, found, err := r.st.ClaimOfProject(t.Context(), "legion", r.token)
	if err != nil || !found {
		t.Fatalf("read the owner claim: found %t, error %v", found, err)
	}
	owner.Locator = &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: owner.Token, Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
	if err := r.st.PutClaim(t.Context(), owner); err != nil {
		t.Fatalf("record the owner's live launch: %v", err)
	}
	var run record.Run
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		run, found, err = r.records.LatestRun(ctx, tx, r.issue.Key, record.StepPlace{Task: r.task, Kind: record.PlaceStep, Place: 5})
		if err != nil || !found {
			return fmt.Errorf("read the open acceptance: found %t, error %v", found, err)
		}
		start := record.StartTotals{Generation: 1, Live: true, FromZero: 2,
			Read: &record.LaunchRead{At: run.StartedAt, Totals: shimwire.Totals{Read: 1}}}
		if err := r.records.KeepStartTotals(ctx, tx, run.Ref, start); err != nil {
			return err
		}
		run.StartTotals = &start
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r, owner, run
}

func ownerCountEngine(r *acceptanceRig, records record.Store, finalSeen func(record.LaunchKey) bool) *workflow.Engine {
	return workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return r.at }, FinalSeen: finalSeen, OpenTotals: func(context.Context) workflow.TotalsWindow {
			return workflow.TotalsWindow{}
		}}, quietLogger(), workflowtest.Core)
}

func waitForCountedRunLock(t *testing.T, pool *store.Pool, holder int, what string, done <-chan error) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		select {
		case err := <-done:
			t.Fatalf("%s: transaction returned before it blocked: %v", what, err)
		default:
		}
		var blocked bool
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%claims%'
			and $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked, blocked
	})
}

func ownerRoot(at phase.Phase, status string) record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "root", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 1}
}

func ownerChild() record.Issue {
	return record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Parent: new("LEGION-208"), Title: "child", Phase: phase.Accepting, Generation: 1, Status: "needs_review",
		Rank: "V", LastDispatchSeq: 1}
}

type ownerBase struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	at      time.Time
}

func newOwnerBase(t *testing.T, issues ...record.Issue) ownerBase {
	t.Helper()
	b := ownerBase{t: t, ctx: context.Background(), pool: isolatedOutboxPool(t), records: record.NewStore(),
		at: time.Now().UTC().Truncate(time.Second)}
	for _, issue := range issues {
		putOutboxIssue(t, b.pool, b.records, issue)
	}
	return b
}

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

func putOwnerClaim(t *testing.T, st *store.Store, token claim.Token, tree, issue string, state supervise.ClaimState,
	by supervise.SuspendSource, session string) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue,
		Role: claim.RoleArchitect, TreeEpoch: 1, Generation: 1, ServingGeneration: 1, State: state, SuspendedBy: by,
		Session: session, SessionFile: "/tmp/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()}); err != nil {
		t.Fatalf("seed the claim of %s's own architect: %v", issue, err)
	}
}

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

func ownerRunner(pool *store.Pool, records record.Store, publisher outboxNotices, sup *supervisor, now func() time.Time) *outbox {
	return &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
}

func architectStarts(t *testing.T, pool *store.Pool, key string) int {
	t.Helper()
	var starts int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
		and payload->>'role' = 'architect'`, key).Scan(&starts); err != nil {
		t.Fatalf("count the starts of %s's architect: %v", key, err)
	}
	return starts
}

func (r *acceptanceRig) release() { r.releaseWith(time.Hour) }

func (r *acceptanceRig) releaseWith(backstop time.Duration) {
	r.t.Helper()
	runner := &outbox{pool: r.pool, records: r.records, project: "legion", dispatchProject: "LEGION", trees: r.st,
		log: quietLogger(), backstop: backstop, now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.armBackstops(r.ctx, r.issue); err != nil {
		r.t.Fatalf("arm the release's backstops: %v", err)
	}
}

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
				if _, err := old.Migrate(legacy.ctx); err != nil {
					t.Fatalf("upgrade the released owner's run with no plan rows: %v", err)
				}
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

func TestATakenOwnerStepTaskRecordsWhomTheStepReached(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	idle := ownerAt{state: supervise.StateIdle, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)}
	ready := func(r *acceptanceRig, id string, launch uint64) {
		t.Helper()
		if _, err := intake.ApplyFact(r.ctx, r.pool, "supervise", id, intake.ClaimReady{Issue: r.issue.Key, Role: claim.RoleArchitect, Launch: launch},
			ownerEngine(t, r.st, r.records, base)); err != nil {
			t.Fatalf("apply the owner's ready %s: %v", id, err)
		}
	}
	write := func(t *testing.T, r *acceptanceRig, confirmed bool) {
		t.Helper()
		c, found, err := r.st.ReadClaim(r.ctx, r.token)
		if err != nil || !found {
			t.Fatalf("read the owner's claim: found %t, %v", found, err)
		}
		run := supervise.OwnerStepRun{Task: r.task, Kind: "step", Place: 5, Starts: 1}
		d := supervise.Delivery{ID: "outbox:9", Task: "Accept the widget.", Phase: phase.Accepting, Generation: 1, OwnerStep: &run,
			MinPluginContract: 1, QueuedAt: base.Add(-time.Second)}
		if confirmed {
			d.ConfirmedAt = base
		}
		c.Pending = &d
		if err := recordingOwnerTold(r.st, r.records).PutClaimAndDelivery(r.ctx, supervise.StoredClaim(c), d); err != nil {
			t.Fatalf("write the owner's claim with its owner-step task: %v", err)
		}
	}
	t.Run("a relaunch that resumed the session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		write(t, r, true)
		ready(r, "ready-2", 2)
		if told, _ := r.told(); told != 0 {
			t.Fatalf("the ready of the session that took the owner-step task queued %d owner-steps, want none", told)
		}
	})
	t.Run("a fresh session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		write(t, r, true)
		r.exec(`update claims set session = 'ses-fresh' where token = $1`, string(r.token))
		ready(r, "ready-2", 2)
		if told, _ := r.told(); told != 1 {
			t.Fatalf("the ready of a fresh session queued %d owner-steps, want one", told)
		}
	})
	t.Run("a task no turn confirmed records nothing", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		write(t, r, false)
		var session string
		if err := r.pool.QueryRow(r.ctx, `select owner_told_session from step_starts where issue = $1 and kind = 'step' and place = 5 and starts = 1`,
			r.issue.Key).Scan(&session); err != nil {
			t.Fatalf("read whom the owner step reached: %v", err)
		}
		if session != "" {
			t.Fatalf("the write of an unconfirmed owner-step task recorded the step reached session %q, want nobody", session)
		}
	})
}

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

func ownerToldMarkOf(launch uint64, session string) record.OwnerTold {
	told, _ := ownerToldMark(supervise.Claim{Generation: launch, Session: session}, session)
	return told
}

const ownerToldMigration = 20261128211638

const stepRunsMigration = 20261207052831

const legacyReviewerRunsMigration = 20261210084214

const generationBoundsMigration = 20261215102522

const signOffTimeMigration = 20261217084900

const noRoundCountMigration = 20261217084908

const ownerPlanSelectionMigration = 20261221115720

func TestTheOwnersAcceptanceUpgradeGoesOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, _ := storeWithholding(t, "legion_owner_told_upgrade", ownerToldMigration, stepRunsMigration,
		legacyReviewerRunsMigration, generationBoundsMigration, signOffTimeMigration, noRoundCountMigration,
		ownerPlanSelectionMigration, attestationBlockIdentityStamp)
	pool := st.Pool()
	records := record.NewStore()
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
		Clock: func() time.Time { return now }, WorkerSilence: ownerBound}, quietLogger(), workflowtest.Core)
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "api", id, fact, engine)
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}

	apply("owner-ready", intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleArchitect, Launch: 1})
	var told int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'kind' = 'owner-step'`).Scan(&told); err != nil || told != 1 {
		t.Fatalf("the owner's ready after the boot queued %d owner-steps (%v), want one", told, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return markOwnerStepTold(ctx, tx, records, "LEGION-208",
			record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}, record.OwnerTold{Launch: 1, Session: "ses-owner"})
	}); err != nil {
		t.Fatalf("mark the owner-step told on the migrated columns: %v", err)
	}
	var entry record.StepEntry
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, records, "LEGION-208")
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
