package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAFactsPassStartsAMissingAgentAndSendsALiveAgentNothingAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	live := convergeRow{root: "LEGION-960", key: "LEGION-961", stands: phase.Testing, claimed: true, state: supervise.StateIdle,
		given: seededEntry - 1}
	absent := convergeRow{root: "LEGION-962", key: "LEGION-963", stands: phase.Testing}
	queued := convergeRow{root: "LEGION-964", key: "LEGION-965", stands: phase.Testing, claimed: true, state: supervise.StateQueued,
		given: seededEntry - 1}
	for _, row := range []convergeRow{live, absent, queued} {
		seedConvergeRow(t, pool, row)
	}
	admission := quiet(t, 3)

	if _, err := applyRankedFact(t, planned(t, pool, admission), pool, "controller", "the-tick", intake.ControllerTick{},
		engineStub{}, admission); err != nil {
		t.Fatalf("apply the tick: %v", err)
	}
	for _, row := range []convergeRow{live, absent, queued} {
		if starts := convergeStarts(t, pool, row.key); len(starts) != 0 {
			t.Fatalf("the controller tick queued %+v for %s, want nothing: no tick starts a missing agent or sends a live one its work again", starts, row.key)
		}
	}

	if _, err := applyRankedFact(t, planned(t, pool, admission), pool, "catch-up", "a-fact", intake.CatchUpApplied{Issue: "LEGION-9"},
		engineStub{}, admission); err != nil {
		t.Fatalf("apply a fact about another issue: %v", err)
	}
	if starts := convergeStarts(t, pool, live.key); len(starts) != 0 {
		t.Fatalf("the pass a fact caused queued %+v for the live agent of %s, want nothing: a live agent behind its entry asks for its own task", starts, live.key)
	}
	for _, row := range []convergeRow{absent, queued} {
		starts := convergeStarts(t, pool, row.key)
		want := convergeStart{role: claim.RoleTester, task: seededEntryTask(row.key), entry: seededEntry}
		if len(starts) != 1 || (convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
			t.Fatalf("the pass a fact caused queued %+v for %s, want the one start %+v: its agent is missing, and nothing else starts it",
				starts, row.key, want)
		}
	}
}

func TestTheRepairRunsOnThePassANamedFactOrTheListingCauses(t *testing.T) {
	t.Parallel()
	named := intake.TaskConfirmed{Issue: "LEGION-9", Role: claim.RoleTester, Generation: 1}
	owesItsPass := func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
		t.Helper()
		applyUnsettled(t, pool, "supervisor", "task-confirmed", named, engineStub{}, admission)
		if owed, paid, _ := admission.OwedPasses(); owed <= paid {
			t.Fatalf("the fact owes no pass (owed %d, paid %d), want the one a later pass pays, or this case proves nothing", owed, paid)
		}
	}
	for _, tc := range []struct {
		name    string
		pass    func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
		started bool
		why     string
	}{
		{
			name: "the owed pass of a fact that names an issue",
			pass: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				owesItsPass(t, pool, admission)
				payPlannedOwedPasses(t, pool, admission)
			},
			started: true,
			why:     "the pass that pays a named fact's debt is the pass that fact caused",
		},
		{
			name: "a tick that pays the debt of a fact that names an issue",
			pass: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				owesItsPass(t, pool, admission)
				if _, err := applyRankedFact(t, planned(t, pool, admission), pool, "controller", "the-tick", intake.ControllerTick{},
					engineStub{}, admission); err != nil {
					t.Fatalf("apply the tick: %v", err)
				}
			},
			started: true,
			why:     "the tick's pass pays the named fact's debt, so no owed pass follows to run the repair that fact caused",
		},
		{
			name: "the owed pass of a debt no named fact owes",
			pass: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				admission.TreeCleanupConfirmed()
				payPlannedOwedPasses(t, pool, admission)
			},
			why: "no fact about an issue caused this pass",
		},
		{
			name: "the listing's recover",
			pass: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if err := store.Transact(pg.InClass(planned(t, pool, admission), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
					if err := testpg.TakeExclusive(ctx, tx); err != nil {
						return err
					}
					ctx, settle := intake.OpenSettlers(ctx, admission)
					if _, err := admission.Recover(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true}); err != nil {
						return err
					}
					return settle(ctx, tx)
				}); err != nil {
					t.Fatalf("recover the listing: %v", err)
				}
			},
			started: true,
			why:     "the listing's catch-up applies the changes the daemon missed, as the boot's does",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			queued := convergeRow{root: "LEGION-970", key: "LEGION-971", stands: phase.Testing, claimed: true, state: supervise.StateQueued,
				given: seededEntry - 1}
			seedConvergeRow(t, pool, queued)
			admission := quiet(t, 1)
			planned(t, pool, admission)

			tc.pass(t, pool, admission)

			if owed, paid, _ := admission.OwedPasses(); owed > paid {
				t.Fatalf("owed %d passes and paid %d, want every owed pass paid: a start missing behind an unpaid debt proves nothing", owed, paid)
			}
			starts := convergeStarts(t, pool, queued.key)
			if !tc.started {
				if len(starts) != 0 {
					t.Fatalf("the pass queued %+v for the missing agent of %s, want nothing: %s", starts, queued.key, tc.why)
				}
				return
			}
			want := convergeStart{role: claim.RoleTester, task: seededEntryTask(queued.key), entry: seededEntry}
			if len(starts) != 1 || (convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
				t.Fatalf("the pass queued %+v for %s, want the one start %+v: %s", starts, queued.key, want, tc.why)
			}
		})
	}
}

// The daemon reads Dispatch's plan answers before an owed pass (daemon/owed_pass.go, readOwedTaskAdmission), not before
// a fact's own pass. A fact's pass that passes over a missing worker for want of its issue's plan answer owes the pass
// that reads it, and that owed pass starts the worker.
func TestAFactsPassThatCannotReadAMissingWorkersPlanOwesThePassThatStartsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	absent := convergeRow{root: "LEGION-966", key: "LEGION-967", stands: phase.Testing}
	seedConvergeRow(t, pool, absent)
	admission := quiet(t, 1)
	planned(t, pool, admission)

	applyUnsettled(t, pool, "catch-up", "unread-fact", intake.CatchUpApplied{Issue: "LEGION-9"}, engineStub{}, admission)
	if starts := convergeStarts(t, pool, absent.key); len(starts) != 0 {
		t.Fatalf("the fact's own pass queued %+v for %s, want nothing: it holds no plan answer for that issue", starts, absent.key)
	}
	if owed, paid, _ := admission.OwedPasses(); owed <= paid {
		t.Fatalf("the fact owes no pass (owed %d, paid %d), want the one that reads the plan of the missing worker's issue", owed, paid)
	}

	payPlannedOwedPasses(t, pool, admission)
	starts := convergeStarts(t, pool, absent.key)
	want := convergeStart{role: claim.RoleTester, task: seededEntryTask(absent.key), entry: seededEntry}
	if len(starts) != 1 || (convergeStart{role: starts[0].role, task: starts[0].task, entry: starts[0].entry}) != want {
		t.Fatalf("the owed pass queued %+v for %s, want the one start %+v: the fact's pass could not read its plan, so it owed this pass",
			starts, absent.key, want)
	}
}
