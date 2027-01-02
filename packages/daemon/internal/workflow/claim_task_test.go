package workflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func readOnly(t *testing.T, pool *pgxpool.Pool, read func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	ctx := t.Context()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin a read-only transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := read(ctx, tx); err != nil {
		t.Fatalf("read the record: %v", err)
	}
}

func phaseWorkerTaskOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, token claim.Token) string {
	t.Helper()
	var task string
	readOnly(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		task, _, err = engine.PhaseWorkerTask(ctx, tx, silenceIssue, 1, claim.RoleTester, token)
		return err
	})
	return task
}

func TestALevelPhaseWorkerBetweenTurnsIsAnsweredItsResumeTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	engine := testEngine(config.DesignGateRootIssues, nil)
	tester := silenceToken(t, claim.RoleTester)

	got := phaseWorkerTaskOf(t, pool, engine, tester)
	if want := phaseResumeTask(t, pool, engine, silenceIssue); got == "" || got != want {
		t.Fatalf("PhaseWorkerTask = %q, want the phase's resume task %q", got, want)
	}
	if rows := silenceSuperviseRows(t, pool); len(rows) != 0 {
		t.Fatalf("the read queued %+v, want nothing", rows)
	}
	if other := phaseWorkerTaskOf(t, pool, engine, claim.Token(string(tester)+"-other")); other != "" {
		t.Fatalf("another claim of the role was answered %q, want nothing", other)
	}

	seedRecord(t, pool, func(tx pgx.Tx) error {
		return StartOrOwe(t.Context(), tx, record.NewStore(), silenceIssue, record.SuperviseRequest{Op: "start",
			Tree: silenceIssue, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: got, ResumeTask: true}, silenceClock())
	})
	if again := phaseWorkerTaskOf(t, pool, engine, tester); again != "" {
		t.Fatalf("with a start queued the worker was answered %q, want nothing", again)
	}
}

func TestALevelPhaseWorkerOfANextChangeIsAnsweredNoStartLine(t *testing.T) {
	t.Parallel()
	const merged = "5b3d9e2c8f1a47d06b2e5c9f3a8d1e4b7c0f6a29"
	for _, onNextChange := range []bool{true, false} {
		pool := migratedPool(t)
		rec := aSilentTester()
		if onNextChange {
			rec.nextChangeHead = merged
		}
		seedSilence(t, pool, rec)
		engine := testEngine(config.DesignGateRootIssues, nil)
		got := phaseWorkerTaskOf(t, pool, engine, silenceToken(t, claim.RoleTester))
		resume := phaseResumeTask(t, pool, engine, silenceIssue)
		if strings.Contains(got, "working-copy --branch") {
			t.Fatalf("on a next change %t, PhaseWorkerTask = %q, want no working-copy start line", onNextChange, got)
		}
		if resume == "" || got != resume {
			t.Fatalf("on a next change %t, PhaseWorkerTask = %q, want the resume task %q alone", onNextChange, got, resume)
		}
	}
}

func TestAPhaseWorkerTheRepairPassesOverIsAnsweredNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*silenceRecord)
	}{
		{"in a turn", func(r *silenceRecord) { r.state = supervise.StateWorking }},
		{"holding a task it still works", func(r *silenceRecord) { r.holdsTask = true }},
		{"with a start queued", func(r *silenceRecord) { r.queuedStart = true }},
		{"its completion of the entry accepted", func(r *silenceRecord) { r.completedAt = silenceClock().Add(-time.Hour) }},
		{"behind its entry", func(r *silenceRecord) { r.given = silenceEntry - 1 }},
		{"its role not working the phase", func(r *silenceRecord) { r.phase = phase.Implementing }},
		{"its tree lingering", func(r *silenceRecord) { r.lingers = true }},
		{"its issue on another run", func(r *silenceRecord) { r.generation = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			rec := aSilentTester()
			tc.change(&rec)
			seedSilence(t, pool, rec)
			if got := phaseWorkerTaskOf(t, pool, testEngine(config.DesignGateRootIssues, nil), silenceToken(t, claim.RoleTester)); got != "" {
				t.Fatalf("a worker %s was answered %q, want nothing", tc.name, got)
			}
		})
	}
}

func TestEachClaimAtAJoinIsAnsweredItsOwnStepsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, reviewer := defaultAtJoin(t, pool, engine)
	tester := seedPhaseWorker(t, pool, root.Key, claim.RoleTester, "")
	workers := []struct {
		role  claim.Role
		token claim.Token
	}{{claim.RoleTester, tester}, {claim.RoleReviewer, reviewer}}
	for _, worker := range workers {
		start := deliverStart(t, pool, root.Key, defaultTask, worker.role)
		execSQL(t, pool, `update claims set given_entry = $2 where token = $1`, string(worker.token), start.Entry)
	}
	answered := map[claim.Role]string{}
	for _, worker := range workers {
		var got, want string
		readOnly(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if got, _, err = engine.PhaseWorkerTask(ctx, tx, root.Key, root.Generation, worker.role, worker.token); err != nil {
				return err
			}
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			step, ok := openStepIn(OpenStepsOf(*issue), worker.role)
			if !ok {
				return fmt.Errorf("%s at the join runs no step of the %s", root.Key, worker.role)
			}
			s, err := engine.ScopeOfStep(ctx, tx, *issue, step)
			if err != nil {
				return err
			}
			want, err = engine.ResumeTask(ctx, tx, s)
			return err
		})
		if got == "" || got != want {
			t.Fatalf("the %s's claim at the join was answered %q, want its own step's resume task %q", worker.role, got, want)
		}
		answered[worker.role] = got
	}
	if answered[claim.RoleTester] == answered[claim.RoleReviewer] {
		t.Fatalf("both claims at the join were answered %q, want each its own step's task", answered[claim.RoleTester])
	}
	var crossed string
	readOnly(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		crossed, _, err = engine.PhaseWorkerTask(ctx, tx, root.Key, root.Generation, claim.RoleReviewer, tester)
		return err
	})
	if crossed != "" {
		t.Fatalf("the tester's claim asking as the reviewer was answered %q, want nothing", crossed)
	}
}

func ownersStepTaskOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, token claim.Token) string {
	t.Helper()
	var task string
	readOnly(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		task, _, err = engine.OwnersStepTask(ctx, tx, key, token)
		return err
	})
	return task
}

func TestAnOwnerOwingItsAcceptanceIsAnsweredItsOwnerStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	seedIdleOwner(t, pool, root.Key, root.Key)
	engine := engineAt(stepClock.Add(time.Hour))
	owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))

	got := ownersStepTaskOf(t, pool, engine, root.Key, owner)
	if !strings.Contains(got, "Resume the existing phase work.") || !strings.Contains(got, "Issue: "+root.Key+".") {
		t.Fatalf("OwnersStepTask = %q, want the resume task of the acceptance of %s", got, root.Key)
	}
	if told := ownerSteps(t, pool, root.Key); len(told) != 0 {
		t.Fatalf("the read told %+v, want nothing queued", told)
	}
	if other := ownersStepTaskOf(t, pool, engine, root.Key, claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))); other != "" {
		t.Fatalf("a claim that is not the owner was answered %q, want nothing", other)
	}

	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		owed, ok, err := engine.owedOwnersStep(ctx, tx, root)
		if err != nil || !ok {
			return errors.Join(err, errors.New("the acceptance owes no owner step"))
		}
		return engine.tellOwedStep(ctx, tx, root, owed, "test")
	})
	if told := ownerSteps(t, pool, root.Key); len(told) != 1 || told[0].Reason != got {
		t.Fatalf("the workflow told %+v, want one owner-step whose reason is the text the read answered, %q", told, got)
	}
	if again := ownersStepTaskOf(t, pool, engine, root.Key, owner); again != "" {
		t.Fatalf("with the owner-step queued the owner was answered %q, want nothing", again)
	}
}

func TestAnOwnerInATurnIsAnsweredNoOwnerStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := acceptingRoot(t, pool)
	seedIdleOwner(t, pool, root.Key, root.Key)
	execSQL(t, pool, `update claims set state = 'working' where token = $1`, treeRoleToken(t, root.Key, claim.RoleArchitect))
	if got := ownersStepTaskOf(t, pool, engineAt(stepClock.Add(time.Hour)), root.Key, claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))); got != "" {
		t.Fatalf("the owner in a turn was answered %q, want nothing", got)
	}
}
