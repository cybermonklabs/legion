package daemon

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	nativeCutRoot   = "LEGION-980"
	nativeCutMember = "LEGION-981"
	nativeCutGiven  = 2
	nativeCutEntry  = 3
	nativeCutTask   = "Carry the testing of LEGION-981 on."
)

// A role natively stopped while the outbox launches the start that carries its next entry must stay stopped: the
// fact's pass and the admission pass that follow must queue no start for it. The outbox finishes the cut row
// before it hands the claim the entry's task (outbox.go, ErrStartStopped), so the claim stays one entry behind.
func TestNativeStopCutLaunchStartsNoRoleAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		by   supervise.Asker
	}{
		{name: "an operator's stop (legion claims stop)", by: supervise.AskedByOperator},
		{name: "the controller's stop (POST /legion/v1/agents/stop)", by: supervise.AskedByController},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNativeCutRig(t)
			r.enqueueStart()
			cut := r.blockLaunch()
			before := r.m.Claim()
			ran := make(chan error, 1)
			go func() { ran <- r.runner.RunOnce(r.ctx) }()
			testwait.Receive(t, "the outbox launch reaching the runtime", cut.entered)
			stopped := make(chan error, 1)
			go func() {
				stopped <- r.m.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: tc.by, Asked: true})
			}()
			if cause := testwait.Receive(t, "the stop cutting the launch", cut.cause); !errors.Is(cause, supervise.ErrStartStopped) {
				t.Fatalf("launch cut by %v, want the stop's cause", cause)
			}
			cut.letReturn()
			if err := testwait.Receive(t, "the stop", stopped); err != nil {
				t.Fatalf("stop: %v", err)
			}
			if err := testwait.Receive(t, "the cut launch's outbox run", ran); err != nil {
				t.Fatalf("run the start row: %v", err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.m.Wait)

			after := r.m.Claim()
			if after.State != supervise.StateQueued || after.Locator != nil || after.Session != before.Session {
				t.Fatalf("after the stop the claim is %s, locator %v, session %q; want queued, released, session %q kept",
					after.State, after.Locator, after.Session, before.Session)
			}
			// The given entry is a diagnostic, not the property: a fix may record the cut entry as given or may make the pass
			// see the stop. Either way the pass and the tick below must queue no start.
			t.Logf("after the cut launch the claim's given entry is %d in memory and %d stored (the start row carried entry %d)",
				after.GivenEntryOf(claim.RoleTester), r.storedGiven(), nativeCutEntry)
			if rows := r.starts(); rows != 0 {
				t.Fatalf("the cut start row is left in the outbox: %d start rows, want 0", rows)
			}

			r.pass("native-cut-pass")
			if rows := r.starts(); rows != 0 {
				t.Errorf("the fact's pass queued %d start rows for the natively stopped %s of %s, want none: the stop must hold",
					rows, claim.RoleTester, nativeCutMember)
			}
			r.tick("native-cut-tick")
			if rows := r.starts(); rows != 0 {
				t.Errorf("after the fact's pass and an admission tick the natively stopped %s of %s has %d start rows, want none",
					claim.RoleTester, nativeCutMember, rows)
			}
		})
	}
	t.Run("control: nothing cuts the launch", func(t *testing.T) {
		t.Parallel()
		r := newNativeCutRig(t)
		r.enqueueStart()
		if err := r.runner.RunOnce(r.ctx); err != nil {
			t.Fatalf("run the start row: %v", err)
		}
		testwait.Returns(t, "the machine's decisions in flight to end", r.m.Wait)
		if given := r.m.Claim().GivenEntryOf(claim.RoleTester); given != nativeCutEntry {
			t.Fatalf("after the uncut launch the claim's given entry is %d, want %d: the rig's start row did not hand over its entry",
				given, nativeCutEntry)
		}
		r.pass("uncut-pass")
		if rows := r.starts(); rows != 0 {
			t.Fatalf("after the uncut launch the fact's pass queued %d start rows, want none: a start in the stopped cases would not be the cut's",
				rows)
		}
	})
	t.Run("control: the start row never ran", func(t *testing.T) {
		t.Parallel()
		r := newNativeCutRig(t)
		if rows := r.starts(); rows != 0 {
			t.Fatalf("start rows before the pass = %d, want 0", rows)
		}
		r.pass("never-ran-pass")
		if rows := r.starts(); rows != 1 {
			t.Fatalf("the fact's pass queued %d start rows for the queued %s one entry behind, want 1: without it the no-start check of the stopped cases could not fail",
				rows, claim.RoleTester)
		}
	})
}

type nativeCutRig struct {
	t         *testing.T
	ctx       context.Context
	pool      *store.Pool
	records   record.Store
	claims    *store.Store
	sup       *supervisor
	m         *supervise.Machine
	token     claim.Token
	runner    *outbox
	engine    *workflow.Engine
	admission *admit.Admission
	onSpawn   func(func(context.Context) error)
}

type nativeCutLaunch struct {
	entered   chan struct{}
	cause     chan error
	letReturn func()
}

func newNativeCutRig(t *testing.T) *nativeCutRig {
	t.Helper()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: nativeCutRoot, Tree: nativeCutRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Title: "the root of " + nativeCutMember, Phase: phase.Accepting, Generation: 1, Status: "needs_review",
		DispatchStatus: "needs_review", Rank: nativeCutRoot, HandedOver: true, LastDispatchSeq: 1}
	putOutboxIssue(t, pool, records, root)
	parent := nativeCutRoot
	member := record.Issue{Key: nativeCutMember, Tree: nativeCutRoot, Parent: &parent, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Title: "the member " + nativeCutMember, Phase: phase.Testing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: nativeCutMember, LastDispatchSeq: 2}
	putOutboxIssue(t, pool, records, member)
	claims := outboxTreeStore(t, pool, nativeCutRoot)
	holdSlot(t, pool, nativeCutMember)
	token := mustClaimToken(t, nativeCutMember, claim.RoleTester)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: nativeCutMember, Role: claim.RoleTester, Claim: token}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, records, nativeCutMember, claim.RoleTester,
			record.RunEntry{Entry: nativeCutEntry, Task: nativeCutTask}, time.Now().Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatalf("seed the tester's phases row and its run at entry %d: %v", nativeCutEntry, err)
	}
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	onTheClaimsStore(sup, claims, true)
	rt.InPod = true
	m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: nativeCutRoot,
		Issue: nativeCutMember, Role: claim.RoleTester, State: supervise.StateQueued, ServingGeneration: 1,
		GivenEntry: nativeCutGiven, ServedEntry: nativeCutGiven})
	if err != nil {
		t.Fatalf("create the queued tester one entry behind: %v", err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion",
		now: time.Now, stateDir: t.TempDir(), handlers: []intake.Handler{&claimFailures{}}}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	r := &nativeCutRig{t: t, ctx: ctx, pool: pool, records: records, claims: claims, sup: sup, m: m, token: token, runner: runner,
		engine: engine, admission: admission, onSpawn: func(f func(context.Context) error) { rt.OnSpawn = f }}
	admission.UseTaskAdmission(r.snapshot, func(string) {})
	return r
}

func (r *nativeCutRig) snapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	var stored *record.Issue
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Issue(ctx, tx, key)
		return err
	}); err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	if stored == nil {
		return dispatch.WorkflowSnapshot{}, errors.New("no issue " + key)
	}
	return dispatch.WorkflowSnapshot{Issue: key, Project: "LEGION", Open: true, Status: stored.Status,
		Revision: stored.LastDispatchSeq, Labeled: stored.HandedOver,
		Plan: &dispatch.WorkflowPlan{ID: workflow.PlanID(key, stored.Generation), Generation: int64(stored.Generation),
			Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}}}, nil
}

func (r *nativeCutRig) enqueueStart() {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, nativeCutMember, record.SuperviseRequest{Op: "start", Tree: nativeCutRoot,
		Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, PlanTask: "default", Entry: nativeCutEntry, Task: nativeCutTask}, time.Now()))
}

func (r *nativeCutRig) blockLaunch() nativeCutLaunch {
	launch := nativeCutLaunch{entered: make(chan struct{}), cause: make(chan error, 1)}
	finish := make(chan struct{})
	launch.letReturn = sync.OnceFunc(func() { close(finish) })
	r.t.Cleanup(launch.letReturn)
	var spawns atomic.Int32
	r.onSpawn(func(ctx context.Context) error {
		if spawns.Add(1) > 1 {
			return nil
		}
		close(launch.entered)
		select {
		case <-ctx.Done():
			launch.cause <- context.Cause(ctx)
			<-finish
			return ctx.Err()
		case <-finish:
			return nil
		}
	})
	return launch
}

func (r *nativeCutRig) storedGiven() int64 {
	r.t.Helper()
	var given int64
	if err := r.pool.QueryRow(r.ctx, `select given_entry from claims where token = $1`, string(r.token)).Scan(&given); err != nil {
		r.t.Fatalf("read the stored given entry of %s: %v", r.token, err)
	}
	return given
}

func (r *nativeCutRig) starts() int {
	r.t.Helper()
	var n int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2`, nativeCutMember, string(claim.RoleTester)).Scan(&n); err != nil {
		r.t.Fatalf("count the start rows of %s: %v", nativeCutMember, err)
	}
	return n
}

// pass applies a fact naming the member, with Dispatch's plan answer for it read first, and then pays each admission
// pass that fact owes through the daemon's own owed pass (workflowRuntime.applyOwedAdmissionPass). A pass a fact
// naming an issue caused is the one that runs the entry repair (resumeSlottedEntries, owedWorkerEntries).
func (r *nativeCutRig) pass(id string) {
	r.t.Helper()
	ctx := r.admission.ReadTaskAdmission(pg.Worker(r.ctx, pg.ClassSupervise), []string{nativeCutMember})
	if _, err := intake.ApplyFact(ctx, r.pool, "catch-up", id, intake.CatchUpApplied{Issue: nativeCutMember}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the catch-up %s: %v", id, err)
	}
	w := &workflowRuntime{pool: r.pool, records: r.records, admission: r.admission, handlers: []intake.Handler{r.engine, r.admission},
		dispatchProject: "LEGION", bootID: "native-cut-boot", log: quietLogger()}
	for paid := 0; ; paid++ {
		owed, settled, last := r.admission.OwedPasses()
		if owed <= settled {
			return
		}
		if paid == 3 {
			r.t.Fatalf("the owed passes after %s did not settle: owed %d, paid %d", id, owed, settled)
		}
		if _, err := w.applyOwedAdmissionPass(ctx, fmt.Sprintf("owed-pass:%s:%d", id, paid), intake.OwedPass{Since: last.Began}); err != nil {
			r.t.Fatalf("pay the owed pass %d after %s: %v", paid, id, err)
		}
	}
}

func (r *nativeCutRig) tick(id string) {
	r.t.Helper()
	ctx := r.admission.ReadTaskAdmission(pg.Worker(r.ctx, pg.ClassSupervise), []string{nativeCutMember})
	if _, err := intake.ApplyFact(ctx, r.pool, "controller", id, intake.ControllerTick{}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the controller tick %s: %v", id, err)
	}
}
