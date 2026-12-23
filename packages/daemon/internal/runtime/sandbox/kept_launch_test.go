package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A role is started in the pod it will actually run in, not in the pod the configuration now
// describes. A launch into a live drifted pod keeps that pod, since the update round, not the
// launch, is what ends the roles already working in it (INFRA-484), so the start command is built
// from what that pod was built with (keptPod): no agent-secrets flag the pod carries no volumes
// for, no PI_CONFIG_FILES entry the pod does not hold, no session URL file the pod neither
// projects nor writes.
//
// The tester's own TestARoleStartedInAKeptDriftedPodIsStartedAsItsPodWasBuilt holds the kept pod
// that carries neither of the first two facets. These four hold the rest of the rule: a launch
// that replaces the pod still builds the start from the configuration as it now reads, since the
// pod it makes carries it; a kept pod that does carry both is started with both; a stored template
// this daemon cannot read makes the launch replace the pod rather than guess what it carries.
// The session-store transition below waits for the existing pod's update round.

// keptRolesVolume is the operator's volume of per-role settings overlays and keptRolesMount the
// mount every pod built with it holds, keptOverlayFile the tester's own file under that mount: the
// three a deployment adds when it starts giving one role settings of its own, which no running pod
// can be changed to carry.
var (
	keptRolesVolume = corev1.Volume{Name: "operator-roles", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-roles"},
	}}}
	keptRolesMount = corev1.VolumeMount{Name: keptRolesVolume.Name, MountPath: "/etc/legion-operator-roles", ReadOnly: true}
)

const keptOverlayFile = "/etc/legion-operator-roles/fallback.yml"

// withBrokerAndOverlay enrols the runtime's pods with the secrets broker and gives the tester an
// overlay of its own: the two drift facets a role's own start command names, through the shim's
// agent-secrets flags (launcherCommand) and PI_CONFIG_FILES (roleOperatorEnv).
func withBrokerAndOverlay(o *Options) {
	o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
	o.Pod.Volumes = append(o.Pod.Volumes, keptRolesVolume)
	o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, keptRolesMount)
	o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {keptOverlayFile}}
}

// restartedOver is a daemon restarted over g's running tester, its configuration changed by move,
// with that tester's launcher connected to it and reporting its child, as a real launcher does once
// it has redialled the restarted daemon.
func restartedOver(t *testing.T, g *rig, loc runtime.Locator, move func(*Options)) *Runtime {
	t.Helper()
	r2 := secondRuntime(t, g, move)()
	g.connectRunning(workerToken, loc.Sandbox.Generation)
	g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.state(workerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	return r2
}

// resumeTester is the launch under test: the tester's claim resumed at generation 2, on the session
// its running generation recorded, which is how the supervisor starts a role again in a pod of its
// own issue.
func resumeTester(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) runtime.Locator {
	t.Helper()
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	next, err := r.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	return next
}

// startSent is the start command the launch under test sent the tester's launcher: an earlier
// generation's as the last one received means that launch started nothing, and nothing it names can
// be read.
func startSent(t *testing.T, g *rig, generation uint64) shimwire.LauncherStart {
	t.Helper()
	start := lastStart(t, g, workerToken)
	if start.Generation != generation {
		t.Fatalf("the tester's launcher last received generation %d's start command, want generation %d's", start.Generation, generation)
	}
	return start
}

// agentSecretsFlags is whether start names the shim's three agent-secrets flags, in the order
// launcherCommand appends them: the key directory and token file it stats before it starts anything
// (shim.ReadAgentSecretsFlags), and the client binary it enrols with.
func agentSecretsFlags(start shimwire.LauncherStart, r *Runtime) bool {
	want := []string{
		"--agent-secrets-key-dir", AgentSecretsKeyDir,
		"--pod-token-file", AgentSecretsTokenDir + "/" + AgentSecretsTokenFile,
		"--agent-secrets-bin", r.tools.AgentSecrets,
	}
	return strings.Contains(strings.Join(start.Argv, "\x00"), strings.Join(want, "\x00"))
}

// A launch that replaces the pod builds its role's start from the configuration as it now reads:
// the pod it makes carries the broker's enrollment and the operator's overlay mount, so the start
// names the shim's agent-secrets flags and the overlay. The degraded start is the kept pod's alone
// (keptPod) and must never outlive the pod it was built for — a role of the fresh pod that went
// without the broker would stay without it until something else replaced that pod.
func TestALaunchThatReplacesTheDriftedPodStartsItsRoleOnTheConfigurationNow(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	// The worker stream moved as well as the configuration: the pod's launchers dial an address
	// this daemon does not serve and never redial, so no worker in it can be asked to push its work
	// first (movedInPod), and the launch replaces the pod where it stands.
	r2 := restartedOver(t, g, loc, func(o *Options) {
		withBrokerAndOverlay(o)
		moveStream(o)
	})
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose launchers dial a stream this daemon does not serve", loc.Sandbox.PodUID)
	}
	pod := g.pod(loc.Sandbox.Name)
	for _, volume := range []string{agentSecretsTokenVolume, roleVolume(claim.SlotVolumeAgentSecretsKey, claim.RoleTester)} {
		if !slices.ContainsFunc(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == volume }) {
			t.Errorf("the replaced pod carries no %s, which the configuration enrols every pod it builds with", volume)
		}
	}
	if !slices.ContainsFunc(containerNamed(t, pod.Spec, workerContainer).VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == keptRolesVolume.Name }) {
		t.Errorf("the replaced pod does not mount %s, which holds the tester's overlay", keptRolesVolume.Name)
	}
	start := startSent(t, g, 2)
	if !agentSecretsFlags(start, r2) {
		t.Errorf("the start command is %q, want the shim's agent-secrets flags: the pod it runs in carries the broker's enrollment", start.Argv)
	}
	if files := startEnv(start)["PI_CONFIG_FILES"]; !strings.Contains(files, keptOverlayFile) {
		t.Errorf("the start command's PI_CONFIG_FILES is %q, want %s among it: the pod it runs in mounts that overlay", files, keptOverlayFile)
	}
}

// A kept pod that does carry the broker's enrollment and the role's overlay is started with both:
// the start names what the pod holds, which here is everything the configuration names. A pod drifts
// for reasons that touch no start command — its reservation here — and a role of it must not be
// started degraded for one of those.
func TestARoleStartedInAKeptPodThatCarriesBothIsStartedWithBoth(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(withBrokerAndOverlay))
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) {
		withBrokerAndOverlay(o)
		movedReservation(o)
	})
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatalf("the pod has drifted from nothing, so this case proves nothing")
	}
	kept := resumeTester(t, g, r2, loc)
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the drifted pod; this case is about the pod a launch keeps")
	}
	start := startSent(t, g, 2)
	if !agentSecretsFlags(start, r2) {
		t.Errorf("the start command is %q, want the shim's agent-secrets flags: its kept pod carries the broker's enrollment", start.Argv)
	}
	if files := startEnv(start)["PI_CONFIG_FILES"]; !strings.Contains(files, keptOverlayFile) {
		t.Errorf("the start command's PI_CONFIG_FILES is %q, want %s among it: its kept pod mounts that overlay", files, keptOverlayFile)
	}
}

// A launch that cannot tell what the pod carries replaces it where it stands, which is what every
// launch into a drifted pod did before the update round. The daemon reads what a kept pod was built
// with from its Sandbox's stored pod template (keptBy); a template holding no container for the role
// says nothing about the pod, and a start built on a guess is the outage this issue exists to end.
// The same launch over a readable template keeps the pod
// (TestARoleStartedInAKeptDriftedPodIsStartedAsItsPodWasBuilt).
func TestALaunchReplacesTheDriftedPodWhenItsStoredTemplateCannotBeRead(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, withBrokerAndOverlay)
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatalf("the pod has drifted from nothing, so this case proves nothing")
	}
	forgetPodContainers(t, g, r2, loc.Sandbox.Name)
	fresh := resumeTester(t, g, r2, loc)
	if fresh.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("Resume kept the pod %s, whose stored template says nothing of what it was built with", loc.Sandbox.PodUID)
	}
}

// forgetPodContainers leaves the stored Sandbox's pod template with no container at all — a
// template this daemon cannot read what its pod was built with from — and waits for the store the
// runtime reads to hold it. The pod itself is untouched: it is the record of the pod's build that
// is gone, not the pod.
func forgetPodContainers(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", name)
	}
	s.Spec.PodTemplate.Spec.Containers = nil
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the sandbox store to see "+name+" with no container in its pod template", func() bool {
		stored, err := r.storedSandbox(name)
		return err == nil && stored != nil && len(stored.Spec.PodTemplate.Spec.Containers) == 0
	})
}

func TestARoleWaitsForItsRoundWhenTheKeptPodsSessionStoreChanged(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		built   func(*Options)
		now     func(*Options)
		forget  bool
		dsnFile string
	}{
		"a pod created before the store was configured": {forget: true, dsnFile: providersDSNFile},
		"an IAM pod after a rollback to postgres": {
			built: func(o *Options) {
				o.SessionStore = cloudSQLWriterStore
				o.ProviderKeys = nil
				o.ProvidersSecrets = nil
			},
			dsnFile: providersDSNFile,
		},
		"a postgres pod after a move to IAM": {
			now:     func(o *Options) { o.SessionStore = cloudSQLStore },
			dsnFile: generationDir(3) + "/" + ompsessions.DSNFileName,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var options []rigOption
			if tc.built != nil {
				options = append(options, withOptions(tc.built))
			}
			g := newRig(t, nil, options...)
			loc := g.spawn(workerSpec(t))
			r2 := restartedOver(t, g, loc, func(o *Options) {
				if tc.now != nil {
					tc.now(o)
				}
			})
			if tc.forget {
				forgetSessionStore(t, g, r2, loc.Sandbox.Name)
			}
			drifted := driftOf(t, g, r2, loc)
			if !slices.ContainsFunc(drifted, func(reason string) bool { return strings.Contains(reason, "the session store") }) {
				t.Fatalf("the pod has drifted in %v, want its session store among it: this case proves nothing otherwise", drifted)
			}
			g.clearActions()
			spec := workerSpec(t)
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
			_, err := r2.Resume(g.ctx, &loc, spec)
			var wait *runtime.AwaitingPodRound
			if !errors.As(err, &wait) {
				t.Fatalf("Resume = %v, want a wait for the old pod's session-store round", err)
			}
			if wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != loc.Sandbox.PodUID ||
				wait.Pod.Sandbox.Generation != spec.Generation || wait.Pod.Claim != spec.Claim {
				t.Fatalf("wait names %+v, want the kept pod for claim %s at generation %d", wait.Pod, spec.Claim, spec.Generation)
			}
			if next := lastStart(t, g, spec.Claim); next.Generation != loc.Sandbox.Generation {
				t.Fatalf("the drifted pod received a start for generation %d", next.Generation)
			}
			if writes := g.writes(); len(writes) != 0 {
				t.Fatalf("Resume wrote to the drifted pod before the round: %+v", writes)
			}

			if err := r2.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &wait.Pod}, stillDue); err != nil {
				t.Fatalf("the round could not replace the pod named by the wait: %v", err)
			}
			spec.Generation, spec.BootToken = 3, "boot-tester-g3"
			next, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == loc.Sandbox.PodUID {
				t.Fatalf("Resume after replacement = (%+v, %v), want a launch in a new pod", next, err)
			}
			if _, drifted := r2.movedSessionStore(g.pod(next.Sandbox.Name)); drifted {
				t.Fatal("the replacement pod does not have the configured session store")
			}
			env := startEnv(startSent(t, g, 3))
			if got := env[ompsessions.StorageVariable]; got != ompsessions.SQLStorage {
				t.Errorf("replacement start sets %s=%q, want SQL storage", ompsessions.StorageVariable, got)
			}
			if got := env[ompsessions.DSNFileVariable]; got != tc.dsnFile {
				t.Errorf("replacement start sets %s=%q, want %q", ompsessions.DSNFileVariable, got, tc.dsnFile)
			}
		})
	}
}

// forgetSessionStore leaves the stored Sandbox's pod template and the pod itself projecting no
// session URL file at all — the pod of a daemon that ran before the session store was configured,
// which a running pod cannot be changed into carrying one — and waits for the store and the pod
// cache the runtime reads to hold both.
func forgetSessionStore(t *testing.T, g *rig, r *Runtime, name string) {
	t.Helper()
	drop := func(spec *corev1.PodSpec) {
		for i, volume := range spec.Volumes {
			if volume.Name != providersVolume || volume.Secret == nil {
				continue
			}
			spec.Volumes[i].Secret.Items = slices.DeleteFunc(slices.Clone(volume.Secret.Items),
				func(item corev1.KeyToPath) bool { return item.Path == ompsessions.DSNFileName })
		}
	}
	s := g.sandbox(name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", name)
	}
	drop(&s.Spec.PodTemplate.Spec)
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.update(g.pod(name), func(pod *corev1.Pod) { drop(&pod.Spec) })
	forgotten := func(spec corev1.PodSpec) bool {
		kind, _, _ := heldSessionStore(spec)
		return kind == ompsessions.StoreVolume
	}
	g.eventually("the sandbox and pod stores to see "+name+" projecting no session URL file", func() bool {
		stored, err := r.storedSandbox(name)
		if err != nil || stored == nil {
			return false
		}
		pod := r.storedPod(name)
		return pod != nil && forgotten(stored.Spec.PodTemplate.Spec) && forgotten(pod.Spec)
	})
}

// roundAsk is one question a launch asked the daemon's RoundPodEnds: the claim whose launch asked,
// and the pod it asked about.
type roundAsk struct {
	token claim.Token
	pod   string
}

// withRoundPodEnds hands the runtime a RoundPodEnds that answers ends and err, as the daemon's
// reading of the update round over a pod answers, and records each question in asked.
func withRoundPodEnds(ends bool, err error, asked *[]roundAsk) rigOption {
	return withOptions(func(o *Options) {
		o.RoundPodEnds = func(_ context.Context, token claim.Token, podUID string, _ ghrepo.Repository) (bool, error) {
			*asked = append(*asked, roundAsk{token: token, pod: podUID})
			return ends, err
		}
	})
}

// A launch into a live pod a round covers, which it would keep, asks the daemon whether the update
// round over that pod is over (Options.RoundPodEnds, dispatch://INFRA-4109 R7), and asks nothing of
// a pod it builds. A no keeps the pod and starts the role in it, as a runtime handed no hook does,
// which is how every launch into such a pod went before the hook. A yes is the round's own
// replacement, made by the launch: the Sandbox is suspended naming the pod under the round's mark
// as well as the displaced-pod mark, never under the displaced-pod mark alone, which is a launch's
// replacement for a reason of its own and which PodDrift reads as a pod gone rather than as the
// round's replacement in flight; and the role starts in the new pod. An error of the hook fails the
// launch as any of its steps does, and the pod is kept.
func TestARelaunchReplacesACoveredPodWhoseRoundEndsAndKeepsItOtherwise(t *testing.T) {
	t.Parallel()
	resume := func(t *testing.T, g *rig, loc runtime.Locator) (runtime.Locator, error) {
		t.Helper()
		spec := workerSpec(t)
		spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
		return g.r.Resume(g.ctx, &loc, spec)
	}
	t.Run("keep", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			hooked bool
		}{
			{name: "the daemon answers no", hooked: true},
			{name: "the daemon hands no hook"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var asked []roundAsk
				var options []rigOption
				if tc.hooked {
					options = append(options, withRoundPodEnds(false, nil, &asked))
				}
				g := newRig(t, nil, options...)
				loc := g.spawn(workerSpec(t))
				if len(asked) != 0 {
					t.Fatalf("the launch that built the pod asked the daemon %+v, want nothing: it kept no pod", asked)
				}
				g.clearActions()
				kept, err := resume(t, g, loc)
				if err != nil {
					t.Fatalf("Resume: %v", err)
				}
				if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
					t.Fatalf("Resume replaced the pod %s, whose round the daemon says is not over", loc.Sandbox.PodUID)
				}
				if want := []roundAsk{{token: workerToken, pod: loc.Sandbox.PodUID}}; tc.hooked && !slices.Equal(asked, want) {
					t.Errorf("the launch asked the daemon %+v, want %+v", asked, want)
				}
				expectSteps(t, steps(t, g.writes(), loc.Sandbox.Name), "record addresses")
				startSent(t, g, 2)
			})
		}
	})
	t.Run("keep the old pod until the prepared repository cache is ready", func(t *testing.T) {
		var g *rig
		var asked []ghrepo.Repository
		g = newRig(t, nil, withOptions(func(o *Options) {
			o.RoundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
				asked = append(asked, repo)
				return g.r.CheckIssueRepositoryCache(ctx, testTree, repo) == nil, nil
			}
		}))
		// The deployed daemon can list Services but cannot get one by name.
		g.kube.PrependReactor("get", "services", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			return true, nil, errors.New("get services is forbidden")
		})
		spec := workerSpec(t)
		old := g.spawn(spec)
		cache := CacheSandboxName(testProject, spec.Repository)
		cacheStored(g, spec.Repository)
		g.editPod(cache, "the old repository's cache reports ready", readyCacheSince(*g.now.Load()))
		spec.Repository = ghrepo.MustParse("sjawhar/other-repo")
		spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
		g.clearActions()
		kept, err := g.r.Resume(g.ctx, &old, spec)
		if err != nil || kept.Sandbox == nil || kept.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Fatalf("Resume with only the old cache ready = %+v, %v; want old pod %s", kept, err, old.Sandbox.PodUID)
		}
		expectSteps(t, steps(t, g.writes(), old.Sandbox.Name), "record addresses")

		if err := g.r.EnsureRepositoryCache(g.ctx, spec.Repository); err != nil {
			t.Fatal(err)
		}
		cacheStored(g, spec.Repository)
		g.editPod(CacheSandboxName(testProject, spec.Repository), "the prepared repository's cache reports ready", readyCacheSince(*g.now.Load()))
		spec.Generation, spec.BootToken = 3, "boot-tester-g3"
		g.clearActions()
		fresh, err := g.r.Resume(g.ctx, &kept, spec)
		if err != nil || fresh.Sandbox == nil || fresh.Sandbox.PodUID == old.Sandbox.PodUID {
			t.Fatalf("Resume with the prepared cache ready = %+v, %v; want a replacement for %s", fresh, err, old.Sandbox.PodUID)
		}
		if p := g.pod(old.Sandbox.Name); p == nil || string(p.UID) != fresh.Sandbox.PodUID {
			t.Fatalf("live pod = %+v, want the Resume result %s", p, fresh.Sandbox.PodUID)
		}
		expectSteps(t, steps(t, g.writes(), old.Sandbox.Name), "suspend", "update secret", "write template", "run", "record addresses")
		if want := []ghrepo.Repository{spec.Repository, spec.Repository}; !slices.Equal(asked, want) {
			t.Fatalf("the hook received repositories %v, want %v", asked, want)
		}
	})
	t.Run("replace", func(t *testing.T) {
		var asked []roundAsk
		g := newRig(t, nil, withRoundPodEnds(true, nil, &asked))
		loc := g.spawn(workerSpec(t))
		name, old := loc.Sandbox.Name, loc.Sandbox.PodUID
		g.clearActions()
		fresh, err := resume(t, g, loc)
		if err != nil {
			t.Fatalf("Resume: %v", err)
		}
		if fresh.Sandbox.PodUID == old || fresh.Sandbox.PodUID != string(g.pod(name).UID) {
			t.Fatalf("Resume returned pod %s, the pod is now %s; want the pod that replaced %s", fresh.Sandbox.PodUID, g.pod(name).UID, old)
		}
		if want := []roundAsk{{token: workerToken, pod: old}}; !slices.Equal(asked, want) {
			t.Errorf("the launch asked the daemon %+v, want %+v", asked, want)
		}
		expectSteps(t, steps(t, g.writes(), name), "suspend", "update secret", "write template", "run", "record addresses")
		if s := g.sandbox(name); s.Annotations[roundDisplacedAnnotation] != old || s.Annotations[displacedAnnotation] != old {
			t.Errorf("the Sandbox names %q replaced by its round and %q displaced, want %s for both: the replacement is the round's own",
				s.Annotations[roundDisplacedAnnotation], s.Annotations[displacedAnnotation], old)
		}
		startSent(t, g, 2)
	})
	t.Run("an error fails the launch", func(t *testing.T) {
		refused := errors.New("the claims of the issue cannot be read")
		var asked []roundAsk
		g := newRig(t, nil, withRoundPodEnds(true, refused, &asked))
		loc := g.spawn(workerSpec(t))
		g.clearActions()
		_, err := resume(t, g, loc)
		if !errors.Is(err, refused) || !strings.Contains(err.Error(), "read the update round over its pod") {
			t.Fatalf("Resume = %v, want the launch failed reading the update round over its pod: %v", err, refused)
		}
		if wrote := steps(t, g.writes(), loc.Sandbox.Name); len(wrote) != 0 {
			t.Errorf("the failed launch wrote %v, want nothing", wrote)
		}
		if p := g.pod(loc.Sandbox.Name); p == nil || string(p.UID) != loc.Sandbox.PodUID {
			t.Errorf("the pod after the failed launch is %+v, want %s kept", p, loc.Sandbox.PodUID)
		}
	})
}

func TestARoundLaunchKeepsTheOldPodWhenTheLiveCacheCannotBeUsed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept bool
		edit func(*sandbox)
	}{
		{"an issue-labelled cache Sandbox", false, func(s *sandbox) { s.Labels[labelIssue] = "LEGION-404" }},
		{"a cache Sandbox being deleted", false, func(s *sandbox) { s.DeletionTimestamp = &metav1.Time{Time: time.Unix(1, 0)} }},
		{"an issue-labelled cache Sandbox even with a kept checkout", true, func(s *sandbox) { s.Labels[labelIssue] = "LEGION-404" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var deciding atomic.Bool
			var g *rig
			options := []rigOption{withOptions(func(o *Options) {
				o.RoundPodEnds = func(ctx context.Context, _ claim.Token, _ string, repo ghrepo.Repository) (bool, error) {
					deciding.Store(true)
					defer deciding.Store(false)
					return g.r.CheckIssueRepositoryCache(ctx, testTree, repo) == nil, nil
				}
			})}
			if tc.kept {
				options = append(options, withOptions(keptVolumes(SandboxMicroVM)))
			}
			g = newRig(t, nil, options...)
			spec := workerSpec(t)
			loc := g.spawn(spec)
			g.advance(2 * time.Second)
			if tc.kept && !g.r.IssueKeepsVolume(spec.Issue, *g.now.Load()) {
				t.Fatal("the issue's next launch does not keep the existing volume")
			}
			cache := CacheSandboxName(testProject, spec.Repository)
			cacheStored(g, spec.Repository)
			g.editPod(cache, "the informer reports the cache pod ready", readyCacheSince(*g.now.Load()))
			g.eventually("the informer reports the cache ready", func() bool {
				status, found := g.r.RepositoryCache(spec.Repository)
				return found && status.Ready
			})
			s := g.sandbox(cache)
			tc.edit(s)
			refused, err := encodeSandbox(*s)
			if err != nil {
				t.Fatal(err)
			}
			g.dyn.PrependReactor("get", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if (tc.kept || deciding.Load()) && a.(k8stesting.GetAction).GetName() == cache {
					return true, refused.DeepCopy(), nil
				}
				return false, nil, nil
			})
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
			g.clearActions()
			kept, err := g.r.Resume(g.ctx, &loc, spec)
			if p := g.pod(loc.Sandbox.Name); p == nil || string(p.UID) != loc.Sandbox.PodUID {
				t.Fatalf("Resume ended old issue pod %s despite %s (returned %+v, %v)", loc.Sandbox.PodUID, tc.name, kept, err)
			}
			if err != nil || kept.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("Resume = %+v, %v; want role started in the existing issue pod %s", kept, err, loc.Sandbox.PodUID)
			}
			expectSteps(t, steps(t, g.writes(), loc.Sandbox.Name), "record addresses")
		})
	}
}
