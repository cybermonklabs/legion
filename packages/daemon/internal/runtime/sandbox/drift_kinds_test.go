package sandbox

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestSessionEvidenceDoesNotMakeExchangeDriftBreakKeptPods(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(enrolledWith(keptBrokerURL)))
	loc := g.spawn(claudeWorkerSpec(t))
	captureRuntime := restartedOver(t, g, loc, func(o *Options) {
		exchangeKeyed()(g, o)
		o.CaptureSessionEvidence = true
	})
	got := driftReasonsOf(t, g, captureRuntime, loc)
	if !slices.Contains(got.Kinds(), runtime.DriftExchangeIdentityServed) || got.Breaks() {
		t.Fatalf("capture changed a kept Claude Code pod's exchange drift into breaking drift: %v", got)
	}
}

var shippedContracts = Contracts{Daemon: api.DaemonAPIVersion(), Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor}

var testContracts = Contracts{Daemon: 1000, Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor,
	GitHubNarrowed: api.DaemonAPINarrowedGitHub(), GitHubInstallationWide: api.DaemonAPIInstallationWideGitHub()}

type facetCase struct {
	before, now func(*Options)
	edit        func(*testing.T, *rig, *Runtime, runtime.Locator)
	roles       []claim.Role
	kind        runtime.DriftKind
}

func facetCases() map[string]facetCase {
	const overlay = "/etc/legion-operator-extra/fallback.yml"
	enrolled := func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	}
	return map[string]facetCase{
		"another image":            {now: func(o *Options) { o.Image = nextImage }, kind: runtime.DriftImage},
		"another reservation":      {now: movedReservation, kind: runtime.DriftResources},
		"an operator volume added": {now: withOperatorVolume, kind: runtime.DriftVolumes},
		"an operator mount added":  {before: withOperatorVolume, now: withOperatorMount, kind: runtime.DriftMounts},
		"another disk size":        {now: func(o *Options) { o.IssueVolume = resource.MustParse("40Gi") }, kind: runtime.DriftDisk},
		"another sandbox":          {now: sandboxBlock(SandboxMicroVM), kind: runtime.DriftSandbox},
		"a shape it cannot read": {edit: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
			holdPodShape(t, g, r, loc.Sandbox.Name, "{not a shape")
		}, kind: runtime.DriftUnreadableShape},
		"another leak check digest": {now: func(o *Options) {
			o.LeakCheckSetting = leakguard.Setting{Repository: testLeakCheck.Repository, ManifestSHA256: strings.Repeat("7c", 32)}
		}, kind: runtime.DriftLeakCheck},
		"another account": {now: func(o *Options) { o.Pod.ServiceAccount = otherAccount }, kind: runtime.DriftAccount},
		"a role's overlays": {before: func(o *Options) {
			withOperatorMount(o)
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {overlay}}
		}, edit: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
			name := loc.Sandbox.Name
			g.update(g.pod(name), func(pod *corev1.Pod) {
				for i := range pod.Spec.Containers {
					pod.Spec.Containers[i].VolumeMounts = slices.DeleteFunc(pod.Spec.Containers[i].VolumeMounts,
						func(m corev1.VolumeMount) bool { return m.Name == operatorMount.Name })
				}
			})
			g.eventually("the pod store to see "+name+" without the overlay's mount", func() bool {
				pod := r.storedPod(name)
				return pod != nil && !slices.ContainsFunc(pod.Spec.Containers, func(c corev1.Container) bool {
					return slices.ContainsFunc(c.VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == operatorMount.Name })
				})
			})
		}, kind: runtime.DriftRoleOverlays},
		"the broker's enrollment": {now: enrolled, kind: runtime.DriftEnrollment},
		"the exchange identity": {before: enrolled, now: func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour,
				ExchangeAudience: testExchangeAudience}
		}, kind: runtime.DriftExchangeIdentityServed},
		"the exchange identity a launch is refused for": {before: enrolled, now: func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour,
				ExchangeAudience: testExchangeAudience}
			o.DispatchURL, o.Dispatch.Broker = "https://dispatch.internal", true
		}, kind: runtime.DriftExchangeIdentity},
		"the exchange identity a launch is refused for with no Envoy bearer": {before: enrolled, now: func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour,
				ExchangeAudience: testExchangeAudience}
			o.ListenerBroker = true
		}, kind: runtime.DriftExchangeIdentity},
		"the session store": {now: func(o *Options) { o.SessionStore = cloudSQLStore }, kind: runtime.DriftSessionStore},
		"an owner it lacks": {now: servingAddedOwner, kind: runtime.DriftGhOwner},
		"a repository directory": {edit: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
			projectARepositoryDirectory(t, g, r, loc.Sandbox.Name)
		}, kind: runtime.DriftGhRepositoryDir},
		"a gh projection with no pairs file": {edit: func(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) {
			projectGhItems(t, g, r, loc.Sandbox.Name, ownerRoutedItems(staticDirs...))
		}, kind: runtime.DriftGhNoPairs},
		// A pod built before the deployment put the tester's GitHub behind the broker's proxy: its
		// tester keeps the App tokens its gh volume projects, refreshed in place, so the drift
		// drains.
		"a role now behind the proxy": {before: enrolled, now: func(o *Options) {
			o.AgentSecrets, o.GitHubRoute = proxiedSecrets(), routeOver(servingSmoke)
		}, kind: runtime.DriftGhProxy},
		"a contract below the floor": {now: func(o *Options) {
			o.Contracts = Contracts{Daemon: testContracts.Daemon + 20, Floor: testContracts.Daemon + 10, FirstFloor: api.DaemonAPIFirstFloor}
		}, kind: runtime.DriftFloor},
		"an agent the plan named since": {roles: []claim.Role{claim.RoleTester, "coder"}, kind: runtime.DriftRoles},
	}
}

func (tc facetCase) staged(t *testing.T, options ...rigOption) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	before, now := tc.before, tc.now
	if before == nil {
		before = func(*Options) {}
	}
	if now == nil {
		now = before
	}
	g := newRig(t, nil, append([]rigOption{withOptions(before)}, options...)...)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, now)
	if tc.edit != nil {
		tc.edit(t, g, r2, loc)
	}
	return g, r2, loc
}

func (tc facetCase) drift(t *testing.T, g *rig, r2 *Runtime, loc runtime.Locator) runtime.DriftReasons {
	t.Helper()
	drifted := driftReasonsOf(t, g, r2, loc)
	if tc.roles == nil {
		return drifted
	}
	byIssue, err := r2.IssuePodDrift(g.ctx, testTree, loc.Sandbox.PodUID, tc.roles)
	if err != nil {
		t.Fatalf("IssuePodDrift(%v): %v", tc.roles, err)
	}
	return byIssue
}

func TestPodDriftGivesEachKind(t *testing.T) {
	t.Parallel()
	for name, tc := range facetCases() {
		t.Run(name, func(t *testing.T) {
			g, r2, loc := tc.staged(t)
			drifted := tc.drift(t, g, r2, loc)
			if got := drifted.Kinds(); !slices.Equal(got, []runtime.DriftKind{tc.kind}) {
				t.Fatalf("PodDrift = %+v, want reasons of the one kind %q", drifted, tc.kind)
			}
			for _, reason := range drifted {
				if reason.Text == "" {
					t.Errorf("PodDrift gave a reason of kind %q with no phrase", reason.Kind)
				}
			}
		})
	}
}

func TestAPodReadForARoleItLacksAloneDriftsOnThePodsOwnFacets(t *testing.T) {
	t.Parallel()
	cases := facetCases()
	for _, row := range []struct {
		name string
		tc   facetCase
		want []runtime.DriftKind
	}{
		{name: "the session store", tc: cases["the session store"], want: []runtime.DriftKind{runtime.DriftRoles, runtime.DriftSessionStore}},
		{name: "the exchange identity a launch is refused for", tc: cases["the exchange identity a launch is refused for"],
			want: []runtime.DriftKind{runtime.DriftRoles, runtime.DriftExchangeIdentityServed}},
		{name: "the broker token's expiry", tc: facetCase{before: brokered, now: func(o *Options) {
			brokered(o)
			o.AgentSecrets.TokenExpiry = 30 * time.Minute
		}}, want: []runtime.DriftKind{runtime.DriftRoles, runtime.DriftEnrollment}},
	} {
		t.Run(row.name, func(t *testing.T) {
			tc := row.tc
			tc.roles = []claim.Role{"coder"}
			g, r2, loc := tc.staged(t)
			if drifted := tc.drift(t, g, r2, loc); !slices.Equal(drifted.Kinds(), row.want) {
				t.Errorf("IssuePodDrift of a pod built without coder, read for %v = %+v, want reasons of the kinds %q", tc.roles, drifted, row.want)
			}
		})
	}
}

func ageBy(t *testing.T, g *rig, r *Runtime, name string, age time.Duration) {
	t.Helper()
	created := g.now.Load().Add(-age)
	g.update(g.pod(name), func(pod *corev1.Pod) { pod.CreationTimestamp = metav1.NewTime(created) })
	g.eventually("the pod store to see "+name+" created "+age.String()+" ago", func() bool {
		pod := r.storedPod(name)
		return pod != nil && pod.CreationTimestamp.Time.Equal(created)
	})
}

func TestAStartKeepsAnIssuePodWithDrainingDrift(t *testing.T) {
	t.Parallel()
	for name, tc := range facetCases() {
		if !tc.kind.Drains() {
			continue
		}
		t.Run(name, func(t *testing.T) {
			g, r2, loc := tc.staged(t)
			ageBy(t, g, r2, loc.Sandbox.Name, 30*24*time.Hour)
			if kinds := tc.drift(t, g, r2, loc).Kinds(); !slices.Contains(kinds, tc.kind) {
				t.Fatalf("PodDrift names kinds %v, want %q among them, or this case proves nothing", kinds, tc.kind)
			}
			spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
			started := g.spawn(spec)
			if started.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the %s started in pod %s, want the tester's pod %s kept", spec.Role, started.Sandbox.PodUID, loc.Sandbox.PodUID)
			}
			if state, connected := r2.launchers.state(workerToken, loc.Sandbox.PodUID); !connected || state.Child == nil ||
				state.Child.Generation != loc.Sandbox.Generation {
				t.Errorf("the tester's launcher reports %+v (connected %t), want its generation %d still running", state, connected, loc.Sandbox.Generation)
			}
			observed := readopt(t, g.ctx, r2, loc, started)
			i := slices.IndexFunc(observed, func(o runtime.Observation) bool { return o.Locator.Claim == workerToken })
			if i < 0 || observed[i].Kind != runtime.Alive || observed[i].Locator != loc {
				t.Errorf("the tester reads %+v, want it alive at its locator %+v", observed, loc)
			}
		})
	}
}

func TestSessionEvidenceDrainsOldPodsButWaitsForAKeptPodWithoutExchangeIdentity(t *testing.T) {
	t.Parallel()
	tc := facetCases()["the exchange identity"]
	served := tc.now
	tc.now = func(o *Options) {
		served(o)
		o.CaptureSessionEvidence = true
	}
	g, r2, loc := tc.staged(t)
	ageBy(t, g, r2, loc.Sandbox.Name, 30*24*time.Hour)
	if drifted := tc.drift(t, g, r2, loc); !slices.Equal(drifted.Kinds(), []runtime.DriftKind{tc.kind}) || drifted.Breaks() {
		t.Fatalf("PodDrift = %+v, want reasons of the one draining kind %q", drifted, tc.kind)
	}
	spec := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	g.launcher(spec.Claim)
	_, err := r2.Spawn(g.ctx, spec)
	var wait *runtime.AwaitingPodRound
	if !errors.As(err, &wait) || wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
		!strings.Contains(err.Error(), "capture_session_evidence") {
		t.Fatalf("the %s's start = %v, want an evidence wait naming the tester's kept pod %s", spec.Role, err, loc.Sandbox.PodUID)
	}
	if state, connected := r2.launchers.state(workerToken, loc.Sandbox.PodUID); !connected || state.Child == nil ||
		state.Child.Generation != loc.Sandbox.Generation {
		t.Errorf("the tester's launcher reports %+v (connected %t), want its generation %d still running", state, connected, loc.Sandbox.Generation)
	}
	observed := readopt(t, g.ctx, r2, loc)
	i := slices.IndexFunc(observed, func(o runtime.Observation) bool { return o.Locator.Claim == workerToken })
	if i < 0 || observed[i].Kind != runtime.Alive || observed[i].Locator != loc {
		t.Errorf("the tester reads %+v, want it alive at its locator %+v", observed, loc)
	}
}

func TestTheNextPodAfterAReleaseTakesTheConfiguredShape(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		block func(*Options)
		key   podShapeKey
	}{
		"an ephemeral disk":       {func(*Options) {}, issueInGVisor},
		"a microVM's kept volume": {keptVolumes(SandboxMicroVM), issueInMicroVM},
	} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(tc.block))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			r2 := restartedOver(t, g, loc, func(o *Options) {
				tc.block(o)
				o.Image = nextImage
				withOperatorVolume(o)
			})
			if kinds := driftReasonsOf(t, g, r2, loc).Kinds(); !slices.Contains(kinds, runtime.DriftImage) || !slices.Contains(kinds, runtime.DriftVolumes) {
				t.Fatalf("PodDrift names kinds %v, want the image and the volumes, or this case proves nothing", kinds)
			}
			if released, err := r2.ReleaseIssue(g.ctx, testTree, testTree, authorized, nil); err != nil || !released {
				t.Fatalf("ReleaseIssue = %t, %v; want the pod released", released, err)
			}
			next := g.relaunchOnNewPod(loc, &spec)
			if shape, want := g.sandbox(next.Sandbox.Name).Spec.PodTemplate.Metadata.Annotations[podShapeAnnotation], r2.podShapes[tc.key]; shape != want {
				t.Errorf("the next pod records the shape\n%s\nwant the configured one\n%s", shape, want)
			}
			pod := g.pod(next.Sandbox.Name)
			if pod == nil || string(pod.UID) != next.Sandbox.PodUID {
				t.Fatalf("the next pod %s is not in the tracker", next.Sandbox.PodUID)
			}
			if other, drifted := imageOtherThan(&pod.Spec, nextImage); drifted {
				t.Errorf("a container of the next pod runs %s, want the configured %s", other, nextImage)
			}
			if !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == operatorVolume.Name }) {
				t.Errorf("the next pod carries no %s, the configured operator volume", operatorVolume.Name)
			}
		})
	}
}

func TestAnInstallingLaunchKeepsAPodOnAnOlderImage(t *testing.T) {
	t.Parallel()
	plugins := &runtime.PluginInstall{PiLegion: "9.7.0", PiEnvoy: "9.6.1", Contract: 24}
	g := newRig(t, nil)
	spec := workerSpec(t)
	loc := g.spawn(spec)
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Image = nextImage })
	if kinds := driftReasonsOf(t, g, r2, loc).Kinds(); !slices.Equal(kinds, []runtime.DriftKind{runtime.DriftImage}) {
		t.Fatalf("PodDrift names kinds %v, want the image alone, or this case proves nothing", kinds)
	}
	spec.Generation, spec.BootToken, spec.ResumeSessionFile, spec.Plugins = 2, "boot-tester-g2", resumeSession, plugins
	next, err := r2.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume the tester with the plugin pair: %v", err)
	}
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the installing launch replaced the pod %s with %s, want it kept", loc.Sandbox.PodUID, next.Sandbox.PodUID)
	}
	start := startSent(t, g, spec.Generation)
	argv := strings.Join(start.Argv, " ")
	for _, want := range []string{"/bin/sh", "@sjawhar/pi-legion@" + plugins.PiLegion, "@sjawhar/pi-envoy@" + plugins.PiEnvoy} {
		if !strings.Contains(argv, want) {
			t.Errorf("the installing launch's argv %q does not carry %q", argv, want)
		}
	}
}

func TestPodDriftOfAnOldPodWithNoOtherDriftIsEmpty(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(*Options) {})
	ageBy(t, g, r2, loc.Sandbox.Name, 30*24*time.Hour)
	if drifted := driftReasonsOf(t, g, r2, loc); len(drifted) > 0 {
		t.Errorf("PodDrift of a pod 30 days old with nothing else moved = %+v, want nothing", drifted)
	}
}

func holdContract(t *testing.T, g *rig, r *Runtime, name, contract string) {
	t.Helper()
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", name)
	}
	annotations := map[string]string{}
	for key, value := range s.Spec.PodTemplate.Metadata.Annotations {
		if key != contractAnnotation {
			annotations[key] = value
		}
	}
	if contract != "" {
		annotations[contractAnnotation] = contract
	}
	s.Spec.PodTemplate.Metadata.Annotations = annotations
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to see "+name+" recording the contract "+contract, func() bool {
		stored, err := r.storedSandbox(name)
		if err != nil || stored == nil {
			return false
		}
		held, recorded := stored.Spec.PodTemplate.Metadata.Annotations[contractAnnotation]
		return held == contract && recorded == (contract != "")
	})
}

func floorReasons(drifted runtime.DriftReasons) runtime.DriftReasons {
	return slices.DeleteFunc(slices.Clone(drifted), func(r runtime.DriftReason) bool { return r.Kind != runtime.DriftFloor })
}

func recordedAt(t *testing.T, contract string, contracts Contracts) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Contracts = contracts })
	holdContract(t, g, r2, loc.Sandbox.Name, contract)
	return g, r2, loc
}

func TestANewPodRecordsItsMakersContract(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Contracts = Contracts{Daemon: api.DaemonAPIVersion() + 3, Floor: api.DaemonAPIFloor(), FirstFloor: api.DaemonAPIFirstFloor}
	}))
	loc := g.spawn(workerSpec(t))
	held, recorded := g.sandbox(loc.Sandbox.Name).Spec.PodTemplate.Metadata.Annotations[contractAnnotation]
	if want := strconv.Itoa(api.DaemonAPIVersion() + 3); !recorded || held != want {
		t.Errorf("the new pod's Sandbox records its maker's contract %q (recorded %t), want %q", held, recorded, want)
	}
}

func TestTheFloorKindMarksAPodBelowTheFloor(t *testing.T) {
	t.Parallel()
	const floor = 230
	g, r2, loc := recordedAt(t, "225", Contracts{Daemon: 240, Floor: floor, FirstFloor: 219})
	got := floorReasons(driftReasonsOf(t, g, r2, loc))
	if len(got) != 1 || !strings.Contains(got[0].Text, "floor "+strconv.Itoa(floor)) {
		t.Errorf("the floor's reasons of a pod recorded at 225 under the floor %d = %+v, want one naming the floor", floor, got)
	}
}

func TestAPodAboveTheDaemonHasNoFloorKind(t *testing.T) {
	t.Parallel()
	g, r2, loc := recordedAt(t, "250", Contracts{Daemon: 240, Floor: 230, FirstFloor: 219})
	if got := floorReasons(driftReasonsOf(t, g, r2, loc)); len(got) > 0 {
		t.Errorf("a pod recorded at 250 under a daemon at 240 gives %+v, want no floor kind", got)
	}
}

func TestAnOldRecordReadsAsNoRecord(t *testing.T) {
	t.Parallel()
	g, r2, loc := recordedAt(t, "", Contracts{Daemon: api.DaemonAPIVersion(), Floor: api.DaemonAPIFirstFloor, FirstFloor: api.DaemonAPIFirstFloor})
	for _, reason := range driftReasonsOf(t, g, r2, loc) {
		if reason.Kind == runtime.DriftFloor || reason.Kind == runtime.DriftUnreadableShape {
			t.Errorf("a pod whose record carries no contract gives %+v, want neither the floor's kind nor the unreadable shape's", reason)
		}
	}
}

func TestAPodWithNoRecordCountsAsMadeAtTheFirstFloor(t *testing.T) {
	t.Parallel()
	g, r2, loc := recordedAt(t, "", Contracts{Daemon: 240, Floor: 219, FirstFloor: 219})
	if got := floorReasons(driftReasonsOf(t, g, r2, loc)); len(got) > 0 {
		t.Errorf("a pod with no record under the floor at the first floor gives %+v, want no floor kind", got)
	}
	g, r3, loc := recordedAt(t, "", Contracts{Daemon: 240, Floor: 220, FirstFloor: 219})
	if got := floorReasons(driftReasonsOf(t, g, r3, loc)); len(got) != 1 {
		t.Errorf("a pod with no record under a floor above the first floor gives %+v, want the floor kind", got)
	}
}

func TestAPodRecordedBelowTheShippedFloorGivesTheFloorKind(t *testing.T) {
	t.Parallel()
	floor := api.DaemonAPIFloor()
	rows := map[string]bool{"": true, strconv.Itoa(floor - 1): true, strconv.Itoa(floor): false, strconv.Itoa(api.DaemonAPIVersion()): false}
	if first := api.DaemonAPIFirstFloor; first < floor {
		rows[strconv.Itoa(first)] = true
	}
	for contract, below := range rows {
		g, r2, loc := recordedAt(t, contract, shippedContracts)
		if got := floorReasons(driftReasonsOf(t, g, r2, loc)); (len(got) == 1) != below {
			t.Errorf("a pod recorded at %q under the shipped contracts (floor %d) gives %+v, want the floor kind: %v", contract, floor, got, below)
		}
	}
}

func TestAPodAtTheFloorHasNoFloorKind(t *testing.T) {
	t.Parallel()
	g, r2, loc := recordedAt(t, "230", Contracts{Daemon: 240, Floor: 230, FirstFloor: 219})
	if got := floorReasons(driftReasonsOf(t, g, r2, loc)); len(got) > 0 {
		t.Errorf("a pod recorded at the floor 230 gives %+v, want no floor kind", got)
	}
}
