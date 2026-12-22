package daemon

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A previous daemon began a planner's launch and stopped before the launch finished, so the claim
// is stored launching with no process. The restarted daemon's boot restores that launch as
// unfinished, releases it to queued once its reconciliation proves no predecessor runs
// (releaseUnfinishedClaim), and relaunches it itself (launchUnfinished). The boot's fact, which
// starts each queued claim that owns its issue's phase (workflow's startQueuedOwners), can read the
// claim between that release and the relaunch's launch: it must write no start row for it. Such a
// row is a second start of the one launch: it waits on the relaunch's decision under the claim's
// lock while it holds a lane of the outbox, and until it runs it covers the role, so the planner's
// ready gives it no phase task (catch_up.go's queuedRowCovers). In the role-holders proof of
// pull request #10680 the relaunches of the other seeded claims, held in the runtime, held both of
// the outbox's lanes with such rows, and the ready planner waited for its task until the step
// timed out.
//
// The control is a planner a stop left queued with its session kept: no relaunch of the boot's
// takes it up, and the boot's fact writes its start, as a stop keeps nothing off.
//
// The negative control is the engine reading no relaunch (workflow.Config.BootRelaunches nil):
// the boot's fact then writes a start row for the released launch too.
func TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	planning := func(key string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: key}
	}
	unfinished, stopped := "LEGION-1", "LEGION-2"
	relaunched := mustClaimToken(t, unfinished, claim.RolePlanner)
	seedWorkflowTreeIn(t, st, "legion", planning(unfinished), supervise.Claim{
		Token: relaunched, Project: "legion", Tree: unfinished, Issue: unfinished, Role: claim.RolePlanner, Generation: 1,
		State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
		BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
		LaunchFrom: supervise.LaunchFrom{Origin: "automatic"},
	})
	seedWorkflowTreeIn(t, st, "legion", planning(stopped), supervise.Claim{
		Token: mustClaimToken(t, stopped, claim.RolePlanner), Project: "legion", Tree: stopped, Issue: stopped, Role: claim.RolePlanner,
		Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_stopped",
	})

	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	// The restore is handed what the boot reads: the project's live claims (openSupervision).
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	restored, err := sup.restore(ctx, stored)
	if err != nil || len(restored) != 1 || restored[0] != relaunched {
		t.Fatalf("restore = %v, %v; want the planner's launch of %s restored as unfinished", restored, err, unfinished)
	}
	machine, _ := sup.Machine(relaunched)
	s := &supervision{log: quietLogger(), supervisor: sup}
	if outcome := s.releaseUnfinishedClaim(ctx, relaunched, machine); outcome != releaseQueued {
		t.Fatalf("the boot's release of the unfinished launch ended %v, want it released to queued for the boot's relaunch", outcome)
	}
	if state, _ := storedState(t, pool, relaunched); state != string(supervise.StateQueued) {
		t.Fatalf("the store holds the released claim %s, want it queued as the boot's fact reads it before the relaunch", state)
	}

	// The engine is configured as the daemon configures it (openWorkflow): it reads the boot's
	// relaunches through the outbox attach stored.
	w := &workflowRuntime{}
	w.outboxWake.Store(&outbox{supervisor: sup})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, BootRelaunches: w.bootRelaunches}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	if got := deliverableStarts(t, pool, unfinished); got != 0 {
		t.Errorf("the boot wrote %d start rows for the planner of %s, whose launch its own relaunch takes up; want none", got, unfinished)
	}
	if got := deliverableStarts(t, pool, stopped); got != 1 {
		t.Errorf("the boot wrote %d start rows for the planner of %s, which a stop left queued; want the one start of its phase", got, stopped)
	}
}

// relaunchUnanswered is a claim store whose database does not answer, while the call's flag
// holds, one of the two calls a relaunch makes of it before its launch is written: the admission
// (Store.AdmitClaim, admission), which fails as a write that ran out its deadline fails, which the
// claim-write policy owes rather than refuses (fault.ClaimWrite), and the tree lifecycle check
// after it (Store.CheckLaunch, lifecycle), which fails the same way. Every other call goes to the
// store it wraps.
type relaunchUnanswered struct {
	supervise.Store
	admission, lifecycle atomic.Bool
}

func (s *relaunchUnanswered) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if s.admission.Load() {
		return supervise.Claim{}, fmt.Errorf("admit claim %s: %w", c.Token, context.DeadlineExceeded)
	}
	return s.Store.AdmitClaim(ctx, c)
}

func (s *relaunchUnanswered) CheckLaunch(ctx context.Context, c supervise.Claim) error {
	if s.lifecycle.Load() {
		return fmt.Errorf("launch claim %s: %w", c.Token, context.DeadlineExceeded)
	}
	return s.Store.CheckLaunch(ctx, c)
}

// The boot releases a planner's unfinished launch to queued, and its fact passes the claim over,
// since the boot's own relaunch takes the launch up
// (TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp). That relaunch (launchUnfinished's
// spawn) then meets a database that does not answer its admission, or the tree lifecycle check
// after it. The supervisor logs a failed decision and drops its event (decisionFailed), and no
// start row covers the claim, so the relaunch is the machine's to make again: the claim waits,
// queued with the relaunch owed in its row where its admission met the database and launching with
// no process where the check after a landed admission did, which the boot's start of the queued
// owners reads either way as taken up by the boot's relaunch (supervise.Machine.BootRelaunchOwed),
// and the machine launches it at the probe interval once the database answers. No start row is
// written for it at any point, also where the boot's fact applies only after the relaunch failed,
// while its retry waits.
//
// The negative control is the relaunch arming nothing where the database did not answer: nothing
// launches the claim before its role's next start or the next boot.
func TestABootRelaunchTheDatabaseDidNotAnswerIsMadeAgainAtTheProbeInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		unanswered func(*relaunchUnanswered) *atomic.Bool
		// factAfter is whether the boot's fact applies after the relaunch's failed decision
		// rather than before the relaunch.
		factAfter bool
	}{
		{"its admission", func(s *relaunchUnanswered) *atomic.Bool { return &s.admission }, false},
		{"its tree lifecycle check", func(s *relaunchUnanswered) *atomic.Bool { return &s.lifecycle }, false},
		{"its admission, the boot's fact applying after the failure", func(s *relaunchUnanswered) *atomic.Bool { return &s.admission }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := pg.Worker(context.Background(), pg.ClassSupervise)
			pool := isolatedOutboxPool(t)
			st, err := store.Open(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			unfinished := "LEGION-1"
			relaunched := mustClaimToken(t, unfinished, claim.RolePlanner)
			seedWorkflowTreeIn(t, st, "legion", record.Issue{Key: unfinished, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: unfinished, Title: unfinished, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true,
				Rank: unfinished}, supervise.Claim{
				Token: relaunched, Project: "legion", Tree: unfinished, Issue: unfinished, Role: claim.RolePlanner, Generation: 1,
				State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
				BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
				LaunchFrom: supervise.LaunchFrom{Origin: "automatic"},
			})

			calls := &relaunchUnanswered{Store: st}
			unanswered := tc.unanswered(calls)
			rt, clock := fake.NewRuntime(), &heldClock{}
			sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: calls, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				RefreshGate:    supervise.NewRefreshGate(0),
				Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
			}
			t.Cleanup(sup.stop)
			stored, err := sup.EveryClaimOfProject(ctx)
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			if restored, err := sup.restore(ctx, stored); err != nil || len(restored) != 1 || restored[0] != relaunched {
				t.Fatalf("restore = %v, %v; want the planner's launch of %s restored as unfinished", restored, err, unfinished)
			}
			machine, _ := sup.Machine(relaunched)
			s := &supervision{log: quietLogger(), supervisor: sup}
			if outcome := s.releaseUnfinishedClaim(ctx, relaunched, machine); outcome != releaseQueued {
				t.Fatalf("the boot's release of the unfinished launch ended %v, want it released to queued for the boot's relaunch", outcome)
			}
			w := &workflowRuntime{}
			w.outboxWake.Store(&outbox{supervisor: sup})
			engine := workflow.New(record.NewStore(), workflow.Config{Project: "LEGION", Repositories: testRepositories, BootRelaunches: w.bootRelaunches}, quietLogger(), workflowtest.Core)
			bootFact := func() {
				t.Helper()
				if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
					t.Fatalf("apply the boot: %v", err)
				}
				if got := deliverableStarts(t, pool, unfinished); got != 0 {
					t.Fatalf("the boot wrote %d start rows for the planner whose launch its own relaunch takes up; want none", got)
				}
			}
			if !tc.factAfter {
				bootFact()
			}

			// The relaunch launchUnfinished posts for the released launch, over a database that
			// does not answer the call.
			unanswered.Store(true)
			if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: relaunched, Unfinished: true}); err == nil {
				t.Fatal("the boot's relaunch the database did not answer answered nil; want the call's failure, which the boot logs")
			}
			if !machine.BootRelaunchOwed() {
				t.Errorf("the boot's relaunch the database did not answer left the claim %s with nothing reading it taken up by that relaunch; want it still the relaunch's, so no start of the queued owners runs beside it",
					machine.View().State)
			}
			if got := len(launchesOf(rt, relaunched)); got != 0 {
				t.Fatalf("the boot's relaunch the database did not answer launched the planner %d times, want none", got)
			}
			if tc.factAfter {
				bootFact()
			}

			unanswered.Store(false)
			// The retry waits on the boot's relaunch's own timer where the admission met the
			// database, and on the launch's where the lifecycle check after a landed admission did.
			if fired := clock.fireKind(supervise.TimerBootRelaunch) + clock.fireKind(supervise.TimerRelaunch); fired != 1 {
				t.Fatalf("fired %d retries of the relaunch, want the one the failure armed", fired)
			}
			if got := len(launchesOf(rt, relaunched)); got != 1 {
				t.Fatalf("once the database answers, the planner of %s was launched %d times at the probe interval, want once: nothing else launches it before its role's next start or the next boot",
					unfinished, got)
			}
			if state, _ := storedState(t, pool, relaunched); state != string(supervise.StateLaunching) {
				t.Errorf("the store holds the relaunched planner %s, want it launching", state)
			}
			if got := deliverableStarts(t, pool, unfinished); got != 0 {
				t.Errorf("%d start rows were written for the planner the boot's relaunch launched; want none", got)
			}
		})
	}
}

// storedState is token's claim state and session as the store holds them.
func storedState(t *testing.T, pool *store.Pool, token claim.Token) (string, string) {
	t.Helper()
	var state, session string
	if err := pool.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return state, session
}
