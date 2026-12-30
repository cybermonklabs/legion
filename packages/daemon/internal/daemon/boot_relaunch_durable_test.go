package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBootRecoversLaunchAfterCommittedRequeue(t *testing.T) {
	t.Parallel()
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
		Pending: &supervise.Delivery{ID: deliveryID, Task: "plan the change", Phase: phase.Planning, Generation: 1, QueuedAt: time.Now().UTC()},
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
	if err != nil || !found || settled.Generation != 2 || settled.Locator == nil {
		t.Fatalf("the reopened store holds generation %d, locator %+v (found %t, err %v), want the replacement process at generation 2",
			settled.Generation, settled.Locator, found, err)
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
