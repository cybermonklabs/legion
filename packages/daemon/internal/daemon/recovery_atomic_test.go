package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	atomicRecoveryIssue      = "LEGION-201"
	atomicRecoveryGeneration = 3
	atomicRecoveryEntry      = 11
	atomicRecoveryLaunch     = 71
)

type recoveryAtomicFixture struct {
	t       *testing.T
	outbox  *outbox
	claim   supervise.Claim
	step    record.Run
	row     record.OutboxRow
	payload record.SuperviseRequest
	at      time.Time
}

func newRecoveryAtomicFixture(t *testing.T, planned bool) *recoveryAtomicFixture {
	t.Helper()
	st := testpg.CloneStore(t, "recovery_finish")
	pool, ctx, records := st.Pool(), t.Context(), record.NewStore()
	issue := record.Issue{Key: atomicRecoveryIssue, Tree: atomicRecoveryIssue, Project: testpg.Project,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Status: "in_progress", Generation: atomicRecoveryGeneration}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC()
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Clock: func() time.Time { return at }}, quietLogger(), workflowtest.Core)
	out := &outbox{records: records, pool: pool, project: project, coreNow: engine.Now,
		supervisor: &supervisor{store: st}, handlers: []intake.Handler{engine}}
	f := &recoveryAtomicFixture{t: t, outbox: out, at: engine.Now()}
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
		return err
	})
	if _, err := st.OpenTreeLifecycle(ctx, project, issue.Tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	f.claim, err = st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: project, Issue: issue.Key, Tree: issue.Tree,
		Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: atomicRecoveryLaunch,
		ServingGeneration: atomicRecoveryGeneration, Session: "failed-worker", FailedAt: f.at,
		FailureCause: supervise.CauseProviderError, Failure: "the provider refused the implementation turn"})
	if err != nil {
		t.Fatal(err)
	}
	f.step = seedEntryRun(t, pool, issue.Key, f.claim.Role, record.RunEntry{Entry: atomicRecoveryEntry, Task: "Implement the change."}, f.at)
	if !planned {
		f.transact(func(ctx context.Context, tx pgx.Tx) error {
			return records.DeletePlan(ctx, tx, issue.Key, issue.Generation)
		})
	}
	failed := intake.ClaimFailedOf(f.claim, supervise.Limits{})
	if failed.Entry != 0 {
		t.Fatalf("failure fixture reports entry %d, want no claim entry", failed.Entry)
	}
	if !planned {
		// Keep the exact open run and failed launch but move only the legacy role row's entry.
		f.writeUnplannedRoleEntry(atomicRecoveryEntry + 1)
		if _, err := intake.ApplyFact(ctx, pool, "supervise", "atomic-worker-stale-entry", failed, engine); err != nil {
			t.Fatal(err)
		}
		f.transact(func(ctx context.Context, tx pgx.Tx) error {
			var rows, marks int
			if err := tx.QueryRow(ctx, `select
				(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'fresh_session'),
				(select count(*) from recoveries where claim = $2 and recovery = 'failed-worker')`,
				f.claim.Issue, string(f.claim.Token)).Scan(&rows, &marks); err != nil {
				return err
			}
			if rows != 0 || marks != 0 {
				t.Fatalf("a stale unplanned failure queued %d recovery rows and %d marks, want none", rows, marks)
			}
			return nil
		})
		f.writeUnplannedRoleEntry(atomicRecoveryEntry)
	}
	if _, err := intake.ApplyFact(ctx, pool, "supervise", "atomic-worker-failure", failed, engine); err != nil {
		t.Fatal(err)
	}
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		var id int64
		if err := tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'fresh_session'`, issue.Key).Scan(&id); err != nil {
			return err
		}
		var held bool
		f.row, held, err = records.ClaimRow(ctx, tx, id, f.at.Add(time.Second), time.Hour)
		if err != nil || !held {
			t.Fatalf("claim the queued recovery: held=%t, err=%v", held, err)
		}
		return json.Unmarshal(f.row.Payload, &f.payload)
	})
	return f
}

func (f *recoveryAtomicFixture) writeUnplannedRoleEntry(entry int64) {
	f.t.Helper()
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		// PutPhase intentionally does not write legacy phase workers' entry columns.
		_, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, entry)
			values ($1, $2, '', '', '', $3)
			on conflict (issue, role, step_task, step_place) do update set entry = excluded.entry, claim = excluded.claim`,
			f.claim.Issue, string(f.claim.Role), entry)
		return err
	})
}

func (f *recoveryAtomicFixture) transact(write func(context.Context, pgx.Tx) error) {
	f.t.Helper()
	if err := store.TransactScoped(f.t.Context(), f.outbox.pool, "fixture for atomic recovery finish", treelock.Exclusive(), write); err != nil {
		f.t.Fatal(err)
	}
}

func (f *recoveryAtomicFixture) run() recoveryRun {
	return recoveryRun{row: f.row, payload: f.payload, token: f.claim.Token}
}

func (f *recoveryAtomicFixture) finish(run recoveryRun) error {
	return f.outbox.finishRecovery(f.t.Context(), run, f.claim, record.RecoveryMark{Step: 1, Op: "fresh_session"}, record.RecoveryRefused,
		"the launch was refused", false, f.at)
}

func (f *recoveryAtomicFixture) check(outcome record.RecoveryOutcome, leased bool, runState record.StepRun, decisions, notices int) {
	f.t.Helper()
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		mark, found, err := f.outbox.records.RecoveryMark(ctx, tx, f.claim.Token, record.RecoveryFailedWorker)
		if err != nil || !found || mark.Outcome != outcome || mark.FailedLaunch != atomicRecoveryLaunch || !mark.ToldAt.IsZero() {
			f.t.Fatalf("recovery mark = %+v (%t, %v), want %s of launch %d with no receipt", mark, found, err, outcome, atomicRecoveryLaunch)
		}
		held, err := f.outbox.records.OutboxLeased(ctx, tx, f.row.ID, f.row.LeaseToken)
		if err != nil || held != leased {
			f.t.Fatalf("recovery lease held = %t, %v; want %t", held, err, leased)
		}
		run, found, err := f.outbox.records.Run(ctx, tx, f.step.Ref)
		if err != nil || !found || run.Mark != runState {
			f.t.Fatalf("exact run = %s (%t, %v), want %s", run.Mark, found, err, runState)
		}
		var gotDecisions, gotNotices int
		if err := tx.QueryRow(ctx, `select
			(select count(*) from core_events where subject = $1 and key like 'worker-failed:%'),
			(select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died')`, atomicRecoveryIssue).Scan(&gotDecisions, &gotNotices); err != nil {
			return err
		}
		if gotDecisions != decisions || gotNotices != notices {
			f.t.Fatalf("core decisions = %d, worker-died rows = %d; want %d and %d", gotDecisions, gotNotices, decisions, notices)
		}
		return nil
	})
}

func TestRecoveryCompletionRollsBackWhenCoreRejects(t *testing.T) {
	t.Parallel()
	f := newRecoveryAtomicFixture(t, true)
	// Refuse the real workflow core's decision only after the mark and lease changed inside
	// its transaction. This also catches moving the lease finish or mark write after the core.
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `create function reject_recovery_decision() returns trigger language plpgsql as $$
		begin
			if (select count(*) from recoveries where recovery = 'failed-worker' and outcome = 'spent') <> 1
				or exists (select 1 from outbox where issue = new.subject and kind = 'supervise' and payload->>'op' = 'fresh_session') then
				raise exception 'the core stepped before recovery completion';
			end if;
			raise exception 'plant a refusal from the workflow core';
		end $$;
		create trigger reject_recovery_decision before insert on core_events for each row
		when (new.key like 'worker-failed:%') execute function reject_recovery_decision()`)
		return err
	})
	if err := f.finish(f.run()); err == nil || !strings.Contains(err.Error(), "plant a refusal from the workflow core") {
		t.Fatalf("finish returned %v, want the planted refusal after the mark and lease changed", err)
	}
	f.check(record.RecoveryQueued, true, record.RunOpen, 0, 0)
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `drop trigger reject_recovery_decision on core_events`)
		return err
	})
	if err := f.finish(f.run()); err != nil {
		t.Fatal(err)
	}
	f.check(record.RecoverySpent, false, record.RunEnded, 1, 1)
}

func TestRecoveryCompletionRollsBackWhenLeaseFinishFails(t *testing.T) {
	t.Parallel()
	f := newRecoveryAtomicFixture(t, true)
	stale := f.run()
	stale.row.LeaseToken += "-replaced"
	if err := f.finish(stale); !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Fatalf("finish returned %v, want a lost lease", err)
	}
	f.check(record.RecoveryQueued, true, record.RunOpen, 0, 0)
	if err := f.finish(f.run()); err != nil {
		t.Fatal(err)
	}
	f.check(record.RecoverySpent, false, record.RunEnded, 1, 1)
}

func TestAProjectReleaseAfterTheRecoveryLeaseSpendsNoAttempt(t *testing.T) {
	t.Parallel()
	f := newRecoveryAtomicFixture(t, true)
	ctx := t.Context()
	at := f.at.Add(time.Second).Truncate(time.Microsecond)
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		putBack, err := f.outbox.records.HoldOutbox(ctx, tx, f.row.ID, f.row.LeaseToken, at, "")
		if err == nil && !putBack {
			t.Fatal("the fixture could not put back the recovery row for the lane to claim")
		}
		return err
	})

	sup, _ := newOutboxSupervisor(t, f.claim.Project, t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, ctx, f.claim, ""); err != nil {
		t.Fatal(err)
	}
	release := &projectRelease{}
	out := f.outbox
	out.release = release
	out.log = quietLogger()
	out.now = func() time.Time { return at }
	effects, err := api.NewRecoveries(api.Options{
		Supervisor: sup, Decisions: api.NewRouteDecisions(),
		// Set the mark at the effect's first check, after the lane has taken a lease.
		ProjectReleaseHolds: func() bool {
			f.transact(func(ctx context.Context, tx pgx.Tx) error {
				var lease string
				if err := tx.QueryRow(ctx, `select lease_token from outbox where id = $1`, f.row.ID).Scan(&lease); err != nil {
					return err
				}
				if lease == "" || lease == f.row.LeaseToken {
					t.Fatalf("the effect did not reach a new lease of recovery row %d", f.row.ID)
				}
				return nil
			})
			release.mark()
			return release.held()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	out.recoveries.Store(effects)
	if err := out.runRow(ctx, f.row); err != nil {
		t.Fatal(err)
	}
	if !release.held() {
		t.Fatal("the queued recovery did not reach the effect's release check")
	}
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		var attempts int
		var leased bool
		var nextAt time.Time
		if err := tx.QueryRow(ctx, `select attempts, lease_token <> '' or lease_until is not null, next_at
			from outbox where id = $1`, f.row.ID).Scan(&attempts, &leased, &nextAt); err != nil {
			t.Fatalf("the release did not put recovery row %d back: %v", f.row.ID, err)
		}
		if attempts != f.row.Attempts || leased || !nextAt.Equal(at.Add(releaseHoldSpacing)) {
			t.Fatalf("recovery row after the release arrived: attempts=%d leased=%t nextAt=%s; want the same attempt count, no lease and the release's retry time", attempts, leased, nextAt)
		}
		return nil
	})
	f.check(record.RecoveryQueued, false, record.RunOpen, 0, 0)
}

func TestRecoveryNeverActsOnAConflictingWorkerBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		alter func(*recoveryRun)
	}{
		{"issue generation", func(run *recoveryRun) { run.payload.Generation++ }},
		{"task identity", func(run *recoveryRun) { run.payload.PlanTask = "another-task" }},
		{"missing plan task on planned work", func(run *recoveryRun) { run.payload.PlanTask = "" }},
		{"numbered entry", func(run *recoveryRun) { run.payload.Entry++ }},
		{"tree", func(run *recoveryRun) { run.payload.Tree = "LEGION-202" }},
		{"claim", func(run *recoveryRun) { run.payload.Claim = "legion-legion-legion-201-implementer-2" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newRecoveryAtomicFixture(t, true)
			if p := f.payload; p.Recovery == nil || p.Claim != f.claim.Token || p.Generation != atomicRecoveryGeneration ||
				p.PlanTask != "default" || p.Entry != atomicRecoveryEntry || p.Recovery.FailedLaunch != atomicRecoveryLaunch {
				t.Fatalf("queued recovery binding = %s, want exact plan entry %d of generation %d, launch %d and claim %s",
					f.row.Payload, atomicRecoveryEntry, atomicRecoveryGeneration, atomicRecoveryLaunch, f.claim.Token)
			}
			run := f.run()
			tc.alter(&run)
			if err := f.finish(run); err == nil || !strings.Contains(err.Error(), "no exact live failed worker") {
				t.Fatalf("apply a stale refusal: returned %v, want the workflow to reject the binding", err)
			}
			f.check(record.RecoveryQueued, true, record.RunOpen, 0, 0)
			// The stale guard must finish the row before it reaches the effect controller.
			if err := f.outbox.runRecovery(t.Context(), nil, run); err != nil {
				t.Fatal(err)
			}
			f.check(record.RecoverySpent, false, record.RunOpen, 0, 0)
		})
	}
}

func TestRecoveryBindsAnUnplannedWorkerByItsExactEntry(t *testing.T) {
	t.Parallel()
	f := newRecoveryAtomicFixture(t, false)
	if p := f.payload; p.PlanTask != "" || p.Generation != atomicRecoveryGeneration || p.Entry != atomicRecoveryEntry {
		t.Fatalf("queued recovery = %s, want the exact generation and entry without a plan task", f.row.Payload)
	}
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, guard, err := f.outbox.recoveryGuard(ctx, tx, f.run())
		if err == nil && guard != "" {
			t.Fatalf("the exact unplanned run was refused: %s", guard)
		}
		return err
	})
	named := f.run()
	named.payload.PlanTask = "default"
	if err := f.finish(named); err == nil || !strings.Contains(err.Error(), "no exact live failed worker") {
		t.Fatalf("a named refusal became an unplanned refusal: %v", err)
	}
	f.check(record.RecoveryQueued, true, record.RunOpen, 0, 0)
	f.writeUnplannedRoleEntry(atomicRecoveryEntry + 1)
	if err := f.finish(f.run()); err == nil || !strings.Contains(err.Error(), "no exact live failed worker") {
		t.Fatalf("a refusal after only the numbered role row changed: returned %v, want a stale worker error", err)
	}
	f.check(record.RecoveryQueued, true, record.RunOpen, 0, 0)
	f.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, guard, err := f.outbox.recoveryGuard(ctx, tx, f.run())
		if err == nil && guard == "" {
			t.Fatal("the executor still accepted the entry the role row moved past")
		}
		return err
	})
}

func TestRecoveryNeverActsOnANewerFailedLaunch(t *testing.T) {
	t.Parallel()
	f := newRecoveryAtomicFixture(t, true)
	newer := f.claim
	newer.Generation++
	if err := f.outbox.supervisor.store.PutClaim(t.Context(), newer); err != nil {
		t.Fatal(err)
	}
	if err := f.finish(f.run()); err == nil || !strings.Contains(err.Error(), "no exact live failed worker") {
		t.Fatalf("apply a refusal after a different launch failed: returned %v, want a stale worker error", err)
	}
	f.check(record.RecoveryQueued, true, record.RunOpen, 0, 0)
	if err := f.outbox.runRecovery(t.Context(), nil, f.run()); err != nil {
		t.Fatal(err)
	}
	f.check(record.RecoverySpent, false, record.RunOpen, 0, 0)
}

func TestRecoveryPayloadRequiresTheFailedWorkerBinding(t *testing.T) {
	t.Parallel()
	bound := record.SuperviseRequest{
		Op: "fresh_session", Tree: atomicRecoveryIssue, Role: claim.RoleImplementer, Claim: "legion-legion-legion-201-implementer",
		Generation: atomicRecoveryGeneration, PlanTask: "default", Entry: atomicRecoveryEntry,
		Recovery: &record.RecoveryRef{Case: record.RecoveryFailedWorker, Step: 1, FailedLaunch: atomicRecoveryLaunch},
	}
	if _, err := record.NewOutboxRow(atomicRecoveryIssue, bound, time.Time{}); err != nil {
		t.Fatalf("the complete binding was refused: %v", err)
	}
	unplanned := bound
	unplanned.PlanTask = ""
	if _, err := record.NewOutboxRow(atomicRecoveryIssue, unplanned, time.Time{}); err != nil {
		t.Fatalf("the unplanned binding was refused: %v", err)
	}
	for _, tc := range []struct {
		name  string
		alter func(*record.SuperviseRequest)
	}{
		{"claim", func(p *record.SuperviseRequest) { p.Claim = "" }},
		{"issue generation", func(p *record.SuperviseRequest) { p.Generation = 0 }},
		{"entry", func(p *record.SuperviseRequest) { p.Entry = 0 }},
		{"failed launch", func(p *record.SuperviseRequest) { p.Recovery.FailedLaunch = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := bound
			ref := *bound.Recovery
			p.Recovery = &ref
			tc.alter(&p)
			if _, err := record.NewOutboxRow(atomicRecoveryIssue, p, time.Time{}); err == nil {
				t.Fatal("the incomplete failed-worker binding was accepted")
			}
		})
	}
}
