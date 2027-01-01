package sandbox

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	ompsessions "github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func TestTheControllersPodIsNotLeftBehindByAConfigurationItCannotCarry(t *testing.T) {
	t.Parallel()
	const overlay = "/etc/legion-operator-roles/controller.yml"
	roles := corev1.Volume{Name: "operator-roles", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-roles"},
	}}}
	for name, tc := range map[string]struct {
		built, now func(*Options)
		replaces   bool
	}{
		"the secrets broker's enrollment": {now: func(o *Options) {
			o.AgentSecrets = &AgentSecrets{URL: "https://secrets.internal.example", Audience: "agent-secrets", TokenExpiry: time.Hour}
		}},
		"the controller's own overlay": {now: func(o *Options) {
			o.Pod.Volumes = append(o.Pod.Volumes, roles)
			o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: roles.Name, MountPath: "/etc/legion-operator-roles", ReadOnly: true})
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleController: {overlay}}
		}},
		"the session store": {now: func(o *Options) {
			o.SessionStore = ompsessions.Store{Kind: ompsessions.StorePostgres, DSNSecret: "legion/sessions/other"}
		}},
		"the session store's service account": {
			built:    func(o *Options) { o.SessionStore = cloudSQLStore },
			now:      func(o *Options) { o.SessionStore = cloudSQLImpersonatingStore },
			replaces: true,
		},
		"the session store's writer audience": {
			built:    func(o *Options) { o.SessionStore = cloudSQLImpersonatingStore },
			now:      func(o *Options) { o.SessionStore = cloudSQLWriterStore },
			replaces: true,
		},
		"the session store's writer audience dropped": {
			built:    func(o *Options) { o.SessionStore = cloudSQLWriterStore },
			now:      func(o *Options) { o.SessionStore = cloudSQLImpersonatingStore },
			replaces: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var options []rigOption
			if tc.built != nil {
				options = append(options, withOptions(tc.built))
			}
			g := newRig(t, nil, options...)
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			r2 := secondRuntime(t, g, tc.now)()
			g.connectRunning(controllerToken, loc.Sandbox.Generation)
			g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.State(controllerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			held := r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController)
			if len(held) == 0 {
				t.Fatalf("the controller's pod holds nothing of this change, so this case proves nothing")
			}
			obs := readopt(t, g.ctx, r2, loc)[0]
			drifted := driftOf(t, g, r2, loc)
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-controller-g2", controllerSession
			next, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume the controller: %v", err)
			}
			replaced := next.Sandbox.PodUID != loc.Sandbox.PodUID
			if tc.replaces {
				if !replaced {
					t.Errorf("the controller's launch kept pod %s, though it holds %+v, which a pod created now is not handed: no round is opened over the controller's pod, so its launch is what replaces it (observation %s, %s; PodDrift %q)",
						loc.Sandbox.PodUID, held, obs.Kind, obs.Detail, drifted)
				}
				return
			}
			if replaced || len(drifted) > 0 {
				return
			}
			t.Errorf("the controller's pod holds %+v, which a pod created now is not handed, and nothing will replace it: its launch kept pod %s, PodDrift is empty and its observation is %s (%s)",
				held, loc.Sandbox.PodUID, obs.Kind, obs.Detail)
			if obs.Kind != runtime.StaleAddress {
				t.Logf("on main this same change reads StaleAddress and the launch replaces the pod")
			}
		})
	}
}

func TestAControllerPodWhoseGhVolumeLacksAServedOwnerIsReplacedByItsNextLaunch(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	ghVolumeName := roleVolume(claim.SlotVolumeGH, claim.RoleController)
	r2 := secondRuntime(t, g, servingAddedOwner)()
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(controllerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	want := (movedAddress{ghVolumeName, ghDirsName(staticDirs), ghDirsName(servedDirs)}).String()
	held := r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController)
	if !slices.ContainsFunc(held, func(m movedAddress) bool { return m.String() == want }) {
		t.Fatalf("the controller's pod holds %+v, want %q among it", held, want)
	}
	obs := readopt(t, g.ctx, r2, loc)[0]
	if obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, want) {
		t.Fatalf("%s (%s), want StaleAddress naming %q: no round is opened over the controller's pod, so its launch is what replaces it",
			obs.Kind, obs.Detail, want)
	}

	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-controller-g2", controllerSession
	next, err := r2.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume the controller: %v", err)
	}
	if next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the launch kept pod %s, whose gh volume names no directory for %s, and no round will ever replace it",
			loc.Sandbox.PodUID, addedOwner)
	}
	pod := g.pod(loc.Sandbox.Name)
	if held := ghItems(t, pod, claim.RoleController); !slices.Equal(held, ghItemsFor(servedDirs...)) {
		t.Errorf("the replaced controller pod's gh volume projects %+v, want the two files of each of %q", held, servedDirs)
	}
	if held := r2.driftedInPod(pod, claim.RoleController); len(held) > 0 {
		t.Fatalf("the replaced controller pod holds %+v, which a pod created now is not handed", held)
	}
}

func TestAnOwnerlessControllerPodIsReplacedOnceItsProjectGainsAnOwner(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.ControllerCredential = noOwnerControllerCredential
		o.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return nil }
	}))
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	ghVolumeName := roleVolume(claim.SlotVolumeGH, claim.RoleController)
	at := slices.IndexFunc(g.pod(loc.Sandbox.Name).Spec.Volumes, func(v corev1.Volume) bool { return v.Name == ghVolumeName })
	if at < 0 || g.pod(loc.Sandbox.Name).Spec.Volumes[at].EmptyDir == nil {
		t.Fatalf("the ownerless controller's %s volume is %+v, want the empty directory its launch makes", ghVolumeName, g.pod(loc.Sandbox.Name).Spec.Volumes)
	}

	r2 := secondRuntime(t, g, func(o *Options) {
		o.ControllerCredential = staticControllerCredential
		o.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return staticDirs }
	})()
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(controllerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	want := (movedAddress{ghVolumeName, ghDirsName(nil), ghDirsName(staticDirs)}).String()
	held := r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController)
	if !slices.ContainsFunc(held, func(m movedAddress) bool { return m.String() == want }) {
		t.Errorf("the controller's pod holds %+v, want %q among it", held, want)
	}
	obs := readopt(t, g.ctx, r2, loc)[0]
	if obs.Kind != runtime.StaleAddress || !strings.Contains(obs.Detail, want) {
		t.Errorf("%s (%s), want StaleAddress naming %q: no round is opened over the controller's pod, so its launch is what replaces it",
			obs.Kind, obs.Detail, want)
	}

	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-controller-g2", controllerSession
	next, err := r2.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume the controller: %v", err)
	}
	if next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the launch kept pod %s, whose gh directory is empty while the daemon serves %q, and no round will ever replace it",
			loc.Sandbox.PodUID, staticDirs)
	}
	pod := g.pod(loc.Sandbox.Name)
	if items := ghItems(t, pod, claim.RoleController); !slices.Equal(items, ghItemsFor(staticDirs...)) {
		t.Errorf("the replaced controller pod's gh volume projects %+v, want the two files of each of %q", items, staticDirs)
	}
	if drifted := r2.driftedInPod(pod, claim.RoleController); len(drifted) > 0 {
		t.Errorf("the replaced controller pod holds %+v, which a pod created now is not handed", drifted)
	}
}

func TestAnOwnerlessControllerIsKeptWhileItsProjectStaysOwnerless(t *testing.T) {
	t.Parallel()
	ownerless := func(o *Options) {
		o.ControllerCredential = noOwnerControllerCredential
		o.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return nil }
	}
	g := newRig(t, nil, withOptions(ownerless))
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	r2 := secondRuntime(t, g, ownerless)()
	g.connectRunning(controllerToken, loc.Sandbox.Generation)
	g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(controllerToken, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	if held := r2.driftedInPod(g.pod(loc.Sandbox.Name), claim.RoleController); len(held) > 0 {
		t.Fatalf("the controller's pod reads drift %+v while its project still serves no owner", held)
	}
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-controller-g2", controllerSession
	next, err := r2.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume the controller: %v", err)
	}
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Errorf("the launch replaced pod %s with %s though nothing of its gh changed", loc.Sandbox.PodUID, next.Sandbox.PodUID)
	}
}

func TestMovedGhDirsLeavesAPodItCannotJudgeAndOneAheadOfTheDaemon(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	name := roleVolume(claim.SlotVolumeGH, claim.RoleController)
	for what, spec := range map[string]corev1.PodSpec{
		"no gh volume of this role at all": {Volumes: []corev1.Volume{{Name: "another-volume"}}},
		"an owner the daemon no longer serves": {Volumes: []corev1.Volume{{Name: name, VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{Items: ghItemsFor(append([]string{"zeta"}, staticDirs...)...)},
		}}}},
	} {
		if moved, _, ok := g.r.movedGhDirsOfKind(&corev1.Pod{Spec: spec}, claim.RoleController); ok {
			t.Errorf("%s: moved %q, want the pod left where it is", what, moved.String())
		}
	}
}

func TestMovedGhDirsComparesTheOwnerDirectoriesOfThePodsOwnRepository(t *testing.T) {
	t.Parallel()
	t.Run("a repository of an owner the pod already holds", func(t *testing.T) {
		var asked []string
		withSibling := func(repo ghrepo.Repository, _ []appauth.AppRole) []string {
			asked = append(asked, repo.String())
			if repo.IsZero() {
				return staticDirs
			}
			return append(slices.Clone(staticDirs), strings.ToLower(repo.Owner())+"/other")
		}
		g := newRig(t, nil, withOptions(func(o *Options) { o.GitHubDirs = withSibling }))
		spec := rootSpec(t)
		issue := g.spawn(spec)
		controller := g.spawn(controllerSpec(t))
		asked = nil

		if drift := ghVolumeReasons(driftReasonsOf(t, g, g.r, issue), claim.RoleArchitect); len(drift) != 0 {
			t.Errorf("the issue pod has GitHub drift %v after adding a repository of an owner it already holds", drift)
		}
		if drift := ghVolumeDrift(g, controller, claim.RoleController); len(drift) != 0 {
			t.Errorf("the controller's pod has GitHub drift %v though it holds every owner the daemon serves", drift)
		}
		if want := []string{spec.Repository.String(), spec.Repository.String(), "/"}; !slices.Equal(asked, want) {
			t.Errorf("drift checked %q, want %q: the issue repository for both Apps and no repository for the controller", asked, want)
		}
	})
	t.Run("an owner the pod holds no directory of", func(t *testing.T) {
		g := newRig(t, nil, withOptions(func(o *Options) {
			o.GitHubDirs = func(ghrepo.Repository, []appauth.AppRole) []string { return servedDirs }
		}))
		issue := g.spawn(rootSpec(t))
		drift := ghVolumeReasons(driftReasonsOf(t, g, g.r, issue), claim.RoleArchitect)
		if len(drift) != 1 || drift[0].Kind != runtime.DriftGhOwner || !strings.Contains(drift[0].Text, addedOwner) {
			t.Errorf("the issue pod's GitHub drift = %v, want one draining reason for %s", drift, addedOwner)
		}
	})
}

const earlierLauncherDir = "/var/run/legion/launcher"

func toSingleRoleForm(p *corev1.Pod) {
	role := claim.RoleController
	c := &p.Spec.Containers[0]
	c.Command = []string{
		"/opt/legion/bin/legion", "launcher", connectFlag, testOptions().StreamURL, "--token-file", earlierLauncherDir + "/" + LauncherTokenFile,
		"--sandbox", p.Name, roleFlag, string(role), "--private-dir", LauncherPrivateDir, "--stop-grace", "200ms",
	}
	c.VolumeMounts = []corev1.VolumeMount{
		{Name: issueVolume, MountPath: TreeRoot},
		{Name: roleVolume(claim.SlotVolumeLauncher, role), MountPath: earlierLauncherDir, ReadOnly: true},
		{Name: roleVolume(claim.SlotVolumePrivate, role), MountPath: LauncherPrivateDir},
		{Name: roleVolume(claim.SlotVolumeState, role), MountPath: StateDir},
		{Name: configVolume, MountPath: xdgConfigHome},
		{Name: roleVolume(claim.SlotVolumeGH, role), MountPath: GHConfigDir, ReadOnly: true},
	}
	p.Spec.Volumes = slices.DeleteFunc(p.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == roleHomesVolume })
}

func TestAControllersPodOfTheSingleRoleFormStaysUntilItIsReplacedForAnotherReason(t *testing.T) {
	t.Parallel()
	const newer = "ghcr.io/sjawhar/legion@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	for name, tc := range map[string]struct {
		now      func(*Options)
		replaced bool
	}{
		"the same image":  {now: func(*Options) {}},
		"another release": {now: func(o *Options) { o.Image = newer }, replaced: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			g.update(g.pod(loc.Sandbox.Name), toSingleRoleForm)
			r2 := secondRuntime(t, g, tc.now)()
			g.connectRunning(controllerToken, loc.Sandbox.Generation)
			g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
				state, connected := r2.launchers.State(controllerToken, loc.Sandbox.PodUID)
				return connected && state.Child != nil
			})
			if obs := readopt(t, g.ctx, r2, loc)[0]; obs.Kind != runtime.Alive {
				t.Fatalf("the restarted daemon reads the running controller as %s (%s)", obs.Kind, obs.Detail)
			}
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-controller-g2", controllerSession
			next, err := r2.Resume(g.ctx, &loc, spec)
			if err != nil {
				t.Fatalf("Resume the controller: %v", err)
			}
			if replaced := next.Sandbox.PodUID != loc.Sandbox.PodUID; replaced != tc.replaced {
				t.Fatalf("the controller's next start replaced its pod: %t, want %t", replaced, tc.replaced)
			}
			if command := g.pod(loc.Sandbox.Name).Spec.Containers[0].Command; slices.Contains(command, "--roles-dir") != tc.replaced {
				t.Fatalf("after its next start the controller's launcher runs %q", command)
			}
		})
	}
}
