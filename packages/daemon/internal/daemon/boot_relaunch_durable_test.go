package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheDaemonRelaunchesAnArchitectAfterRestartDuringItsExitWait(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	cfg := testConfig(t)
	project := claimProjectOf(t, cfg)
	issue := cfg.Project + "-1"
	token, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	writePrompt(t, cfg, token)
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	seedWorkflowTreeIn(t, st, project, record.Issue{
		Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project,
		Tree: issue, Title: issue, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: issue,
	}, supervise.Claim{
		Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleArchitect,
		State: supervise.StateReady, Generation: 1, PluginContract: api.DaemonAPIVersion(),
		Locator: pluginTestLocator(token),
	})
	first, firstRuntime := newOutboxSupervisor(t, project, cfg.StateDir)
	onTheClaimsStore(first, st, false)
	first.deps.ExitAwaits = func(context.Context, supervise.Claim) (bool, error) { return false, nil }
	claims, err := first.LiveClaims(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.restore(ctx, claims); err != nil {
		t.Fatal(err)
	}
	machine, ok := first.Machine(token)
	if !ok {
		t.Fatal("the first supervisor did not restore the architect")
	}
	if err := machine.Handle(ctx, supervise.RequestExit{Claim: token, Generation: 1, Reason: "done"}); err != nil {
		t.Fatal(err)
	}
	first.stop()
	if got := launchesOf(firstRuntime, token); len(got) != 0 {
		t.Fatalf("the first supervisor made %d launches before it stopped, want zero", len(got))
	}
	held, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || held.State != supervise.StateQueued || held.Budgets.LaunchFailures != 1 {
		t.Fatalf("the exit left %s with %d failed launches (found %t, err %v), want queued with one failure",
			held.State, held.Budgets.LaunchFailures, found, err)
	}

	rt := fake.NewRuntime()
	opts := fakeRuntime(rt, &built{})
	opts.clock = supervise.RealClock{}
	restarted := startDaemon(t, cfg, opts)
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the restarted daemon to record the architect's replacement process", func() bool {
		c, found, err := st.ReadClaim(ctx, token)
		return err == nil && found && c.Generation == 2 && c.Locator != nil
	})
	restarted.stop()
	if got := launchesOf(rt, token); len(got) != 1 {
		t.Fatalf("the restarted daemon made %d replacement launches, want one", len(got))
	}
}

func TestBootRecoversLaunchAfterCommittedRequeue(t *testing.T) {
	t.Parallel()
	testBootRecoversLaunch(t, false, true)
}

func TestBootRecoversPacedProjectReleaseLaunch(t *testing.T) {
	t.Parallel()
	t.Run("the first boot starts it", func(t *testing.T) {
		testBootRecoversLaunch(t, true, false)
	})
	t.Run("the next boot starts it after a crash following requeue", func(t *testing.T) {
		testBootRecoversLaunch(t, true, true)
	})
}

func testBootRecoversLaunch(t *testing.T, releaseStopped, crashAfterRequeue bool) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	cfg := testConfig(t)
	project := claimProjectOf(t, cfg)
	issue := cfg.Project + "-1"
	const deliveryID = "boot-requeue-work"
	openStore := func() *store.Store {
		t.Helper()
		st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
		if err != nil {
			t.Fatalf("open the store: %v", err)
		}
		t.Cleanup(st.Close)
		return st
	}
	firstStore := openStore()
	migrateTestStore(t, ctx, cfg.PostgresDSN, firstStore)
	token, err := claim.NewToken(project, issue, claim.RolePlanner)
	if err != nil {
		t.Fatal(err)
	}
	writePrompt(t, cfg, token)
	seedWorkflowTreeIn(t, firstStore, project, record.Issue{
		Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: cfg.Project,
		Tree: issue, Title: issue, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: issue,
	}, supervise.Claim{
		Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RolePlanner,
		State: supervise.StateLaunching, Generation: 1, PluginContract: api.DaemonAPIVersion(),
		BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
		ProjectReleaseStopped: releaseStopped,
		Pending:               &supervise.Delivery{ID: deliveryID, Task: "plan the change", Phase: phase.Planning, Generation: 1, QueuedAt: time.Now().UTC()},
	})

	restore := func(st *store.Store) (*supervision, *fake.Runtime, []claim.Token) {
		t.Helper()
		sup, rt := newOutboxSupervisor(t, project, t.TempDir())
		onTheClaimsStore(sup, st, false)
		sup.deps.PluginContract = api.DaemonAPIVersion()
		claims, err := sup.LiveClaims(ctx)
		if err != nil {
			t.Fatalf("read the boot's live claims: %v", err)
		}
		if len(claims) != 1 || claims[0].Token != token {
			t.Fatalf("the boot read %v, want claim %s alone", claims, token)
		}
		unfinished, err := sup.restore(ctx, claims)
		if err != nil {
			t.Fatalf("restore the boot's live claims: %v", err)
		}
		return &supervision{log: sup.log, supervisor: sup, runtime: rt, refreshGate: sup.deps.RefreshGate}, rt, unfinished
	}

	first, firstRuntime, unfinished := restore(firstStore)
	if len(unfinished) != 1 || unfinished[0] != token {
		t.Fatalf("first boot restored unfinished claims %v, want %s alone", unfinished, token)
	}
	if !crashAfterRequeue {
		if refused := first.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
			t.Fatalf("first boot refused unfinished launches %v", refused)
		}
		launches := launchesOf(firstRuntime, token)
		if len(launches) != 1 || launches[0].Spec.Generation != 2 {
			t.Fatalf("first boot made replacement launches %+v, want one launch at generation 2", launches)
		}
		stored, found, err := firstStore.ReadClaim(ctx, token)
		if err != nil || !found || stored.Generation != 2 || stored.Locator == nil || stored.ProjectReleaseStopped || stored.BootRelaunchOwed {
			t.Fatalf("first boot recorded generation %d, locator %+v, release stop %t, relaunch owed %t (found %t, err %v), want the replacement process with both marks cleared",
				stored.Generation, stored.Locator, stored.ProjectReleaseStopped, stored.BootRelaunchOwed, found, err)
		}
		return
	}
	machine, ok := first.supervisor.Machine(token)
	if !ok {
		t.Fatalf("first boot restored no machine for %s", token)
	}
	if outcome := first.releaseUnfinishedClaim(ctx, token, machine); outcome != releaseQueued {
		t.Fatalf("first boot's unfinished launch release = %v, want queued", outcome)
	}
	first.supervisor.stop()
	firstStore.Close()
	if got := len(launchesOf(firstRuntime, token)); got != 0 {
		t.Fatalf("first boot made %d replacement launches before the crash, want 0", got)
	}

	secondStore := openStore()
	requeued, found, err := secondStore.ReadClaim(ctx, token)
	if err != nil || !found || requeued.State != supervise.StateQueued || requeued.Generation != 1 || requeued.Locator != nil {
		t.Fatalf("after the first boot the reopened store holds state %s, generation %d, locator %+v (found %t, err %v), want queued at generation 1 with no process",
			requeued.State, requeued.Generation, requeued.Locator, found, err)
	}
	if !requeued.BootRelaunchOwed || requeued.ProjectReleaseStopped != releaseStopped {
		t.Fatalf("after the first boot's requeue, relaunch owed = %t and release stop = %t, want true and %t",
			requeued.BootRelaunchOwed, requeued.ProjectReleaseStopped, releaseStopped)
	}
	if requeued.Pending == nil || requeued.Pending.ID != deliveryID {
		t.Fatalf("the committed requeue left pending delivery %+v, want %s", requeued.Pending, deliveryID)
	}
	secondRuntime := fake.NewRuntime()
	second := startDaemon(t, cfg, fakeRuntime(secondRuntime, &built{}))
	bound := testwait.Bounded(t, 10*time.Second, time.Second)
	awaiting, endAwait := context.WithTimeout(ctx, bound)
	lastStored := requeued
	recorded := testwait.Holds(bound, testwait.Poll, func() bool {
		c, found, err := secondStore.ReadClaim(awaiting, token)
		if err == nil && found {
			lastStored = c
		}
		return lastStored.Generation == 2 && lastStored.Locator != nil
	})
	endAwait()
	second.stop()
	launches := launchesOf(secondRuntime, token)
	if len(launches) != 1 {
		t.Fatalf("second boot made %d replacement launches, want 1 (last stored state %s, generation %d)",
			len(launches), lastStored.State, lastStored.Generation)
	}
	if launches[0].Spec.Generation != 2 {
		t.Fatalf("second boot launched generation %d, want 2", launches[0].Spec.Generation)
	}
	if !recorded {
		t.Fatalf("second boot did not record the replacement process (last stored generation %d, locator %+v)",
			lastStored.Generation, lastStored.Locator)
	}
	secondStore.Close()

	thirdStore := openStore()
	settled, found, err := thirdStore.ReadClaim(ctx, token)
	if err != nil || !found || settled.Generation != 2 || settled.Locator == nil || settled.ProjectReleaseStopped || settled.BootRelaunchOwed {
		t.Fatalf("the reopened store holds generation %d, locator %+v, release stop %t, relaunch owed %t (found %t, err %v), want the replacement process with both marks cleared",
			settled.Generation, settled.Locator, settled.ProjectReleaseStopped, settled.BootRelaunchOwed, found, err)
	}
	third, thirdRuntime, unfinished := restore(thirdStore)
	if len(unfinished) != 0 {
		t.Fatalf("third boot recovered %v, want no outstanding relaunch after the process was recorded", unfinished)
	}
	if refused := third.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("third boot refused unfinished launches %v", refused)
	}
	if got := len(launchesOf(thirdRuntime, token)); got != 0 {
		t.Fatalf("third boot made %d duplicate launches, want 0", got)
	}
}

func TestTheOutboxEndSessionCancelsACommittedBootRequeue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		endSession   bool
		wantLaunches int
	}{
		{name: "no end leaves the launch owed", wantLaunches: 1},
		{name: "the current end cancels the launch", endSession: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			cfg := testConfig(t)
			project := claimProjectOf(t, cfg)
			key := cfg.Project + "-1"
			issue := record.Issue{Key: key, Tree: key, Project: cfg.Project, Repo: "acme/widgets",
				DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: key, Phase: phase.Planning,
				Generation: 1, Status: "in_progress", HandedOver: true, Rank: key}
			token, err := claim.NewToken(project, key, claim.RolePlanner)
			if err != nil {
				t.Fatal(err)
			}
			openStore := func() *store.Store {
				t.Helper()
				st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
				if err != nil {
					t.Fatalf("open the store: %v", err)
				}
				t.Cleanup(st.Close)
				return st
			}
			readClaim := func(st *store.Store) supervise.Claim {
				t.Helper()
				c, found, err := st.ReadClaim(ctx, token)
				if err != nil || !found {
					t.Fatalf("read claim %s: found %t, error %v", token, found, err)
				}
				return c
			}
			restore := func(st *store.Store) (*supervision, *fake.Runtime, []claim.Token) {
				t.Helper()
				sup, rt := newOutboxSupervisor(t, project, t.TempDir())
				onTheClaimsStore(sup, st, false)
				sup.deps.PluginContract = api.DaemonAPIVersion()
				claims, err := sup.LiveClaims(ctx)
				if err != nil || len(claims) != 1 || claims[0].Token != token {
					t.Fatalf("read the boot's live claims: got %v, error %v, want claim %s alone", claims, err, token)
				}
				unfinished, err := sup.restore(ctx, claims)
				if err != nil {
					t.Fatalf("restore the boot's live claims: %v", err)
				}
				return &supervision{log: sup.log, supervisor: sup, runtime: rt, refreshGate: sup.deps.RefreshGate}, rt, unfinished
			}

			firstStore := openStore()
			migrateTestStore(t, ctx, cfg.PostgresDSN, firstStore)
			writePrompt(t, cfg, token)
			seedWorkflowTreeIn(t, firstStore, project, issue, supervise.Claim{
				Token: token, Project: project, Tree: key, Issue: key, Role: claim.RolePlanner,
				State: supervise.StateLaunching, Generation: 1, ServingGeneration: 1, PluginContract: api.DaemonAPIVersion(),
				BootTokenHash: supervise.HashBootToken("the previous daemon's launch"),
				Pending:       &supervise.Delivery{ID: "boot-requeue-work", Task: "plan the change", Phase: phase.Planning, Generation: 1, QueuedAt: time.Now().UTC()},
			})
			first, firstRuntime, unfinished := restore(firstStore)
			machine, found := first.supervisor.Machine(token)
			if !found || len(unfinished) != 1 || unfinished[0] != token {
				t.Fatalf("first boot found machine %t and unfinished claims %v, want %s alone", found, unfinished, token)
			}
			if outcome := first.releaseUnfinishedClaim(ctx, token, machine); outcome != releaseQueued {
				t.Fatalf("first boot's unfinished launch release = %v, want queued", outcome)
			}
			before := readClaim(firstStore)
			if !before.BootRelaunchOwed || before.State != supervise.StateQueued || before.Generation != 1 || before.Locator != nil {
				t.Fatalf("committed requeue: owed = %t, state = %s, generation = %d, locator = %+v, want owed and queued at generation 1 with no locator",
					before.BootRelaunchOwed, before.State, before.Generation, before.Locator)
			}

			if tc.endSession {
				pool, records := firstStore.Pool(), record.NewStore()
				runner := &outbox{pool: pool, records: records, trees: firstStore, supervisor: first.supervisor,
					project: project, dispatchProject: cfg.Project, now: time.Now, log: quietLogger()}
				row := mustOutboxRow(t, key, record.SuperviseRequest{Op: "end_session", Tree: key,
					Role: claim.RolePlanner, Generation: issue.Generation, Reason: "the workflow ends the planner's session"}, time.Now().UTC())
				enqueueOutbox(t, pool, records, row)
				if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'end_session'", key).Scan(&row.ID); err != nil {
					t.Fatalf("read the committed end_session row: %v", err)
				}
				if row.ID <= 0 || row.ID < before.LastStartRow {
					t.Fatalf("end_session row %d must be current after start row %d", row.ID, before.LastStartRow)
				}
				if err := runner.runRow(pg.Worker(ctx, pg.ClassOutbox), row); err != nil {
					t.Fatalf("run the end_session outbox row %d: %v", row.ID, err)
				}
				var remains bool
				if err := pool.QueryRow(ctx, "select exists (select from outbox where id = $1)", row.ID).Scan(&remains); err != nil || remains {
					t.Fatalf("end_session outbox row %d still present = %t, error %v, want row consumed", row.ID, remains, err)
				}
			}
			first.supervisor.stop()
			firstStore.Close()
			if got := len(launchesOf(firstRuntime, token)); got != 0 {
				t.Fatalf("first boot made %d replacement launches before restart, want 0", got)
			}

			secondStore := openStore()
			requeued := readClaim(secondStore)
			if want := !tc.endSession; requeued.BootRelaunchOwed != want {
				t.Errorf("before restart, persisted boot_relaunch_owed = %t, want %t after end_session = %t", requeued.BootRelaunchOwed, want, tc.endSession)
			}
			second, secondRuntime, unfinished := restore(secondStore)
			if refused := second.launchUnfinished(ctx, waitingLaunches(unfinished)); len(refused) != 0 {
				t.Fatalf("second boot refused unfinished launches %v", refused)
			}
			second.supervisor.stop()
			if got := len(launchesOf(secondRuntime, token)); got != tc.wantLaunches {
				t.Errorf("second boot made %d replacement launches after end_session = %t, want %d", got, tc.endSession, tc.wantLaunches)
			}
			settled := readClaim(secondStore)
			if settled.Generation != before.Generation+uint64(tc.wantLaunches) || (settled.Locator != nil) != (tc.wantLaunches == 1) {
				t.Errorf("second boot recorded generation %d and locator %+v, want %d new launches after generation %d",
					settled.Generation, settled.Locator, tc.wantLaunches, before.Generation)
			}
		})
	}
}
