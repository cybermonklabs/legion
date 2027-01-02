package sandbox

import (
	"context"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func proberOptions() Options {
	opts := testOptions()
	opts.Tokens, opts.GitHubBundles, opts.Store, opts.StreamURL = nil, nil, nil, ""
	return opts
}

func asProber() rigOption {
	return func(g *rig, o *Options) {
		g.prober = true
		o.Tokens, o.GitHubBundles, o.Store, o.StreamURL = nil, nil, nil, ""
	}
}

var probeRunPattern = regexp.MustCompile(`^[0-9a-f]{8}$`)

func TestAProberNeedsNoSupervision(t *testing.T) {
	t.Parallel()
	if _, err := configure(proberOptions()); err == nil {
		t.Fatal("configure accepted options with no token source, store or connections; the control must refuse")
	}
	if _, err := configureProber(proberOptions()); err != nil {
		t.Fatalf("configureProber = %v, want the probe's options accepted", err)
	}
}

func TestTheAgentSandboxRuntimeRefusesRDSSessions(t *testing.T) {
	t.Parallel()
	opts := proberOptions()
	if _, err := configureProber(opts); err != nil {
		t.Fatalf("the supported session store must work before exercising the RDS refusal: %v", err)
	}
	opts.SessionStore = ompsessions.Store{
		Kind: ompsessions.StoreRDSIAM,
		Database: ompsessions.Database{
			Host: "sessions.abc123.us-west-2.rds.amazonaws.com", Port: 5432, Region: "us-west-2",
			Name: "legion_sessions", User: "legion_writer", CAFile: "/run/rds/ca-bundle.pem",
		},
	}
	if configured, err := configureProber(opts); err == nil || configured != nil {
		t.Fatal("the Agent Sandbox runtime configured a pod with the RDS session store")
	}
}

func TestAProberRefusesWhatTheFullRuntimeRefusesOfTheProbe(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*Options)
		want string
	}{
		{"no namespace", func(o *Options) { o.Namespace = "" }, "no namespace"},
		{"an image by tag", func(o *Options) { o.Image = "ghcr.io/example/legion-worker:latest" }, "is not pinned by digest"},
		{"the pool selector", func(o *Options) { o.Scheduling.NodeSelector = map[string]string{poolKey: "other"} }, "legion.dev/pool"},
		{"a missing reservation", func(o *Options) { o.Resources.Issue = corev1.ResourceRequirements{} }, "the issue pod reserves no cpu"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := proberOptions()
			tc.edit(&opts)
			if _, err := configureProber(opts); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("configureProber = %v, want a refusal containing %q", err, tc.want)
			}
		})
	}
}

func TestAProberBuildsTheProbeSandboxTheDaemonBuilds(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	full, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	opts := goldenOptions()
	opts.Tokens, opts.GitHubBundles, opts.Store, opts.StreamURL = nil, nil, nil, ""
	prober, err := newProber(ctx, sameClients(kubeClients{dyn: newDynamic(t), kube: kubefake.NewSimpleClientset()}), opts, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	another, err := newProber(ctx, sameClients(kubeClients{dyn: newDynamic(t), kube: kubefake.NewSimpleClientset()}), opts, clock.Real())
	if err != nil {
		t.Fatal(err)
	}
	if full.probeRun != "" || !probeRunPattern.MatchString(prober.r.probeRun) || another.r.probeRun == prober.r.probeRun {
		t.Fatalf("probe runs: the daemon's %q, two Probers' %q and %q; want none for the daemon and eight hex of its own for each Prober",
			full.probeRun, prober.r.probeRun, another.r.probeRun)
	}
	daemonName := probeName(full.project, testDigestHex, full.probeRun)
	proberName := probeName(prober.r.project, testDigestHex, prober.r.probeRun)
	if proberName != daemonName+"-"+prober.r.probeRun || len(proberName) > maxNameLength {
		t.Fatalf("the Prober's probe Sandbox is %q, want the daemon's %q and its run, within %d characters", proberName, daemonName, maxNameLength)
	}
	shutdown := time.Date(2026, 10, 12, 21, 0, 0, 0, time.UTC)
	want, err := encodeProbe(full.probeManifest(daemonName, probeOptions(t), shutdown))
	if err != nil {
		t.Fatal(err)
	}
	got, err := encodeProbe(prober.r.probeManifest(proberName, probeOptions(t), shutdown))
	if err != nil {
		t.Fatal(err)
	}
	if got.GetName() != proberName || got.GetLabels()[labelProbe] == "" {
		t.Fatalf("the Prober's manifest is named %q with labels %v, want %q carrying %s", got.GetName(), got.GetLabels(), proberName, labelProbe)
	}
	unstructured.RemoveNestedField(want.Object, "metadata", "name")
	unstructured.RemoveNestedField(got.Object, "metadata", "name")
	if !reflect.DeepEqual(got.Object, want.Object) {
		t.Fatalf("the prober's probe Sandbox differs from the daemon's beyond its name:\n got %v\nwant %v", got.Object, want.Object)
	}
}

func TestAProberProbesTheImage(t *testing.T) {
	t.Parallel()
	g := newProbeRig(t, nil, asProber()).succeeds(okLine(3))
	if err := g.probe(probeOptions(t)); err != nil {
		t.Fatalf("ProbeImage = %v, want a pass", err)
	}
	if creates := g.creates.Load(); creates != 1 {
		t.Errorf("the prober created %d probe Sandboxes, want 1", creates)
	}
	name := probeName(testProject, testDigestHex, g.p.r.probeRun)
	if verbs := sandboxWrites(g.rig, name); !slices.Equal(verbs, []string{"create", "delete"}) {
		t.Errorf("the prober's writes to its Sandbox %s = %v, want its create and its delete", name, verbs)
	}
	g.eventually("the probe Sandbox to be deleted", func() bool { return g.sandbox(name) == nil })
}

func TestAProberRefusesAnImageTheDaemonsProbeRefuses(t *testing.T) {
	t.Parallel()
	g := newProbeRig(t, nil, asProber()).fails("legion probe-image: pi-legion speaks daemon API contract 2; this daemon requires 3")
	err := g.probe(probeOptions(t))
	wantContains(t, err, "pod "+probeName(testProject, testDigestHex, g.p.r.probeRun)+" Failed", "speaks daemon API contract 2")
}

func TestAProberAndABootingDaemonEachKeepTheirOwnProbeSandbox(t *testing.T) {
	t.Parallel()
	for _, daemonFirst := range []bool{true, false} {
		name := map[bool]string{true: "the daemon's probe in flight", false: "the prober's probe in flight"}[daemonFirst]
		t.Run(name, func(t *testing.T) {
			g := newProbeRig(t, nil).succeeds(okLine(3))
			var prober *Prober
			g.startWatched(func() (err error) { prober, err = newProber(g.ctx, g.clients, g.opts, clock.Real()); return err })
			proberName := probeName(testProject, testDigestHex, prober.r.probeRun)
			daemon := func() error { _, err := g.r.ProbeImage(g.ctx, probeOptions(t)); return err }
			probe := func() error { _, err := prober.ProbeImage(g.ctx, probeOptions(t)); return err }
			inFlight, inFlightName, beside := daemon, probeSandboxName, probe
			if !daemonFirst {
				inFlight, inFlightName, beside = probe, proberName, daemon
			}
			g.with(func() { g.held = func(name string) bool { return name == inFlightName } })
			done := make(chan error, 1)
			go func() { done <- inFlight() }()
			g.eventually("the probe held in flight to have its pod", func() bool { return g.pod(inFlightName) != nil })
			held := g.sandbox(inFlightName)

			if err := beside(); err != nil {
				t.Fatalf("the probe beside the one in flight = %v, want a pass", err)
			}
			if s := g.sandbox(inFlightName); s == nil || s.UID != held.UID {
				t.Fatalf("the Sandbox %s in flight is gone or replaced after the other probe ran", inFlightName)
			}
			g.with(func() { g.held = nil })
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("the probe held in flight = %v, want a pass", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("the probe held in flight never finished")
			}

			for _, sandbox := range []string{probeSandboxName, proberName} {
				if verbs := sandboxWrites(g.rig, sandbox); !slices.Equal(verbs, []string{"create", "delete"}) {
					t.Errorf("the writes to the Sandbox %s = %v, want its own probe's create and delete alone", sandbox, verbs)
				}
			}
			for _, w := range g.writes() {
				if w.verb == "create" && w.name == proberName {
					if labels := w.object.(*unstructured.Unstructured).GetLabels(); labels[labelProbe] == "" || labels[labelProject] != testProject {
						t.Errorf("the prober's Sandbox was created with labels %v, want the probe label and project %s", labels, testProject)
					}
				}
			}
		})
	}
}

func TestAProberRunsNoRefresherPastARefreshTick(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		g := newBubbleProbeRig(t)
		g.succeeds(okLine(3))
		g.autoStart.Store(true)
		g.spawn(rootSpec(t))
		g.autoStart.Store(false)
		tick := 5 * time.Millisecond
		opts := g.opts
		opts.GitHubRefreshInterval = tick
		g.clearActions()
		proberClock := clocktest.New(rigNow)
		var prober *Prober
		g.startWatchedInBubble(func() (err error) { prober, err = newProber(g.ctx, g.clients, opts, proberClock); return err })
		if armed := proberClock.Armed(); len(armed) != 0 {
			t.Fatalf("the Prober armed %v on its clock, want nothing: it starts no refresher", armed)
		}
		if reads := secretReads(g.rig); reads != 0 {
			t.Fatalf("the Prober read %d Secrets, want none: it starts no refresher", reads)
		}
		if prober.r.gitHubRefresh != tick {
			t.Fatalf("the Prober's refresh interval is %s, want the %s its Options set", prober.r.gitHubRefresh, tick)
		}
		proberName := probeName(testProject, testDigestHex, prober.r.probeRun)
		g.with(func() { g.held = func(name string) bool { return name == proberName } })
		done := make(chan error, 1)
		go func() { _, err := prober.ProbeImage(g.ctx, probeOptions(t)); done <- err }()
		g.eventuallyInBubble("the prober's probe to have its pod", func() bool { return g.pod(proberName) != nil })
		proberClock.Advance(40 * tick)
		synctest.Sleep(40 * tick)

		if reads := secretReads(g.rig); reads != 0 {
			t.Fatalf("the Prober read %d Secrets while its probe was held past 40 refresh ticks; it starts no refresher", reads)
		}
		g.with(func() { g.held = nil })
		if err := testwait.ReceiveWithin(t, bubbleWait, "the Prober's probe", "ProbeImage does not return once its pod is let go", done); err != nil {
			t.Fatalf("ProbeImage = %v, want a pass", err)
		}
		control, err := configure(opts)
		if err != nil {
			t.Fatal(err)
		}
		if control.gitHubRefresh != tick {
			t.Fatalf("the control's refresh interval is %s, want the %s its Options set", control.gitHubRefresh, tick)
		}
		controlClock := clocktest.New(rigNow)
		control.clock = controlClock
		g.startWatchedInBubble(func() error { return control.start(g.ctx, g.clients) })
		if armed := controlClock.Armed(); !slices.EqualFunc(armed, []time.Time{rigNow.Add(tick)}, time.Time.Equal) {
			t.Fatalf("the control armed %v on its clock, want its refresher's tick at %s", armed, rigNow.Add(tick))
		}
		controlClock.Advance(tick)
		g.eventuallyInBubble("the control's refresher to read the issue pod's role Secrets", func() bool { return secretReads(g.rig) > 0 })
	})
}

type bubbleProbeRig struct{ *probeRig }

const bubbleWait = time.Minute

func newBubbleProbeRig(t *testing.T) bubbleProbeRig {
	t.Helper()
	g := &rig{t: t, conns: fake.NewConns(), dyn: newDynamic(t), kube: kubefake.NewSimpleClientset(), agentPrograms: []string{shimwire.AgentProgramOhMyPi}}
	start := rigNow
	g.now.Store(&start)
	g.dyn.PrependReactor("patch", "sandboxes", applySandboxPatches(generationTracker{g.dyn.Tracker()}))
	for _, client := range []*k8stesting.Fake{&g.dyn.Fake, &g.kube.Fake} {
		client.PrependReactor("*", "*", g.record)
	}
	opts := testOptions()
	opts.Now = func() time.Time { return *g.now.Load() }
	withTestBootTimeout()(g, &opts)
	g.ctx, g.stop = context.WithCancel(context.Background())
	t.Cleanup(g.stop)
	g.store, _ = opts.Store.(*fakeStore)
	if opts.AgentRuns == nil {
		opts.AgentRuns = servedAgentRuns{}
	}
	if opts.MarkClient == nil {
		opts.MarkClient = g.rigMarkClient()
	}
	g.opts = opts
	g.clients = runtimeClients{informers: kubeClients{dyn: g.dyn, kube: g.kube}, requests: kubeClients{dyn: g.dyn, kube: g.kube}}
	g.countWatches(&g.dyn.Fake, &g.kube.Fake)
	p := &probeRig{rig: g, finishedUID: map[types.UID]bool{}}
	b := bubbleProbeRig{p}
	b.startWatchedInBubble(func() error {
		r, err := configure(opts)
		if err != nil {
			return err
		}
		r.gatewayClassBoot.Store(testGatewayClassBoot)
		g.r = r
		return r.start(g.ctx, g.clients)
	})
	go g.control(g.trackerChanges())

	p.kube.PrependReactor("get", "pods", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		if action.GetSubresource() != "log" {
			return false, nil, nil
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.logErr != nil {
			return true, nil, p.logErr
		}
		return true, &k8sruntime.Unknown{Raw: []byte(p.log)}, nil
	})
	p.dyn.PrependReactor("create", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		p.creates.Add(1)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.createErr != nil {
			return true, nil, p.createErr
		}
		return false, nil, nil
	})
	go p.containerAndCollector()
	return b
}

func (g bubbleProbeRig) eventuallyInBubble(what string, ok func() bool) {
	g.t.Helper()
	testwait.WithinPolling(g.t, bubbleWait, testwait.Poll, what, ok)
}

func (g bubbleProbeRig) startWatchedInBubble(start func() error) {
	g.t.Helper()
	before := g.openedWatches()
	if err := start(); err != nil {
		g.t.Fatal(err)
	}
	g.eventuallyInBubble("the runtime's informers to open their watches", func() bool {
		now := g.openedWatches()
		return !slices.ContainsFunc(informerResources, func(resource string) bool { return now[resource] <= before[resource] })
	})
}

func sandboxWrites(g *rig, name string) []string {
	var verbs []string
	for _, w := range g.writes() {
		if w.resource == "sandboxes" && w.name == name {
			verbs = append(verbs, w.verb)
		}
	}
	return verbs
}

func secretReads(g *rig) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	reads := 0
	for _, a := range g.actions {
		if a.verb == "get" && a.resource == "secrets" {
			reads++
		}
	}
	return reads
}
