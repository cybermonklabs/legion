package daemon

// A pod carries a record of the settings overlays its launches are told (the Sandbox runtime's
// settingsOverlaysAnnotation), which a launch that keeps the pod tells its role from. A pod made
// before the record existed carries none, and no reading of a pod's drift reads the record: no
// round opens over a pod because it carries no record, and none opens only for a change of an
// overlay's mount, volume or list. Such an issue pod keeps working on the overlays it can be shown
// to hold until its idle release.
//
// The test runs the real Sandbox runtime's PodDrift over the fake Kubernetes API of
// sandbox_api_test.go, as round_exchange_drift_test.go's exchangeDriftOf does: a runtime of the
// deployment the pod was built under writes the issue's Sandbox, the template it wrote loses its
// record as a template of an earlier release has none, the controller stand-in makes the pod, and
// a runtime of the deployment as it stands now reads that pod's drift. The pod-update rig is
// scripted with the reasons that read gives, kinds and all.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// settingsOverlaysAnnotation is the annotation of a pod template that records the settings
// overlays the pod's launches are told (runtime/sandbox's settingsOverlaysAnnotation).
const settingsOverlaysAnnotation = "legion.dev/settings-overlays"

// The settings overlays of the test below, each a file under /etc/legion-operator: the operator's
// shared one, the project's, which the deployment adds after the pod was made, and the
// implementer's own (role_config_files).
const (
	operatorOverlayFile    = "/etc/legion-operator/overlay.yml"
	projectOverlayFile     = "/etc/legion-operator/project.yml"
	implementerOverlayFile = "/etc/legion-operator/role-implementer.yml"
)

// overlayMount adds to the operator's pod the settings overlay file as a deployment mounts one: a
// mount at file, by subPath, of a ConfigMap volume of its own named volume, whose items list the
// key at subPath and each key of more at its own name (runtime/sandbox's mountOverlay).
func overlayMount(o *sandbox.Options, volume, file, subPath string, more ...string) {
	items := []corev1.KeyToPath{{Key: subPath, Path: subPath}}
	for _, key := range more {
		items = append(items, corev1.KeyToPath{Key: key, Path: key})
	}
	o.Pod.Volumes = append(o.Pod.Volumes, corev1.Volume{Name: volume, VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
		LocalObjectReference: corev1.LocalObjectReference{Name: "legion-" + volume}, Items: items,
	}}})
	o.Pod.VolumeMounts = append(o.Pod.VolumeMounts, corev1.VolumeMount{Name: volume, MountPath: file, SubPath: subPath, ReadOnly: true})
}

// The pod was built under the operator's shared overlay and the implementer's own, and its
// template carries no record. The deployment now names the project's overlay too, with the volume
// and the mount that hold it, and lists another item in the shared overlay's volume. The pod's
// drift holds no kind that breaks, and three sweeps over it open no round, queue no ask and
// replace nothing; the API still runs the pod the build made.
func TestAPodWithNoRecordGetsNoUpdateRoundForItsOverlays(t *testing.T) {
	t.Parallel()
	built := func(o *sandbox.Options) {
		o.Pod.Env = map[string]string{"PI_CONFIG_FILES": operatorOverlayFile}
		overlayMount(o, "operator-overlay", operatorOverlayFile, "overlay.yml")
		overlayMount(o, "role-implementer", implementerOverlayFile, "role-implementer.yml")
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleImplementer: {implementerOverlayFile}}
	}
	now := func(o *sandbox.Options) {
		o.Pod.Env = map[string]string{"PI_CONFIG_FILES": operatorOverlayFile + ":" + projectOverlayFile}
		overlayMount(o, "operator-overlay", operatorOverlayFile, "overlay.yml", "added.yml")
		overlayMount(o, "operator-project", projectOverlayFile, "project.yml")
		overlayMount(o, "role-implementer", implementerOverlayFile, "role-implementer.yml")
		o.RoleConfigFiles = map[claim.Role][]string{claim.RoleImplementer: {implementerOverlayFile}}
	}

	api := newIssueSandboxAPI()
	url := api.serve(t)
	stopController := api.runSuspensionOnly(t)
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	name := sandbox.SandboxName(token)
	prompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("You are the role.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Cleanups run last first, so each runtime, registered after the server, stops before it.
	buildCtx, stopBuild := context.WithCancel(context.Background())
	t.Cleanup(stopBuild)
	opts := issueSandboxOptions(t, firstLaunchStore{}, quietLogger())
	opts.BootTimeout, opts.TerminationGrace = 300*time.Millisecond, 100*time.Millisecond
	built(&opts)
	builder, err := sandbox.New(buildCtx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	spec := runtime.SpawnSpec{
		Claim: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue, Role: claim.RoleImplementer,
		Generation: 1, BootToken: "boot-implementer", Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
		Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main",
	}
	if _, err := builder.Spawn(buildCtx, spec); err == nil || !strings.Contains(err.Error(), "wait for its new pod") {
		t.Fatalf("the launch that builds the pod = %v, want it to set the Sandbox Running and wait out a pod the stand-in never made", err)
	}
	stopBuild()
	stopController()
	if mode := api.mode(name); mode != "Suspended" {
		t.Fatalf("the Sandbox %s after the failed launch is %s, want it Suspended with the template that launch wrote", name, mode)
	}
	api.editTemplateMetadata(t, name, func(metadata map[string]any) {
		annotations, _ := metadata["annotations"].(map[string]any)
		if _, recorded := annotations[settingsOverlaysAnnotation]; !recorded {
			t.Fatalf("the template the build wrote carries no %s annotation, so a template without it proves nothing; it carries %v", settingsOverlaysAnnotation, annotations)
		}
		delete(annotations, settingsOverlaysAnnotation)
	})
	podUID := api.runSandboxAgain(t, name, func(map[string]any) {})

	readCtx, stopRead := context.WithCancel(context.Background())
	t.Cleanup(stopRead)
	opts = issueSandboxOptions(t, firstLaunchStore{}, quietLogger())
	now(&opts)
	reader, err := sandbox.New(readCtx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(podUID, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: sandboxNamespace, Name: name, PodUID: podUID, Container: runtime.IssuePodContainer, Generation: 1},
	}
	var reasons runtime.DriftReasons
	if !testwait.Holds(testwait.Bounded(t, time.Minute, time.Second), testwait.Poll, func() bool {
		reasons, err = reader.PodDrift(readCtx, runtime.Known{Claim: token, Locator: &loc})
		return err == nil
	}) {
		t.Fatalf("PodDrift of pod %s: %v", podUID, err)
	}
	api.requireServed(t)
	for _, reason := range reasons {
		t.Logf("PodDrift under the deployment now, of kind %s (breaks %t): %s", reason.Kind, !reason.Kind.Drains(), reason.Text)
	}
	if len(reasons) == 0 {
		t.Fatal("the pod has drifted from nothing, so this test does not show that its drift opens no round")
	}
	if reasons.Breaks() {
		t.Errorf("PodDrift = %s, want no reason of a kind that breaks: no round opens over a pod for its overlays or for its missing record", reasons)
	}

	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.driftsBy(reasons...)
	rig.sweepsSettled(3)
	rig.wantNoRound("three sweeps over a pod with no overlays record whose overlays' mounts, volumes and list moved")

	api.mu.Lock()
	pod := api.objects["pods"][name]
	api.mu.Unlock()
	meta, _ := pod["metadata"].(map[string]any)
	if uid, _ := meta["uid"].(string); uid != podUID {
		t.Errorf("the API runs pod %q of the Sandbox %s, want the pod %s the build made", uid, name, podUID)
	}
}
