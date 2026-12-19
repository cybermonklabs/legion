package sandbox

import (
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// stillInitAnotherRepositoryWarning is what a launch logs when it replaces a pod still before its
// launchers that fills a clone of another repository than the launch's.
const stillInitAnotherRepositoryWarning = "sandbox runtime: replacing a pod still in workspace-init that fills a clone of another repository than its issue's"

// cacheRunningBetweenBackOffs is a crash-looping cache's container in the moment it runs between
// two of its back-offs: running, not ready, restarted.
func cacheRunningBetweenBackOffs(p *corev1.Pod) {
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: cacheContainer, RestartCount: 5, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}}
}

// failCache puts the cache of repo in a crash loop (crashLooping) and waits until the runtime's
// store holds it failing, and then for two rechecks more, so the launch's wait for its role
// launcher has read it so.
func (g *rig) failCache(repo ghrepo.Repository) {
	g.t.Helper()
	cacheStored(g, repo)
	g.update(g.pod(CacheSandboxName(testProject, repo)), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodRunning
		crashLooping(p)
	})
	g.eventually("the store to hold the repository cache failing", func() bool {
		status, _ := g.r.RepositoryCache(repo)
		return status.State == cacheFailing
	})
	time.Sleep(2 * recheckInterval)
}

// A launch whose pod's workspace-init waits for a repository cache that is failing gives the pod
// no more time for that wait: no clone can be filled while the cache crash-loops, so the wait stops
// extending its deadline once it sees the cache failing, and the launch gives up at the boot
// timeout, naming the cache, rather than at the end of ProvisionBound (295 minutes at the
// defaults). A crash-looping cache's container runs for a moment between its back-offs, so the
// wait reads the cache as failing from then until it sees it ready. Before, a cache that never
// became ready (one that refuses its repository's object format, say) held the launch, the machine
// that ran it and the issue pod's launch turn for the whole bound at each of the claim's three
// tries.
func TestALaunchGivesUpAtTheBootTimeoutOnAPodWhoseRepositoryCacheIsFailing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	result := make(chan error, 1)
	go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
	g.pendingPod(SandboxName(spec.Claim), initializing)
	g.failCache(spec.Repository)
	failing := time.Now()
	g.update(g.pod(CacheSandboxName(testProject, spec.Repository)), cacheRunningBetweenBackOffs)

	select {
	case err := <-result:
		want := "; its workspace-init is still running; the repository cache of " + spec.Repository.String() + ", which workspace-init fills the clone from, is "
		if err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") || !strings.Contains(err.Error(), want) {
			t.Fatalf("Spawn = %v, want the launcher wait's timeout naming workspace-init and %q", err, want)
		}
		if !strings.Contains(err.Error(), "seen failing") {
			t.Errorf("Spawn = %v, want it to say the wait stopped once the cache was seen failing", err)
		}
	case <-time.After(3*g.opts.BootTimeout + 5*time.Second):
		t.Fatalf("the launch still waits %s after its pod's repository cache was seen failing, past the boot timeout %s",
			time.Since(failing).Round(time.Second), g.opts.BootTimeout)
	}
}

// A cache that was failing and then becomes ready lets its pod's fill go on, so the wait extends
// its deadline again while the pod provisions, past the boot timeout, and the launch starts the
// role once the launcher connects, charged nothing: only a cache that stays failing ends the wait
// early.
func TestALaunchWaitsAgainOnceItsFailingRepositoryCacheIsReady(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	result := make(chan error, 1)
	go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
	name := SandboxName(spec.Claim)
	g.pendingPod(name, initializing)
	g.failCache(spec.Repository)
	g.update(g.pod(CacheSandboxName(testProject, spec.Repository)), func(p *corev1.Pod) {
		p.Status.PodIP = "10.0.0.5"
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: cacheContainer, Ready: true, RestartCount: 5, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
		p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	})
	g.eventually("the store to hold the repository cache ready", func() bool {
		status, _ := g.r.RepositoryCache(spec.Repository)
		return status.Ready
	})

	select {
	case err := <-result:
		t.Fatalf("the launch ended while its pod still provisioned from a cache that is ready again: %v", err)
	case <-time.After(g.opts.BootTimeout + time.Second):
	}
	g.update(g.pod(name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	g.launcher(spec.Claim)
	if err := testwait.Receive(t, "the launch", result); err != nil {
		t.Fatalf("Spawn = %v, want the role started once its launcher connected", err)
	}
}

// A claim whose launch's pod waits for a failing repository cache fails its launch at each try
// within the boot timeout, so its launch budget runs out and the claim is failed, reported as every
// launch whose failures ran out is, within minutes rather than the hours three tries of
// ProvisionBound took. Its machine then takes the end of the update round posted to it while it
// launched, which it could take only once the launch had ended: until it does, the claim records
// the round, and the daemon refuses to replace the issue's pod (409 POD_CHANGING).
func TestAClaimWhoseRepositoryCacheFailsFailsItsLaunchAndTakesTheEndOfItsRound(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	const round = supervise.PodRoundPrefix + "uid-pod-before"
	opened := rigNow
	machine, _, _ := loggedSandboxMachine(t, g, spec, supervise.Claim{
		Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateQueued,
		UpdateRound: round, UpdateOpenedAt: &opened,
	}, io.Discard)
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	name := SandboxName(spec.Claim)
	g.pendingPod(name, initializing)
	g.failCache(spec.Repository)
	ended := make(chan error, 1)
	go func() { ended <- machine.Handle(g.ctx, supervise.PodUpdateEnded{Claim: spec.Claim, Round: round}) }()

	bound := 3*(g.opts.BootTimeout+2*recheckInterval) + 10*time.Second
	select {
	case <-launched:
	case <-time.After(bound):
		t.Fatalf("the claim's launch still runs %s after its pod's repository cache was seen failing", bound)
	}
	if err := testwait.Receive(t, "the end of the round", ended); err != nil {
		t.Fatalf("PodUpdateEnded = %v, want the round's end taken", err)
	}
	got := machine.Claim()
	if got.State != supervise.StateFailed || got.UpdateRound != "" {
		t.Fatalf("claim = state %s, round %q; want failed, its launch failures run out, and in no round", got.State, got.UpdateRound)
	}
}

// A launch that finds its issue's pod still before its launchers (beforeLaunchers: in
// workspace-init, or before it) and filling a clone of another repository than the launch's own
// replaces the pod, so the role starts in a pod of its issue's repository now, with that
// repository's cache: no role has run in such a pod, so nothing of a role's work goes with it, and
// it holds no process an update round could ask first. Kept, it would fill the clone of a
// repository the issue no longer names, from that repository's cache, which may never become
// ready: an issue whose repository moved and moved back kept such a pod for as long as its launch
// waited on it. A pod of the same repository is kept, and so is a pod past its launchers whose
// repository moved: its roles' work is the update round's to keep (podupdate's repository drift).
func TestALaunchReplacesAPodStillInWorkspaceInitForAnotherRepository(t *testing.T) {
	t.Parallel()
	moved := ghrepo.MustParse("sjawhar/legion-moved")
	for _, tc := range []struct {
		name     string
		repo     func(ghrepo.Repository) ghrepo.Repository
		started  bool
		replaces bool
	}{
		{name: "in workspace-init, the issue's repository moved", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, replaces: true},
		{name: "in workspace-init, the same repository", repo: func(r ghrepo.Repository) ghrepo.Repository { return r }},
		{name: "past workspace-init, the issue's repository moved", repo: func(ghrepo.Repository) ghrepo.Repository { return moved }, started: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedLog{}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}), withTestBootTimeout())
			spec := workerSpec(t)
			name := SandboxName(spec.Claim)
			if tc.started {
				g.spawn(spec)
			} else {
				g.autoStart.Store(false)
				g.r.provisionBound = time.Second
				result := make(chan error, 1)
				go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
				g.pendingPod(name, initializing)
				if err := testwait.Receive(t, "the first try", result); err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") {
					t.Fatalf("Spawn = %v, want the launcher wait's timeout on a pod still in workspace-init", err)
				}
				g.autoStart.Store(true)
			}
			before := g.pod(name).UID

			next := spec
			next.Generation = 2
			next.Repository = tc.repo(spec.Repository)
			loc := g.spawn(next)
			if replaced := loc.Sandbox.PodUID != string(before); replaced != tc.replaces {
				t.Fatalf("the next try launched in pod %s, the earlier pod being %s: replaced %t, want %t", loc.Sandbox.PodUID, before, replaced, tc.replaces)
			}
			said := strings.Contains(logs.String(), stillInitAnotherRepositoryWarning)
			if said != tc.replaces {
				t.Errorf("the next try logged %q; want the replacement's warning said %t", logs.String(), tc.replaces)
			}
			if !tc.replaces {
				return
			}
			if repo, ok := fetchRepository(g.pod(name)); !ok || repo != moved {
				t.Errorf("the new pod's workspace-init fills %s (%t), want %s", repo, ok, moved)
			}
			if want := "http://" + CacheSandboxName(testProject, moved) + "." + testNamespace + ".svc:8418"; g.initEnv(name)["LEGION_REPOSITORY_CACHE_URL"] != want {
				t.Errorf("the new pod's workspace-init is told LEGION_REPOSITORY_CACHE_URL=%q, want %q", g.initEnv(name)["LEGION_REPOSITORY_CACHE_URL"], want)
			}
			if displaced := g.sandbox(name).Annotations[displacedAnnotation]; displaced == string(before) {
				t.Errorf("the Sandbox names the pod no role ran in, %s, displaced", before)
			}
			for _, want := range []string{"pod=" + name, "uid=" + string(before), "podRepository=" + spec.Repository.String(), "repository=" + moved.String()} {
				if !strings.Contains(logs.String(), want) {
					t.Errorf("the try that replaced the pod logged %q, want it to say %q", logs.String(), want)
				}
			}
		})
	}
}
