package daemon

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestABootFinishesTheRecordOfAStartsMadeActBeforeItLaunchesTheStartAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		sweep bool
	}{
		{name: "no round sweep ticks"},
		{name: "control: a round sweep runs at the same time", sweep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateLaunching, contract: api.DaemonAPIVersion()})
			holder := &launchRounds{}
			holder.bind(rig.s.roundPodEndsAtLaunch, rig.s.recordLaunchTakes, rig.s.tellLaunchTook)
			if err := holder.takes(rig.ctx, movedFacetTaken(rig, "launch-op-answer-lost")); err != nil {
				t.Fatalf("the record of what the start's launch takes: %v", err)
			}
			if records := rig.replacementRecords(); records != 1 {
				t.Fatalf("the daemon holds %d records of the start's act before it stops, want 1", records)
			}

			booted := rig.restart()
			booted.rt.ScriptIssuePod(podUpdateIssue, "pod-after-the-act")
			var mu sync.Mutex
			var standing []int
			atLaunch := func(context.Context) error {
				n := booted.replacementRecords()
				mu.Lock()
				defer mu.Unlock()
				standing = append(standing, n)
				return nil
			}
			booted.rt.OnSpawn, booted.rt.OnResume = atLaunch, atLaunch
			swept := make(chan struct{})
			if tc.sweep {
				go func() {
					defer close(swept)
					booted.s.reconcilePodUpdates(pg.ForConcurrentWorker(booted.ctx), booted.snapshot())
				}()
			} else {
				close(swept)
			}
			booted.s.bootRelaunch([]claim.Token{booted.tokens[claim.RoleImplementer]}, nil, true)
			launches := func() []int {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(standing)
			}
			testwait.Eventually(t, "the boot's relaunch of the start", func() bool { return len(launches()) > 0 })
			testwait.Receive(t, "the round sweep to end", swept)
			testwait.Returns(t, "the relaunched machine's decisions in flight to end", booted.heldMachine(claim.RoleImplementer).Wait)

			if got := launches(); len(got) != 1 || got[0] != 0 {
				t.Fatalf("the relaunch launched %d times, over %v standing records of the start's act; want one launch over none: the boot finishes the record before it relaunches",
					len(got), got)
			}
			if records := booted.replacementRecords(); records != 0 {
				t.Fatalf("the daemon holds %d records of the start's act after the boot, want none", records)
			}
		})
	}
}

type bootActReads struct {
	*fake.Runtime
	served <-chan struct{}
	bound  time.Duration

	mu    sync.Mutex
	reads []bool
}

func (r *bootActReads) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	served := false
	select {
	case <-r.served:
		served = true
	case <-time.After(r.bound):
	case <-ctx.Done():
		return ctx.Err()
	}
	err := r.Runtime.ReadAct(ctx, issue, act, decide)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reads = append(r.reads, served)
	return err
}

func (r *bootActReads) servedAtReads() []bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reads)
}

func TestABootServesWhileItFinishesTheRecordsOfActsAndRelaunchesOnlyOnceTheyAreFinished(t *testing.T) {
	t.Parallel()
	const bound = 5 * time.Second
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue := cfg.Project + "-5"
	token, err := claim.NewToken(project, issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	putClaim(t, cfg, supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion()})
	writePrompt(t, cfg, token)
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.RecordPodReplacement(ctx, project, store.PodReplacement{Operation: "op-before-the-boot", Issue: issue, PodUID: "uid-pod-before",
		Act:    runtime.PodAct("uid-pod-before"),
		Record: fmt.Appendf(nil, `{"claim":%q,"generation":1,"why":"the previous daemon's launch replaced the pod","at":"2026-12-28T00:00:00Z"}`, token)}); err != nil {
		t.Fatalf("record the previous daemon's act: %v", err)
	}
	standing := func() int {
		records, err := st.PodReplacements(ctx, project)
		if err != nil {
			t.Errorf("read the records of acts: %v", err)
		}
		return len(records)
	}
	served := make(chan struct{})
	rt := &bootActReads{Runtime: fake.NewRuntime(), served: served, bound: bound}
	type launched struct {
		standing int
		reads    []bool
	}
	launches := make(chan launched, 8)
	atLaunch := func(context.Context) error {
		select {
		case launches <- launched{standing: standing(), reads: rt.servedAtReads()}:
		default:
		}
		return nil
	}
	rt.OnSpawn, rt.OnResume = atLaunch, atLaunch
	o := fakeRuntime(rt, &built{})
	o.clock = nil
	o.beforeServingLatched = func(context.Context) { close(served) }
	startDaemon(t, cfg, o)

	got := testwait.Receive(t, "the boot's relaunch of the start", launches)
	if reads := rt.servedAtReads(); len(reads) == 0 || !reads[0] {
		t.Fatalf("the boot read the record's act %d times, the API served before each read %v; want the first read made while the API serves: the boot's finish pass runs beside the API, not before it",
			len(reads), reads)
	}
	if got.standing != 0 || len(got.reads) == 0 {
		t.Fatalf("the relaunch launched over %d standing records, after %d reads of the record's act; want it held until the finish pass forgot the record",
			got.standing, len(got.reads))
	}
}
