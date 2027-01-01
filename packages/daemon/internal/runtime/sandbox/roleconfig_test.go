package sandbox

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/bootprobe"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghconfig"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/podsafety"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

var roleFiles = map[claim.Role][]string{
	claim.RoleTester:     {"/etc/legion-operator/creds/fallback.yml", "/etc/legion-operator/creds/tester.yml"},
	claim.RoleController: {"/etc/legion-operator/creds/fallback.yml"},
}

func runtimeWithRoleFiles(t *testing.T, files map[claim.Role][]string) *Runtime {
	t.Helper()
	opts := testOptions()
	opts.Pod = operatorPod()
	opts.RoleConfigFiles = files
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestARoleIsToldItsOwnOverlaysAfterTheOperators(t *testing.T) {
	t.Parallel()
	with, without := runtimeWithRoleFiles(t, roleFiles), runtimeWithRoleFiles(t, nil)
	operator := operatorPod().Env["PI_CONFIG_FILES"]
	for _, tc := range []struct {
		role string
		spec func(*testing.T) runtime.SpawnSpec
		want string
	}{
		{"tester", workerSpec, operator + ":/etc/legion-operator/creds/fallback.yml:/etc/legion-operator/creds/tester.yml"},
		{"controller", controllerSpec, operator + ":/etc/legion-operator/creds/fallback.yml"},
	} {
		t.Run(tc.role, func(t *testing.T) {
			got := envOf(workerOf(t, with, tc.spec(t)))["PI_CONFIG_FILES"]
			if configured := configuredWorkerOverlays(t, got, 1); configured != tc.want {
				t.Fatalf("the %s's configured PI_CONFIG_FILES = %q, want %q", tc.role, configured, tc.want)
			}
			applied := podsafety.Apply([]string{"PI_CONFIG_FILES=" + got})
			if want := "PI_CONFIG_FILES=" + got; !slices.Contains(applied, want) {
				t.Errorf("the %s's Oh My Pi starts on %q, want %q among them", tc.role, applied, want)
			}
			if !reflect.DeepEqual(podOf(t, with, tc.spec(t)), podOf(t, without, tc.spec(t))) {
				t.Errorf("the %s's pod differs from the one a daemon without role_config_files makes", tc.role)
			}
		})
	}
	for _, tc := range []struct {
		role string
		spec func(*testing.T) runtime.SpawnSpec
	}{{"architect", rootSpec}} {
		if got, want := workerOf(t, with, tc.spec(t)), workerOf(t, without, tc.spec(t)); !reflect.DeepEqual(got, want) {
			t.Errorf("the %s's process with another role's overlays =\n%+v\nwant the one without the key:\n%+v", tc.role, got, want)
		}
		if got := configuredWorkerOverlays(t, envOf(workerOf(t, with, tc.spec(t)))["PI_CONFIG_FILES"], 1); got != operator {
			t.Errorf("the %s's configured PI_CONFIG_FILES = %q, want %q", tc.role, got, operator)
		}
	}
}

func TestARolesOwnOverlaysStandAloneWithoutTheOperators(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod = operatorPod()
	opts.Pod.Env = nil
	opts.RoleConfigFiles = roleFiles
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := configuredWorkerOverlays(t, envOf(workerOf(t, r, workerSpec(t)))["PI_CONFIG_FILES"], 1), strings.Join(roleFiles[claim.RoleTester], ":"); got != want {
		t.Errorf("the tester's PI_CONFIG_FILES = %q, want %q", got, want)
	}
}

func TestALaunchWithNoOverlayNamesTheDaemonsSettingsAlone(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.Pod = operatorPod()
	opts.Pod.Env = nil
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
		l := launchOf(t, r, spec)
		start := launcherCommand(l, r)
		if got := configuredWorkerOverlays(t, startEnv(start)["PI_CONFIG_FILES"], start.Generation); got != "" {
			t.Errorf("the %s starts with the overlays %q beside the daemon's own, want none", spec.Role, got)
		}
		if got := start.Files[runtime.OMPWorkerSettingsFile]; got != runtime.OMPWorkerSettingsYAML {
			t.Errorf("the %s's launch carries the settings %q, want %q", spec.Role, got, runtime.OMPWorkerSettingsYAML)
		}
		if got, set := envOf(containerNamed(t, r.podTemplate(l).Spec, l.kind.container()))["PI_CONFIG_FILES"]; set {
			t.Errorf("the %s's pod manifest names PI_CONFIG_FILES = %q, want it in the launch alone", spec.Role, got)
		}
	}
}

const implementerOverlay = "/etc/legion-operator/creds/implementer.yml"

func withImplementerOverlay(o *Options) {
	o.Pod = operatorPod()
	o.RoleApps.Plan = planOfTheRigsIssue
	o.GitHubBundles = appauth.BundlesOver(func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		if role == "coder" {
			role = claim.RoleImplementer
		}
		return staticCredential(ctx, issue, role, repo)
	}, o.RoleApps)
	o.RoleConfigFiles = map[claim.Role][]string{claim.RoleImplementer: {implementerOverlay}}
}

func TestAPlansRoleLaunchedIntoAKeptPodNamesNoneOfItsSlotsOverlays(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(withImplementerOverlay))
	operator := operatorPod().Env["PI_CONFIG_FILES"]
	loc := g.spawn(testSpec(t, deploymentImplementer, claim.RoleImplementer, testTree))
	if got, want := configuredWorkerOverlays(t, startEnv(lastStart(t, g, deploymentImplementer))["PI_CONFIG_FILES"], 1), operator+":"+implementerOverlay; got != want {
		t.Fatalf("the implementer started with PI_CONFIG_FILES = %q, want %q: the pod must hold the overlay, or this case proves nothing", got, want)
	}

	planned := testSpec(t, deploymentImplementer, "coder", testTree)
	planned.PlanRole = true
	planned.Generation, planned.BootToken, planned.ResumeSessionFile = 2, "boot-coder-g2", resumeSession
	kept, err := g.r.Resume(g.ctx, &loc, planned)
	if err != nil {
		t.Fatalf("Resume the plan's coder: %v", err)
	}
	if kept.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod %s; this case is about the pod a launch keeps", loc.Sandbox.PodUID)
	}
	start := lastStart(t, g, deploymentImplementer)
	if start.Generation != 2 {
		t.Fatalf("the implementer's launcher last received generation %d's start command, want generation 2's", start.Generation)
	}
	if got := configuredWorkerOverlays(t, startEnv(start)["PI_CONFIG_FILES"], 2); got != operator {
		t.Errorf("the plan's coder in the kept pod has configured PI_CONFIG_FILES = %q, want %q", got, operator)
	}
}

func TestTheImageProbeIsToldEachRolesOwnOverlays(t *testing.T) {
	t.Parallel()
	command := func(r *Runtime) []string {
		return containerNamed(t, r.probeManifest("legion-probe", ImageProbe{Contract: 5, RoleReferences: testRoleReferences}, time.Time{}).Spec.PodTemplate.Spec, probeContainer).Command
	}
	plain := command(runtimeWithRoleFiles(t, nil))
	if slices.Contains(plain, bootprobe.RoleConfigFilesFlag) {
		t.Fatalf("the probe without role_config_files is told %q", plain)
	}
	want := append(slices.Clone(plain),
		bootprobe.RoleConfigFilesFlag, "tester=/etc/legion-operator/creds/fallback.yml:/etc/legion-operator/creds/tester.yml",
		bootprobe.RoleConfigFilesFlag, "controller=/etc/legion-operator/creds/fallback.yml")
	if got := command(runtimeWithRoleFiles(t, roleFiles)); !slices.Equal(got, want) {
		t.Errorf("the probe's command = %q, want %q", got, want)
	}
}

func TestTheProbesRoleOverlayRefusalIsTheBootsRefusal(t *testing.T) {
	t.Parallel()
	r := runtimeWithRoleFiles(t, roleFiles)
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{{
		Name: probeContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
	}}}}
	line := bootprobe.RoleOverlaysRefusedLine("tester", "/etc/legion-operator/creds/tester.yml cannot be read: stat /etc/legion-operator/creds/tester.yml: no such file or directory")
	outcome := r.judge("legion-probe", "sha256:00", pod, probeTranscript{tail: line + "\n"}, nil, ImageProbe{Contract: 5, RequireResumeInCWD: true, image: testImage})
	want := "the probe pod legion-probe refused role tester's Oh My Pi overlays: /etc/legion-operator/creds/tester.yml cannot be read: stat /etc/legion-operator/creds/tester.yml: no such file or directory; " +
		"the probe pod mounts runtime.kubernetes.pod's volumes as every pod does, so the tester's Oh My Pi would not start: add the file to the ConfigMap its mount serves, or correct role_config_files.tester — log tail: " + line + "\n"
	if outcome.Refusal == nil || outcome.Refusal.Error() != want {
		t.Errorf("judge = %+v, want the refusal %q", outcome, want)
	}
}

func TestNewRefusesRoleOverlaysNoRoleCouldCarry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		files map[claim.Role][]string
		want  string
	}{
		{"an unknown role", map[claim.Role][]string{"coder": {"/etc/a.yml"}}, `sandbox runtime: Oh My Pi overlays for "coder", which is no role of an issue pod or the controller`},
		{"a relative file", map[claim.Role][]string{claim.RoleMerger: {"a.yml"}}, `sandbox runtime: merger's Oh My Pi overlay "a.yml" is not an absolute path PI_CONFIG_FILES can name`},
		{"the separator", map[claim.Role][]string{claim.RoleMerger: {"/etc/a:b.yml"}}, `sandbox runtime: merger's Oh My Pi overlay "/etc/a:b.yml" is not an absolute path PI_CONFIG_FILES can name`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := testOptions()
			opts.RoleConfigFiles = tc.files
			if _, err := configure(opts); err == nil || err.Error() != tc.want {
				t.Fatalf("configure = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAddingARoleOverlaysMountDriftsAnIssuePodMadeWithoutIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	tester, reviewer := workerSpec(t), testSpec(t, otherToken, claim.RoleReviewer, testTree)
	testerLoc, reviewerLoc := g.spawn(tester), g.spawn(reviewer)

	const file = "/etc/legion-operator-roles/fallback.yml"
	roles := corev1.Volume{Name: "operator-roles", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-roles"},
	}}}
	r2 := secondRuntime(t, g, func(o *Options) {
		o.Pod.Volumes = append(o.Pod.Volumes, roles)
		o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: roles.Name, MountPath: "/etc/legion-operator-roles", ReadOnly: true})
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {file}}
	})()
	g.connectRunning(workerToken, testerLoc.Sandbox.Generation)
	g.eventually("the tester's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.State(workerToken, testerLoc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	obs := readopt(t, g.ctx, r2, testerLoc)[0]
	if obs.Kind != runtime.Alive || obs.Locator != testerLoc {
		t.Fatalf("%s at %+v, want the tester alive at its recorded locator until its round ends: %s", obs.Kind, obs.Locator, obs.Detail)
	}
	want := (movedAddress{"role_config_files.tester " + file, "(unset)", "volume operator-roles from ConfigMap legion-operator-roles items []"}).String()
	drifted := driftOf(t, g, r2, testerLoc)
	if !slices.Contains(drifted, want) {
		t.Errorf("PodDrift = %q, want %q among it", drifted, want)
	}

	tester.Generation, tester.BootToken, tester.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	kept, err := r2.Resume(g.ctx, &testerLoc, tester)
	if err != nil {
		t.Fatalf("Resume the tester: %v", err)
	}
	if kept.Sandbox.PodUID != testerLoc.Sandbox.PodUID {
		t.Fatalf("Resume replaced the pod %s, which the tester's own update round replaces", testerLoc.Sandbox.PodUID)
	}

	if err := r2.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &kept}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	tester.Generation, tester.BootToken = 3, "boot-tester-g3"
	newTester, err := r2.Resume(g.ctx, &kept, tester)
	if err != nil {
		t.Fatalf("Resume the tester after its round: %v", err)
	}
	if newTester.Sandbox.PodUID == testerLoc.Sandbox.PodUID {
		t.Fatalf("the round kept the pod %s, which does not mount the tester's overlay %s", testerLoc.Sandbox.PodUID, file)
	}
	pod := g.pod(testerLoc.Sandbox.Name)
	if held := heldInPod(r2, pod, claim.Roles); len(held) > 0 {
		t.Fatalf("the replaced pod holds %+v, which a pod created now is not handed", held)
	}
	if drifted := driftOf(t, g, r2, newTester); len(drifted) > 0 {
		t.Fatalf("the replaced pod has drifted: %q", drifted)
	}
	if !slices.ContainsFunc(containerNamed(t, pod.Spec, workerContainer).VolumeMounts, func(m corev1.VolumeMount) bool { return m.Name == roles.Name }) {
		t.Errorf("the replaced pod does not mount %s", roles.Name)
	}
	if got := configuredWorkerOverlays(t, startEnv(lastStart(t, g, workerToken))["PI_CONFIG_FILES"], 3); !strings.HasSuffix(got, ":"+file) && got != file {
		t.Errorf("the tester's generation 3 configured PI_CONFIG_FILES = %q, want it to end with %s", got, file)
	}

	reviewer.Generation, reviewer.BootToken, reviewer.ResumeSessionFile = 2, "boot-reviewer-g2", resumeSession
	newReviewer, err := r2.Resume(g.ctx, &reviewerLoc, reviewer)
	if err != nil {
		t.Fatalf("Resume the reviewer: %v", err)
	}
	if newReviewer.Sandbox.PodUID != newTester.Sandbox.PodUID {
		t.Fatalf("the reviewer resumed into pod %s, want the tester's new pod %s", newReviewer.Sandbox.PodUID, newTester.Sandbox.PodUID)
	}
}

func TestMovingARoleOverlaysMountPathIsAMove(t *testing.T) {
	t.Parallel()
	roles := corev1.Volume{Name: "operator-roles", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-operator-roles"},
	}}}
	at := func(path string, files ...string) func(*Options) {
		return func(o *Options) {
			o.Pod.Volumes = append(o.Pod.Volumes, roles)
			o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: roles.Name, MountPath: path, ReadOnly: true})
			o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: files, claim.RoleController: files}
		}
	}
	const home = "/home/legion/legion-roles"
	for _, tc := range []struct {
		name          string
		before, after func(*Options)
		moved         string
	}{
		{"the mount path moved", at("/etc/a", "/etc/a/fallback.yml"), at("/etc/b", "/etc/b/fallback.yml"), "role_config_files.tester /etc/b/fallback.yml"},
		{"the same configuration", at("/etc/a", "/etc/a/fallback.yml"), at("/etc/a", "/etc/a/fallback.yml"), ""},
		{"a file under a parent-directory mount", at("/etc/a", "/etc/a/roles/fallback.yml"), at("/etc/a", "/etc/a/roles/fallback.yml"), ""},
		{"a mount under the image's home", at(home, home+"/fallback.yml"), at(home, home+"/fallback.yml"), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r1, r2 := runtimeWithOptions(t, tc.before), runtimeWithOptions(t, tc.after)
			for _, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
				pod := podOf(t, r1, spec)
				got, moved := r2.movedRoleOverlays(pod, spec.Role)
				if tc.moved == "" && moved {
					t.Errorf("%s: moved %s, want no move", spec.Role, got)
				}
				if want := strings.Replace(tc.moved, "tester", string(spec.Role), 1); tc.moved != "" && (!moved || got.where != want) {
					t.Errorf("%s: moved %v %+v, want a move of %s", spec.Role, moved, got, want)
				}
			}
		})
	}
}

func runtimeWithOptions(t *testing.T, change func(*Options)) *Runtime {
	t.Helper()
	opts := testOptions()
	opts.Pod = operatorPod()
	change(&opts)
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestAMissingRoleOverlayMountIsDriftForEveryRoleOfThePod(t *testing.T) {
	t.Parallel()
	vol := func(name string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}}
	}
	before := runtimeWithOptions(t, func(o *Options) {
		o.Pod.Volumes = append(o.Pod.Volumes, vol("roles-x"))
		o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: "roles-x", MountPath: "/etc/x", ReadOnly: true})
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {"/etc/x/tester.yml"}}
	})
	after := runtimeWithOptions(t, func(o *Options) {
		o.Pod.Volumes = append(o.Pod.Volumes, vol("roles-x"), vol("roles-y"))
		o.Pod.VolumeMounts = append(o.Pod.VolumeMounts,
			corev1.VolumeMount{Name: "roles-x", MountPath: "/etc/x", ReadOnly: true}, corev1.VolumeMount{Name: "roles-y", MountPath: "/etc/y", ReadOnly: true})
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleTester: {"/etc/x/tester.yml"}, claim.RoleImplementer: {"/etc/y/implementer.yml"}}
	})
	pod := &corev1.Pod{Spec: podOf(t, before, workerSpec(t))}
	want := (movedAddress{"role_config_files.implementer /etc/y/implementer.yml", "(unset)", "volume roles-y from ConfigMap roles-y items []"}).String()
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect, claim.RoleImplementer} {
		moved := after.driftedInPod(pod, role)
		if !slices.ContainsFunc(moved, func(m movedAddress) bool { return m.String() == want }) {
			t.Errorf("the %s's pod holds %+v, want %s among it", role, moved, want)
		}
	}
	controller := podOf(t, before, controllerSpec(t))
	if got, moved := after.movedRoleOverlays(controller, claim.RoleController); moved {
		t.Errorf("the controller's pod moved for an issue role's mount: %+v", got)
	}
}

func TestADroppedMountThatHidTheFileIsAMove(t *testing.T) {
	t.Parallel()
	vol := func(name string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}}}}
	}
	const file = "/etc/a/roles/fallback.yml"
	files := map[claim.Role][]string{claim.RoleTester: {file}, claim.RoleController: {file}}
	before := runtimeWithOptions(t, func(o *Options) {
		o.Pod.Volumes = append(o.Pod.Volumes, vol("x"), vol("y"))
		o.Pod.VolumeMounts = append(o.Pod.VolumeMounts,
			corev1.VolumeMount{Name: "x", MountPath: "/etc/a", ReadOnly: true}, corev1.VolumeMount{Name: "y", MountPath: "/etc/a/roles", ReadOnly: true})
		o.RoleConfigFiles = files
	})
	after := runtimeWithOptions(t, func(o *Options) {
		o.Pod.Volumes = append(o.Pod.Volumes, vol("x"))
		o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: "x", MountPath: "/etc/a", ReadOnly: true})
		o.RoleConfigFiles = files
	})
	for _, spec := range []runtime.SpawnSpec{workerSpec(t), controllerSpec(t)} {
		pod := podOf(t, before, spec)
		if got, moved := after.movedRoleOverlays(pod, spec.Role); !moved || got.where != "role_config_files."+string(spec.Role)+" "+file {
			t.Errorf("%s: moved %v %+v, want a move of its file under the dropped mount", spec.Role, moved, got)
		}
		if got, moved := before.movedRoleOverlays(pod, spec.Role); moved {
			t.Errorf("%s: the same configuration moved %+v", spec.Role, got)
		}
	}
}
