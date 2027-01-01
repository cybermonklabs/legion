package daemon

import (
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestARefusedStartOpensAndReplacesItsPodBeforeTheSweepsTick(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{podRoundWanted: true}, readyWorker(claim.RoleImplementer))
	token := rig.tokens[claim.RoleImplementer]
	machine := rig.machineOf(claim.RoleImplementer)
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	ctx, cancel := context.WithCancel(rig.ctx)
	asked, release := make(chan supervise.Claim, 1), make(chan struct{})
	rig.rt.HoldReplacePod(func() {
		rig.rt.HoldReplacePod(nil)
		asked <- machine.View().Claim
		select {
		case <-release:
		case <-ctx.Done():
		}
	})
	rig.s.plan.orphanSweep = time.Hour
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise))
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, "the orphan sweep to stop", stopped)
	}
	t.Cleanup(stop)

	rig.diesRefused(claim.RoleImplementer)
	resumes := rig.rt.CallsOf("Resume")
	if len(resumes) != 1 {
		t.Fatalf("Resume was called %+v, want one refused start", resumes)
	}
	refused := resumes[0].Spec.Generation
	held := testwait.Receive(t, "the pod's replacement with no sweep's tick", asked)
	if held.UpdateRound != podUpdateRound || held.UpdateReasons != podUpdateExchangeDrift {
		t.Errorf("ReplacePod was asked with the round %q open for %q, want the round %q for the drift the runtime read through the awaited pod, %q",
			held.UpdateRound, held.UpdateReasons, podUpdateRound, podUpdateExchangeDrift)
	}
	close(release)
	testwait.Eventually(t, "the round's end after its replacement", func() bool {
		return machine.Published().UpdateRound == ""
	})
	stop()
	if sweeps := rig.rt.CallsOf("ReconcileOrphans"); len(sweeps) != 0 {
		t.Fatalf("ReconcileOrphans was called %+v, want no sweep tick", sweeps)
	}
	replaced := rig.replacements()
	if len(replaced) != 1 {
		t.Fatalf("ReplacePod was asked %+v, want once", replaced)
	}
	if got := replaced[0].Pod; got.Claim != token || got.Locator == nil ||
		!reflect.DeepEqual(*got.Locator, awaitedLocator(token, podUpdatePod, refused)) {
		t.Fatalf("ReplacePod was asked %+v, want the refused claim's own locator in pod %s", got, podUpdatePod)
	}
}

func TestTheDaemonsSupervisionWakesThePodRoundWalkAtAMachinesAsk(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), isolatedOutboxPool(t).Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	cfg := config.Config{Project: "T" + randomSuffix(t)[:9], StateDir: shortTempDir(t), Runtime: config.Runtime{Name: "tmux"},
		WorkerRPCTimeout: 5 * time.Second}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	s, err := openSupervision(t.Context(), cfg, quietLogger(), plan{
		project: project, stream: "unix://" + filepath.Join(cfg.StateDir, streamSocket),
		newRuntime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, release: &projectRelease{},
	}, st, nil, nil, appauth.RoleApps{}, nil, nil, 0, supervise.NewRefreshGate(0), nil)
	if err != nil {
		t.Fatalf("openSupervision: %v", err)
	}
	t.Cleanup(s.stop)

	wanted := s.supervisor.deps.PodRoundWanted
	if wanted == nil {
		t.Fatal("openSupervision leaves the machines' Deps.PodRoundWanted nil: a start that waits for its pod's round waits for the next sweep")
	}
	select {
	case <-s.supervisor.podRounds:
		t.Fatal("the orphan sweep's pod round walk was woken before any machine asked")
	default:
	}
	wanted(strings.ToUpper(cfg.Project) + "-219")
	select {
	case <-s.supervisor.podRounds:
	default:
		t.Fatal("a machine's ask for its pod's round left the orphan sweep's pod round walk unwoken")
	}
}
