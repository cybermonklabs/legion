package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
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
	stepped, started time.Time
}

func newOwnerRig(t *testing.T, at ownerAt) *acceptanceRig {
	t.Helper()
	issue := ownerRoot(phase.Accepting, "needs_review")
	base := newOwnerBase(t)
	r := &acceptanceRig{ownerBase: base, issue: issue,
		token: mustClaimToken(t, issue.Key, claim.RoleArchitect), task: "default"}
	putOutboxIssue(t, r.pool, r.records, issue)
	r.st = outboxTreeStore(t, r.pool, issue.Key)
	putOwnerClaim(t, r.st, r.token, issue.Tree, issue.Key, at.state, "ses-owner")
	r.exec(`update claims set step_at = $1 where token = $2`, at.stepped, string(r.token))
	seedAcceptanceRun(t, r.pool, issue.Key, r.task, 1, r.token, record.RunOpen, at.started)
	return r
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
		Pods: tables, Clock: func() time.Time { return at }}, quietLogger(), workflowtest.Core)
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

func putOwnerClaim(t *testing.T, st *store.Store, token claim.Token, tree, issue string, state supervise.ClaimState, session string) {
	t.Helper()
	if _, err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: issue,
		Role: claim.RoleArchitect, Generation: 1, ServingGeneration: 1, State: state,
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
		if _, err := tx.Exec(ctx, `update retained_runs set started_at = $7, record = jsonb_set(record, '{started_at}', to_jsonb($7::timestamptz))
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

func ownerRunner(pool *store.Pool, records record.Store, publisher notify.Roles, sup *supervisor, now func() time.Time) *outbox {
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

func (r *acceptanceRig) told() int {
	r.t.Helper()
	var told int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'owner-step'`,
		r.issue.Key).Scan(&told); err != nil {
		r.t.Fatalf("count the owner-steps: %v", err)
	}
	return told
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
		if told := r.told(); told != 0 {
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
		if told := r.told(); told != 1 {
			t.Fatalf("the ready of a fresh session queued %d owner-steps, want one", told)
		}
	})
	t.Run("a launch that does not resume the session told", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		mark(r, record.OwnerTold{Launch: 1})
		ready(r, "ready-1", 1)
		if told := r.told(); told != 0 {
			t.Fatalf("the ready of the launch told queued %d owner-steps, want none", told)
		}
		ready(r, "ready-2", 2)
		if told := r.told(); told != 1 {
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
		if told := r.told(); told != 1 {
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
	put := func(t *testing.T, r *acceptanceRig, confirmed bool, kept []byte) error {
		t.Helper()
		c, found, err := r.st.ReadClaim(r.ctx, r.token)
		if err != nil || !found {
			t.Fatalf("read the owner's claim: found %t, %v", found, err)
		}
		run := supervise.OwnerStepRun{Task: r.task, Kind: "step", Place: 5, Starts: 1}
		d := supervise.Delivery{ID: "outbox:9", Task: "Accept the widget.", Phase: phase.Accepting, Generation: 1, OwnerStep: &run,
			MinPluginContract: 1, QueuedAt: base.Add(-time.Second), Kept: kept}
		if confirmed {
			d.ConfirmedAt = base
		}
		c.Pending = &d
		_, err = recordingOwnerTold(r.st, r.records).PutClaimAndDelivery(r.ctx, supervise.StoredClaim(c), d)
		return err
	}
	write := func(t *testing.T, r *acceptanceRig, confirmed bool, kept []byte) {
		t.Helper()
		if err := put(t, r, confirmed, kept); err != nil {
			t.Fatalf("write the owner's claim with its owner-step task: %v", err)
		}
	}
	t.Run("a relaunch that resumed the session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		write(t, r, true, nil)
		ready(r, "ready-2", 2)
		if told := r.told(); told != 0 {
			t.Fatalf("the ready of the session that took the owner-step task queued %d owner-steps, want none", told)
		}
	})
	t.Run("a fresh session", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		write(t, r, true, nil)
		r.exec(`update claims set session = 'ses-fresh' where token = $1`, string(r.token))
		ready(r, "ready-2", 2)
		if told := r.told(); told != 1 {
			t.Fatalf("the ready of a fresh session queued %d owner-steps, want one", told)
		}
	})
	t.Run("a task no turn confirmed records nothing", func(t *testing.T) {
		t.Parallel()
		r := newOwnerRig(t, idle)
		write(t, r, false, nil)
		var session string
		if err := r.pool.QueryRow(r.ctx, `select owner_told_session from retained_runs where issue = $1 and kind = 'step' and place = 5 and starts = 1`,
			r.issue.Key).Scan(&session); err != nil {
			t.Fatalf("read whom the owner step reached: %v", err)
		}
		if session != "" {
			t.Fatalf("the write of an unconfirmed owner-step task recorded the step reached session %q, want nobody", session)
		}
	})
	for held, pass := range longPasses {
		t.Run("a task that holds a person's answer too, during a pass "+held, func(t *testing.T) {
			t.Parallel()
			r := newOwnerRig(t, idle)
			answer := record.DecisionMark{Issue: r.issue.Key, Ref: "dispatch://" + r.issue.Key + "/ask/1", At: base,
				Decision: record.DecisionAskAnswered, Actor: "user:alice"}
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				return r.records.AddParkedDecision(ctx, tx, answer.Parked())
			}); err != nil {
				t.Fatalf("keep the person's answer: %v", err)
			}
			kept, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{answer}})
			if err != nil {
				t.Fatal(err)
			}
			write(t, r, false, kept)
			if err := duringAPass(t, r.st.Pool(), pass, func() error { return put(t, r, true, kept) }); err != nil {
				t.Fatalf("confirm the owner's task: %v", err)
			}
			var owed int
			var session string
			if err := r.pool.QueryRow(r.ctx, `select (select count(*) from parked_decisions), owner_told_session from retained_runs
				where issue = $1 and kind = 'step' and place = 5 and starts = 1`, r.issue.Key).Scan(&owed, &session); err != nil {
				t.Fatalf("read what the task told: %v", err)
			}
			if owed != 0 || session == "" {
				t.Fatalf("the confirmed task leaves %d answers owed and records the step reached session %q, want none owed and the owner's session", owed, session)
			}
		})
	}
}

func TestALatePauseStopReplayKeepsTheNewerOwnerStepMark(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	r := newOwnerRig(t, ownerAt{state: supervise.StateQueued, stepped: base.Add(-time.Minute), started: base.Add(-time.Hour)})
	stopped, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("read the stopped owner's claim: found %t, %v", found, err)
	}
	stopped.BootRelaunchCancelled = true

	step := supervise.OwnerStepRun{Task: r.task, Kind: "step", Place: 5, Starts: 1}
	olderWork := supervise.Delivery{ID: "outbox:9", Task: "Accept the widget.", Phase: phase.Accepting, Generation: 1, OwnerStep: &step,
		MinPluginContract: 1, QueuedAt: base.Add(-2 * time.Minute), ConfirmedAt: base.Add(-time.Minute)}
	newer, newerWork := stopped, olderWork
	newer.Generation, newer.State = 2, supervise.StateIdle
	newer.Session, newer.SessionFile = "ses-fresh", "/tmp/ses-fresh.jsonl"
	newer.BootRelaunchCancelled = false
	newerWork.ID, newerWork.QueuedAt, newerWork.ConfirmedAt = "outbox:10", base.Add(-time.Second), base

	checkOwnerTold := func(when string) {
		t.Helper()
		var launch int64
		var session string
		if err := r.pool.QueryRow(r.ctx, `select owner_told_launch, owner_told_session from retained_runs
			where issue = $1 and generation = 1 and task = $2 and kind = 'step' and place = 5 and starts = 1 and run = 'open'`,
			r.issue.Key, r.task).Scan(&launch, &session); err != nil {
			t.Fatalf("%s, read whom the open owner step reached: %v", when, err)
		}
		if launch != 2 || session != "ses-fresh" {
			t.Fatalf("%s, the open owner step records launch %d and session %q, want launch 2 and session %q", when, launch, session, "ses-fresh")
		}
	}
	ownerStore := recordingOwnerTold(r.st, r.records)
	if _, err := ownerStore.PutClaimAndDelivery(r.ctx, newer, newerWork); err != nil {
		t.Fatalf("write the newer owner's confirmed delivery: %v", err)
	}
	checkOwnerTold("before replay")

	if err := store.ReplayPauseStopWrite(r.ctx, pauseStopClaimOf(stopped), func(ctx context.Context) error {
		_, err := ownerStore.PutClaimAndDelivery(ctx, stopped, olderWork)
		return err
	}); err != nil {
		t.Fatalf("replay the late pause stop with its confirmed owner-step delivery: %v", err)
	}
	got, found, err := r.st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("after replay, read the owner's claim: found %t, %v", found, err)
	}
	if got.Generation != 2 || got.Pending == nil || got.Pending.ID != "outbox:10" ||
		got.Pending.Generation != 1 || !got.Pending.ConfirmedAt.Equal(base) {
		t.Fatalf("after replay, claim generation %d holds delivery %+v, want generation 2 with confirmed delivery outbox:10 for issue generation 1",
			got.Generation, got.Pending)
	}
	checkOwnerTold("after replay")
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
	putOwnerClaim(t, st, owner, "LEGION-208", "LEGION-208", supervise.StateIdle, "ses-owner")
	if _, err := pool.Exec(ctx, `update claims set step_at = $1 where token = $2`, before, string(owner)); err != nil {
		t.Fatalf("seed the owner's last step: %v", err)
	}
	now := time.Now().UTC()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
	apply := func(id string, fact intake.Fact) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(ctx, pool, "api", id, fact, engine)
		if err != nil {
			t.Fatalf("apply %s: %v", id, err)
		}
		return result
	}

	for _, key := range []string{"LEGION-208", "LEGION-210"} {
		var staged int
		if err := pool.QueryRow(ctx, `select count(*) from task_workflow_imports where issue = $1 and project = 'LEGION'`, key).Scan(&staged); err != nil || staged != 1 {
			t.Fatalf("the boot staged %d native imports of %s (%v), want one: the native import owns its tasks from then on", staged, key, err)
		}
	}
	recordOutboxWrites(t, pool)
	apply("owner-ready", intake.ClaimReady{Issue: "LEGION-208", Role: claim.RoleArchitect, Launch: 1})
	var told int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'kind' = 'owner-step'`).Scan(&told); err != nil || told != 0 {
		t.Fatalf("the owner's ready after the boot queued %d owner-steps (%v), want none: Dispatch gives the owner the acceptance of an issue its import owns", told, err)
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
	startsOf := func(key string) []string {
		t.Helper()
		return slices.Concat(textRows(t, pool, `select to_jsonb(r)::text from retained_runs r where r.issue = $1 order by 1`, key),
			textRows(t, pool, `select payload::text from outbox_written where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, key))
	}
	refused := func(id, key string, fact intake.Fact) {
		t.Helper()
		was := startsOf(key)
		result := apply(id, fact)
		if got := startsOf(key); !slices.Equal(got, was) {
			t.Fatalf("the positional %s of %s left the runs and written starts %q, want them as before it, %q: no positional start for an issue the native import owns", id, key, got, was)
		}
		if result.Refusal == nil || result.Refusal.Code != "TASK_WORKFLOW_OWNED_BY_DISPATCH" {
			t.Fatalf("the positional %s = %+v, want Dispatch ownership refusal", id, result.Refusal)
		}
	}
	refused("sign-off", "LEGION-208", intake.SignOff{Issue: "LEGION-208", By: owner, Generation: 1, Entry: entry})
	refused("move-back", "LEGION-210", intake.BackwardMove{Issue: "LEGION-210", Requester: claim.RoleImplementer, To: phase.Implementing,
		Reason: "the retro found a missing case"})
	for key, want := range map[string]phase.Phase{"LEGION-208": phase.Accepting, "LEGION-210": phase.Retro} {
		var at string
		if err := pool.QueryRow(ctx, `select phase from issues where key = $1`, key).Scan(&at); err != nil || phase.Phase(at) != want {
			t.Fatalf("%s stands at %s (%v) after the refused positional facts, want %s", key, at, err, want)
		}
	}
}
