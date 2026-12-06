package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	selectedFirstFile  = "/etc/legion-selected/first.yml"
	selectedSecondFile = "/etc/legion-selected/second.yml"
)

func selectedSafeVariants() []runtime.Variant {
	return []runtime.Variant{
		{Experiment: "model", Name: "first", ConfigFiles: []string{selectedFirstFile}, ConfigFilesField: "projects.LEGION.experiments.model.variants.first.config_files"},
		{Experiment: "model", Name: "second", ConfigFiles: []string{selectedSecondFile}, ConfigFilesField: "projects.LEGION.experiments.model.variants.second.config_files"},
	}
}

func selectedArmSpec(t *testing.T, variants ...runtime.Variant) runtime.SpawnSpec {
	t.Helper()
	spec := workerSpec(t)
	spec.Variants = variants
	for _, variant := range variants {
		file := filepath.Join(t.TempDir(), "instructions.md")
		if err := os.WriteFile(file, []byte("Selected instructions for "+variant.Experiment+"/"+variant.Name+".\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		spec.Prompt.VariantInstructionsPaths = append(spec.Prompt.VariantInstructionsPaths, file)
		if len(variant.ConfigFiles) > 0 {
			spec.VariantPrivacy = append(spec.VariantPrivacy, runtime.VariantPrivacy{
				Experiment: variant.Experiment, Name: variant.Name, InstructionsPath: file, Safe: true,
			})
		}
	}
	// Metadata deliberately has a different order and no fileless entries.
	slices.Reverse(spec.VariantPrivacy)
	return spec
}

func selectedPrivateOptions(t *testing.T, o *Options) *placementStateReader {
	t.Helper()
	o.ExperimentVariants = selectedSafeVariants()
	*o = PrivateOptions(*o, testNamespace, Pod{
		Env:          map[string]string{"PRIVATE_ONLY": "yes"},
		Volumes:      []corev1.Volume{configMapVolume("selected", "legion-selected", false)},
		VolumeMounts: []corev1.VolumeMount{{Name: "selected", MountPath: "/etc/legion-selected", ReadOnly: true}},
	})
	probe := probeOptionsToDeadline(t)
	o.PrivateArmProbe = &probe
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	reader := &placementStateReader{state: dispatch.Privacy{
		State: dispatch.PrivacyClosing, ClosingSince: &since,
		Confirmations: []dispatch.PrivacyConfirmation{{Stopper: "store-fence", ClosingSince: since, ConfirmedAt: since}},
	}}
	o.Privacy = privacy.New(testProject, reader, privacy.Options{})
	o.Privacy.SetPrivatePlacement(true)
	o.Privacy.Refresh(context.Background())
	o.PlacementLock = &sync.RWMutex{}
	return reader
}

func selectedPrivateVerdict(r *Runtime, file string) (safe, attempted bool) {
	r.privateArmMu.RLock()
	defer r.privateArmMu.RUnlock()
	safe, attempted = r.privateArmFiles[file]
	return safe, attempted
}

func selectedProbeTemplates(t *testing.T, g *probeRig) []podTemplate {
	t.Helper()
	var templates []podTemplate
	for _, action := range g.dyn.Actions() {
		if !action.Matches("create", "sandboxes") {
			continue
		}
		object := action.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured)
		if object.GetLabels()[labelProbe] == "" {
			continue
		}
		s, err := decodeSandbox(object)
		if err != nil {
			t.Fatal(err)
		}
		templates = append(templates, s.Spec.PodTemplate)
	}
	return templates
}

func selectedRecord(t *testing.T, annotations map[string]string) overlayRecord {
	t.Helper()
	var record overlayRecord
	if err := json.Unmarshal([]byte(annotations[settingsOverlaysAnnotation]), &record); err != nil {
		t.Fatal(err)
	}
	return record
}

func TestSelectedPrivateArmsProbeAndRecordOnlyTheSelectedSafeArm(t *testing.T) {
	t.Parallel()
	variants := selectedSafeVariants()
	classified := map[string]bool{"/previous-public.yml": true}
	g := newProbeRig(t, nil, withOptions(func(o *Options) {
		selectedPrivateOptions(t, o)
		o.RecordOverlaySharedStore = func(files map[string]bool) { maps.Copy(classified, files) }
	})).succeeds(bootprobe.OverlaySharedStoreLine(map[string]bool{
		selectedFirstFile: false, selectedSecondFile: false,
	}) + "\n" + okLine(3))
	public := selectedArmSpec(t, variants[0])
	private, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(public))
	if err != nil || !reflect.DeepEqual(private.Variants, public.Variants) {
		t.Fatalf("selected private spec = %+v, %v, want the selected first arm", private.Variants, err)
	}
	if !reflect.DeepEqual(public.VariantPrivacy, private.VariantPrivacy) || !reflect.DeepEqual(public.Prompt.VariantInstructionsPaths, private.Prompt.VariantInstructionsPaths) {
		t.Fatal("certifying the selected safe arm changed its instructions or metadata")
	}
	if len(g.r.experimentVariants) != 0 || len(g.r.variantFiles) != 0 {
		t.Fatal("the private runtime retained the eligible public arm inventory")
	}
	if !reflect.DeepEqual(classified, map[string]bool{"/previous-public.yml": true, selectedFirstFile: false}) {
		t.Fatalf("selected report broadened or erased shared policy: %v", classified)
	}
	if _, attempted := selectedPrivateVerdict(g.r, selectedSecondFile); attempted {
		t.Fatal("an unselected arm's unsolicited report certified its file")
	}
	templates := selectedProbeTemplates(t, g)
	if len(templates) != 1 {
		t.Fatalf("created %d probe pods, want one", len(templates))
	}
	command := strings.Join(containerNamed(t, templates[0].Spec, probeContainer).Command, " ")
	if !strings.Contains(command, bootprobe.RoleConfigFilesFlag) || !strings.Contains(command, selectedFirstFile) || strings.Contains(command, selectedSecondFile) {
		t.Fatalf("selected probe command = %s", command)
	}
	probe := containerNamed(t, templates[0].Spec, probeContainer)
	baseline := g.r.probeManifest("baseline", *g.r.privateArmProbe, time.Time{}).Spec.PodTemplate.Spec
	if !reflect.DeepEqual(probe.VolumeMounts, containerNamed(t, baseline, probeContainer).VolumeMounts) {
		t.Fatalf("selected probe added mounts beyond its existing scratch and private pod block: %+v", probe.VolumeMounts)
	}
	if !reflect.DeepEqual(templates[0].Spec.Volumes, baseline.Volumes) {
		t.Fatalf("selected probe added volumes: %+v", templates[0].Spec.Volumes)
	}
	l := launchOf(t, g.r, private)
	template := g.r.podTemplate(l)
	record := selectedRecord(t, template.Metadata.Annotations)
	if !reflect.DeepEqual(record.Arms, []string{selectedFirstFile}) || !reflect.DeepEqual(record.PrivateSelected, []runtime.Variant{variants[0]}) {
		t.Fatalf("private pod recorded %+v, want only the selected first arm", record)
	}
	without := private
	without.Variants = nil
	if want := g.r.podTemplate(launchOf(t, g.r, without)).Spec; !reflect.DeepEqual(template.Spec, want) {
		t.Fatal("selecting the safe arm changed the private pod or added a mount")
	}
	s := &sandbox{Spec: sandboxSpec{PodTemplate: template}}
	seen, ok := roleMounts(template.Spec, private.Role)
	if !ok || g.r.overlayHolding(seen, template.Spec.Volumes, selectedFirstFile).hold != overlayUnseen {
		t.Fatal("the fixture does not exercise a whole ConfigMap whose files the template cannot show")
	}
	kept, readable := g.r.keptBy(s, "pod-one", l)
	if !readable || !reflect.DeepEqual(kept.told, []string{selectedFirstFile}) || !reflect.DeepEqual(kept.carried, private.Variants) {
		t.Fatalf("kept private role lost its selected safe whole-ConfigMap overlay: %+v, readable=%v", kept, readable)
	}
	if _, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(public)); err != nil || g.creates.Load() != 1 {
		t.Fatalf("a second role reprobed an already classified file: creates=%d, error=%v", g.creates.Load(), err)
	}
	// Selecting the other eligible arm later probes that file, not the first or the whole list.
	second := selectedArmSpec(t, variants[1])
	if got, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(second)); err != nil || !reflect.DeepEqual(got.Variants, second.Variants) {
		t.Fatalf("second selected arm = %+v, %v", got.Variants, err)
	}
	templates = selectedProbeTemplates(t, g)
	if len(templates) != 2 {
		t.Fatalf("created %d probe pods after a new selected file, want two", len(templates))
	}
	command = strings.Join(containerNamed(t, templates[1].Spec, probeContainer).Command, " ")
	if !strings.Contains(command, selectedSecondFile) || strings.Contains(command, selectedFirstFile) {
		t.Fatalf("the second selected probe broadened its read: %s", command)
	}
	if want := selectedRecord(t, g.r.podTemplate(launchOf(t, g.r, second)).Metadata.Annotations).Arms; !reflect.DeepEqual(want, []string{selectedSecondFile}) {
		t.Fatalf("a later private pod inherited another launch's selected inventory: %q", want)
	}
}

func TestSelectedPrivateArmsWithholdFailedMissingAndSharedVerdicts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		report     string
		failed     bool
		prototype  bool
		classifies bool
	}{
		{name: "missing report", prototype: true},
		{name: "empty report", prototype: true, report: bootprobe.OverlaySharedStoreLine(nil)},
		{name: "malformed report", prototype: true, report: `probe-image: overlay-shared-store={`},
		{name: "unknown boolean", prototype: true, report: `probe-image: overlay-shared-store={"` + selectedFirstFile + `":null}`},
		{name: "partial arm", prototype: true, classifies: true, report: bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false})},
		{name: "shared file", prototype: true, classifies: true, report: bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false, selectedSecondFile: true})},
		{name: "failed probe with safe report", prototype: true, failed: true, report: bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false, selectedSecondFile: false})},
		{name: "no private prototype"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			classified := map[string]bool{"/previous-public.yml": true}
			reports := 0
			g := newProbeRig(t, nil, withOptions(func(o *Options) {
				selectedPrivateOptions(t, o)
				if !tc.prototype {
					o.PrivateArmProbe = nil
				}
				o.RecordOverlaySharedStore = func(files map[string]bool) {
					reports++
					maps.Copy(classified, files)
				}
			}))
			if tc.failed {
				g.fails(tc.report + "\n" + okLine(3))
			} else {
				g.succeeds(tc.report + "\n" + okLine(3))
			}
			arm := selectedSafeVariants()[0]
			arm.ConfigFiles = []string{selectedFirstFile, selectedSecondFile}
			instructionsOnly := runtime.Variant{Experiment: "instructions", Name: "only"}
			public := selectedArmSpec(t, instructionsOnly, arm)
			private, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(public))
			if err != nil || !reflect.DeepEqual(private.Variants, []runtime.Variant{instructionsOnly}) {
				t.Fatalf("uncertified private arm = %+v, %v", private.Variants, err)
			}
			if !reflect.DeepEqual(private.Prompt.VariantInstructionsPaths, public.Prompt.VariantInstructionsPaths[:1]) {
				t.Fatalf("uncertified arm instructions survived or fileless instructions disappeared: %q", private.Prompt.VariantInstructionsPaths)
			}
			if len(public.Variants) != 2 || len(public.Prompt.VariantInstructionsPaths) != 2 || !public.VariantPrivacy[0].Safe {
				t.Fatal("private filtering mutated the public selection or its metadata")
			}
			if !classified["/previous-public.yml"] || (tc.failed && len(classified) != 1) {
				t.Fatalf("an empty or failed private report erased or certified shared policy: %v", classified)
			}
			wantReports := 0
			if tc.classifies {
				wantReports = 1
			}
			if reports != wantReports {
				t.Fatalf("shared policy received %d reports, want %d explicit successful reports", reports, wantReports)
			}
			// A later positive log cannot retroactively certify a failed or unknown attempt.
			before := g.creates.Load()
			g.succeeds(bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false, selectedSecondFile: false}) + "\n" + okLine(3))
			again, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(public))
			if err != nil || len(again.Variants) != 1 || g.creates.Load() != before {
				t.Fatalf("an unknown selected file was reprobed or certified: %+v, %v, creates=%d (was %d)", again.Variants, err, g.creates.Load(), before)
			}
			if err := os.Remove(public.Prompt.VariantInstructionsPaths[1]); err != nil {
				t.Fatal(err)
			}
			if _, err := g.r.prepare(private); err != nil {
				t.Fatalf("prepare read the instructions of an excluded arm: %v", err)
			}
		})
	}
}

func TestSelectedPrivateArmsKeepInstructionsOnlyAndRejectCancelledLaunches(t *testing.T) {
	t.Parallel()
	g := newProbeRig(t, nil, withOptions(func(o *Options) {
		selectedPrivateOptions(t, o)
		o.PrivateArmProbe = nil
	}))
	fileless := selectedArmSpec(t, runtime.Variant{Experiment: "instructions", Name: "only"})
	got, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(fileless))
	if err != nil || !reflect.DeepEqual(got.Variants, fileless.Variants) || !reflect.DeepEqual(got.Prompt.VariantInstructionsPaths, fileless.Prompt.VariantInstructionsPaths) || g.creates.Load() != 0 {
		t.Fatalf("instructions-only arm needed a probe or changed: %+v, %v", got, err)
	}
	ctx, cancel := context.WithCancel(g.ctx)
	cancel()
	if _, err := g.r.Spawn(ctx, selectedArmSpec(t, selectedSafeVariants()[0])); !errors.Is(err, context.Canceled) || g.creates.Load() != 0 {
		t.Fatalf("cancelled private selection launched work: error=%v, creates=%d", err, g.creates.Load())
	}
}

func TestSelectedPrivateArmDriftReadsSelectedRecordsNotEligibleInventory(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	selectedPrivateOptions(t, &opts)
	before, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	selected := selectedArmSpec(t, selectedSafeVariants()[0])
	template := before.podTemplate(launchOf(t, before, selected))
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: "selected-pod", UID: "pod-one", Labels: template.Metadata.Labels, Annotations: template.Metadata.Annotations,
	}, Spec: template.Spec}
	if moved, ok := before.movedSelectedPrivateOverlays(pod, selected.Role); ok {
		t.Fatalf("unchanged private selected file drifted: %+v", moved)
	}
	changed := testOptions()
	selectedPrivateOptions(t, &changed)
	changed.Pod.Volumes[0].ConfigMap.Name = "legion-selected-next"
	after, err := configure(changed)
	if err != nil {
		t.Fatal(err)
	}
	facets := after.driftedFacets(pod, selected.Role, false)
	if !slices.ContainsFunc(facets, func(facet driftedFacet) bool {
		return facet.kind == runtime.DriftRoleOverlays && strings.HasSuffix(facet.moved.where, " "+selectedFirstFile)
	}) {
		t.Fatalf("private drift ignored its selected file: %+v", facets)
	}
	if strings.Contains(template.Metadata.Annotations[settingsOverlaysAnnotation], selectedSecondFile) {
		t.Fatal("the private record broadened to an unselected eligible file")
	}
}

func TestSelectedPrivateArmsBindKeptRecordsToThePodAndItsActualSources(t *testing.T) {
	t.Parallel()
	variants := selectedSafeVariants()
	options := func(o *Options) {
		selectedPrivateOptions(t, o)
		mountOverlay(o, "second-selected", selectedSecondFile, "second.yml")
	}
	opts := testOptions()
	options(&opts)
	before, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	first := selectedArmSpec(t, variants[0])
	template := before.podTemplate(launchOf(t, before, first))
	s := &sandbox{
		TypeMeta:   metav1.TypeMeta{APIVersion: sandboxGVR.GroupVersion().String(), Kind: "Sandbox"},
		ObjectMeta: metav1.ObjectMeta{Name: SandboxName(first.Claim), Namespace: testNamespace, UID: "sandbox-one", ResourceVersion: "1", Generation: 1, Labels: template.Metadata.Labels},
		Spec:       sandboxSpec{OperatingMode: modeSuspended, PodTemplate: template},
	}
	object, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	g := newProbeRig(t, []k8sruntime.Object{object}, withOptions(options)).succeeds(
		bootprobe.OverlaySharedStoreLine(map[string]bool{selectedSecondFile: false}) + "\n" + okLine(3))
	second, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(selectedArmSpec(t, variants[1])))
	if err != nil || len(second.Variants) != 1 {
		t.Fatalf("selected second arm = %+v, %v", second.Variants, err)
	}
	l := launchOf(t, g.r, second)
	kept, readable := g.r.keptBy(s, "pod-one", l)
	if !readable || !reflect.DeepEqual(kept.carried, second.Variants) {
		t.Fatalf("the kept template's explicit file was not carried: %+v", kept)
	}
	l.kept = &kept
	if err := g.r.recordSelectedPrivateArms(g.ctx, s, "pod-one", l); err != nil {
		t.Fatal(err)
	}
	stored := g.sandbox(s.Name)
	if !reflect.DeepEqual(stored.Spec.PodTemplate, template) || stored.Generation != s.Generation {
		t.Fatal("recording a selected arm changed the kept pod's template or Sandbox generation")
	}
	if selected := privateSelectedVariants(template.Metadata.Annotations[settingsOverlaysAnnotation], stored.Annotations[privateSelectedArmsAnnotation], "pod-one"); !reflect.DeepEqual(selected, variants) {
		t.Fatalf("kept record = %+v, want the two arms actually selected in this pod", selected)
	}
	if selected := privateSelectedVariants(template.Metadata.Annotations[settingsOverlaysAnnotation], stored.Annotations[privateSelectedArmsAnnotation], "pod-two"); !reflect.DeepEqual(selected, variants[:1]) {
		t.Fatalf("a replacement pod inherited its predecessor's selected file proof: %+v", selected)
	}
	keptAgain, readable := g.r.keptBy(stored, "pod-one", l)
	if !readable || !reflect.DeepEqual(keptAgain.carried, second.Variants) {
		t.Fatalf("kept role did not read its pod-bound selected record: %+v", keptAgain)
	}
	// The current private probe read another source. It cannot certify the kept pod's file
	// unless that exact pod already records carrying the selected safe arm from its own source.
	changed := testOptions()
	options(&changed)
	changed.Pod.Volumes[1].ConfigMap.Name = "legion-second-next"
	after, err := configure(changed)
	if err != nil {
		t.Fatal(err)
	}
	unrecorded, _ := after.keptBy(s, "pod-one", launchOf(t, after, second))
	if len(unrecorded.carried) != 0 || slices.Contains(unrecorded.told, selectedSecondFile) {
		t.Fatalf("a new private source certified a different kept source: %+v", unrecorded)
	}
	recorded, _ := after.keptBy(stored, "pod-one", launchOf(t, after, second))
	if !reflect.DeepEqual(recorded.carried, second.Variants) {
		t.Fatalf("a pod lost its own earlier selected safe source: %+v", recorded)
	}
	g.eventually("the runtime to see the pod-bound selected record", func() bool {
		held, err := g.r.storedSandbox(s.Name)
		return err == nil && held != nil && held.Annotations[privateSelectedArmsAnnotation] == stored.Annotations[privateSelectedArmsAnnotation]
	})
	after.sandboxes = g.r.sandboxes
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
		Name: s.Name, UID: types.UID("pod-one"),
		OwnerReferences: []metav1.OwnerReference{{UID: s.UID, Controller: new(true)}},
	}, Spec: template.Spec}
	if moved, ok := after.movedSelectedPrivateOverlays(pod, second.Role); !ok || !strings.HasSuffix(moved.where, " "+selectedSecondFile) {
		t.Fatalf("private drift ignored a later carried selected file: %+v, moved=%v", moved, ok)
	}
	pod.UID = "pod-two"
	if moved, ok := after.movedSelectedPrivateOverlays(pod, second.Role); ok {
		t.Fatalf("replacement pod drift used stale selected proof: %+v", moved)
	}
}

func TestSelectedPrivateProbeOverrideLeavesPublicInventoryAndRecordUnchanged(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.ExperimentVariants = selectedSafeVariants()
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	probe := probeOptions(t)
	public := r.probeManifest("public-probe", probe, time.Time{}).Spec.PodTemplate.Spec
	publicCommand := strings.Join(containerNamed(t, public, probeContainer).Command, " ")
	if !strings.Contains(publicCommand, selectedFirstFile) || !strings.Contains(publicCommand, selectedSecondFile) {
		t.Fatalf("public probe lost declared arms: %s", publicCommand)
	}
	probe.selectedVariants = opts.ExperimentVariants[:1]
	selected := r.probeManifest("selected-probe", probe, time.Time{}).Spec.PodTemplate.Spec
	selectedCommand := strings.Join(containerNamed(t, selected, probeContainer).Command, " ")
	if !strings.Contains(selectedCommand, selectedFirstFile) || strings.Contains(selectedCommand, selectedSecondFile) {
		t.Fatalf("selected probe ignored its selected override: %s", selectedCommand)
	}
	probe.selectedVariants = []runtime.Variant{}
	empty := r.probeManifest("empty-probe", probe, time.Time{}).Spec.PodTemplate.Spec
	if strings.Contains(strings.Join(containerNamed(t, empty, probeContainer).Command, " "), "legion-selected/") {
		t.Fatal("an empty explicit selection restored the eligible inventory")
	}
	template := r.podTemplate(launchOf(t, r, selectedArmSpec(t, opts.ExperimentVariants[0])))
	record := selectedRecord(t, template.Metadata.Annotations)
	if !reflect.DeepEqual(record.Arms, []string{selectedFirstFile, selectedSecondFile}) || len(record.PrivateSelected) != 0 || strings.Contains(template.Metadata.Annotations[settingsOverlaysAnnotation], "private_selected") {
		t.Fatalf("public record changed from its full declared inventory: %+v", record)
	}
}

func TestSelectedPrivateArmsSerializeConcurrentChecksWithoutMutatingPublicMetadata(t *testing.T) {
	t.Parallel()
	for _, shared := range []bool{false, true} {
		name := "safe"
		if shared {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newProbeRig(t, nil, withOptions(func(o *Options) { selectedPrivateOptions(t, o) })).succeeds(
				bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: shared}) + "\n" + okLine(3))
			public := selectedArmSpec(t, selectedSafeVariants()[0])
			type answer struct {
				spec runtime.SpawnSpec
				err  error
			}
			results := make(chan answer, 2)
			for range 2 {
				go func() {
					spec, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(public))
					results <- answer{spec: spec, err: err}
				}()
			}
			want := 1
			if shared {
				want = 0
			}
			for range 2 {
				got := testwait.Receive(t, "both concurrent selected-private-arm checks", results)
				if got.err != nil || len(got.spec.Variants) != want || len(got.spec.Prompt.VariantInstructionsPaths) != want {
					t.Fatalf("concurrent selected verdict = %+v, %v", got.spec, got.err)
				}
			}
			if g.creates.Load() != 1 || !public.VariantPrivacy[0].Safe || len(public.Variants) != 1 || len(public.Prompt.VariantInstructionsPaths) != 1 {
				t.Fatalf("concurrent checks reprobed a file or mutated the public snapshot: creates=%d, spec=%+v", g.creates.Load(), public)
			}
		})
	}
}

func TestSelectedPrivateArmsNeverProbePublicSharedOrUnknownSelections(t *testing.T) {
	t.Parallel()
	g := newProbeRig(t, nil, withOptions(func(o *Options) { selectedPrivateOptions(t, o) })).succeeds(
		bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false}) + "\n" + okLine(3))
	safe := selectedSafeVariants()[0]
	shared := runtime.Variant{Experiment: "shared", Name: "on", ConfigFiles: []string{"/public-only/shared.yml"}}
	unknown := runtime.Variant{Experiment: "unknown", Name: "on", ConfigFiles: []string{"/public-only/unknown.yml"}}
	fileless := runtime.Variant{Experiment: "instructions", Name: "only"}
	public := selectedArmSpec(t, fileless, shared, safe, unknown)
	for i := range public.VariantPrivacy {
		entry := &public.VariantPrivacy[i]
		entry.Safe = entry.Experiment == safe.Experiment
	}
	filtered, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(public))
	if err != nil || !reflect.DeepEqual(filtered.Variants, []runtime.Variant{fileless, safe}) {
		t.Fatalf("private selection kept a shared or unknown arm: %+v, %v", filtered.Variants, err)
	}
	wantInstructions := []string{public.Prompt.VariantInstructionsPaths[0], public.Prompt.VariantInstructionsPaths[2]}
	if !reflect.DeepEqual(filtered.Prompt.VariantInstructionsPaths, wantInstructions) {
		t.Fatalf("private selected instructions = %q, want %q", filtered.Prompt.VariantInstructionsPaths, wantInstructions)
	}
	templates := selectedProbeTemplates(t, g)
	if len(templates) != 1 {
		t.Fatalf("created %d probes, want one for the selected safe arm", len(templates))
	}
	command := strings.Join(containerNamed(t, templates[0].Spec, probeContainer).Command, " ")
	if !strings.Contains(command, selectedFirstFile) || strings.Contains(command, "/public-only/") || strings.Contains(command, selectedSecondFile) {
		t.Fatalf("private selected probe read unsafe, unknown or unselected files: %s", command)
	}
}

func TestSelectedPrivateArmsCompareTheWholeKeptVolumeSource(t *testing.T) {
	t.Parallel()
	seen := []corev1.VolumeMount{{Name: "selected", MountPath: selectedFirstFile, ReadOnly: true}}
	held := []corev1.Volume{{Name: "selected", VolumeSource: corev1.VolumeSource{
		HostPath: &corev1.HostPathVolumeSource{Path: "/old-source/first.yml", Type: new(corev1.HostPathFile)},
	}}}
	r := &Runtime{pod: Pod{VolumeMounts: seen, Volumes: held}}
	if !r.privateOverlayMatches(seen, held, selectedFirstFile) {
		t.Fatal("the same mounted source did not match")
	}
	r.pod.Volumes = []corev1.Volume{{Name: "selected", VolumeSource: corev1.VolumeSource{
		HostPath: &corev1.HostPathVolumeSource{Path: "/new-source/first.yml", Type: new(corev1.HostPathFile)},
	}}}
	if r.privateOverlayMatches(seen, held, selectedFirstFile) {
		t.Fatal("equal volume names certified different host files")
	}
	if answer := r.overlayHolding(seen, held, selectedFirstFile); answer.hold != overlayHeld {
		t.Fatalf("the fixture does not exercise a file the kept template can otherwise show: %+v", answer)
	}
}

func TestSelectedPrivateArmsCancelInFlightProbesWithoutPoisoningTheCache(t *testing.T) {
	t.Parallel()
	for _, privacyReturn := range []bool{true, false} {
		name := "privacy return"
		if !privacyReturn {
			name = "parent cancellation"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var reader *placementStateReader
			var reports atomic.Int32
			g := newProbeRig(t, nil, withOptions(func(o *Options) {
				reader = selectedPrivateOptions(t, o)
				o.RecordOverlaySharedStore = func(map[string]bool) { reports.Add(1) }
			}))
			spec := selectedArmSpec(t, selectedSafeVariants()[0])
			ctx, cancel := context.WithCancel(g.ctx)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				_, err := g.r.selectedPrivateSpec(ctx, privateSpec(spec))
				result <- err
			}()
			g.eventually("the selected private probe to be pending", func() bool {
				return g.creates.Load() == 1 && len(g.probePods()) == 1
			})
			reader.mu.Lock()
			closing := reader.state
			if privacyReturn {
				reader.state = dispatch.Privacy{State: dispatch.PrivacyPublic}
			}
			reader.mu.Unlock()
			want := error(context.Canceled)
			if privacyReturn {
				g.r.privacy.Refresh(g.ctx)
				want = runtime.ErrAwaitingPodRound
			} else {
				cancel()
			}
			if err := testwait.Receive(t, "the readiness-cancelled private probe", result); !errors.Is(err, want) {
				t.Fatalf("in-flight selected probe = %v, want %v", err, want)
			}
			g.eventually("the cancelled private probe and its Sandbox to be removed", func() bool {
				return g.sandbox(probeSandboxName) == nil && len(g.probePods()) == 0
			})
			if safe, attempted := selectedPrivateVerdict(g.r, selectedFirstFile); safe || attempted || reports.Load() != 0 {
				t.Fatalf("cancelled probe changed its cache or report sink: safe=%v attempted=%v reports=%d", safe, attempted, reports.Load())
			}
			if privacyReturn {
				reader.mu.Lock()
				reader.state = closing
				reader.mu.Unlock()
				g.r.privacy.Refresh(g.ctx)
			}
			g.succeeds(bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false}) + "\n" + okLine(3))
			retried, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(spec))
			if err != nil || !reflect.DeepEqual(retried.Variants, spec.Variants) || g.creates.Load() != 2 || reports.Load() != 1 {
				t.Fatalf("valid private retry = %+v, %v; creates=%d reports=%d", retried.Variants, err, g.creates.Load(), reports.Load())
			}
			if safe, attempted := selectedPrivateVerdict(g.r, selectedFirstFile); !safe || !attempted {
				t.Fatalf("valid private retry did not certify its selected file: safe=%v attempted=%v", safe, attempted)
			}
		})
	}
}

func TestSelectedPrivateArmsResolveCachedSelectionsDuringAnUnrelatedProbe(t *testing.T) {
	t.Parallel()
	g := newProbeRig(t, nil, withOptions(func(o *Options) { selectedPrivateOptions(t, o) })).succeeds(
		bootprobe.OverlaySharedStoreLine(map[string]bool{selectedFirstFile: false}) + "\n" + okLine(3))
	first := selectedArmSpec(t, selectedSafeVariants()[0])
	if got, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(first)); err != nil || !reflect.DeepEqual(got.Variants, first.Variants) {
		t.Fatalf("initial selected arm = %+v, %v", got.Variants, err)
	}
	g.with(func() { g.finish = nil })
	second := selectedArmSpec(t, selectedSafeVariants()[1])
	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	pending := make(chan error, 1)
	go func() {
		_, err := g.r.selectedPrivateSpec(ctx, privateSpec(second))
		pending <- err
	}()
	g.eventually("the unrelated selected file's probe to be pending", func() bool {
		return g.creates.Load() == 2 && len(g.probePods()) == 1
	})
	type answer struct {
		spec runtime.SpawnSpec
		err  error
	}
	cached := make(chan answer, 1)
	go func() {
		spec, err := g.r.selectedPrivateSpec(g.ctx, privateSpec(first))
		cached <- answer{spec: spec, err: err}
	}()
	got := testwait.Receive(t, "the cached selection while the unrelated probe stays pending", cached)
	if got.err != nil || !reflect.DeepEqual(got.spec.Variants, first.Variants) || g.creates.Load() != 2 {
		t.Fatalf("cached arm waited for or reprobed beside an unrelated file: %+v, %v; creates=%d", got.spec.Variants, got.err, g.creates.Load())
	}
	cancel()
	if err := testwait.Receive(t, "the unrelated probe's cancellation", pending); !errors.Is(err, context.Canceled) {
		t.Fatalf("unrelated probe = %v, want parent cancellation", err)
	}
	if _, attempted := selectedPrivateVerdict(g.r, selectedSecondFile); attempted {
		t.Fatal("the cancelled unrelated probe poisoned its cache")
	}
}

func TestSelectedPrivateArmDriftIgnoresDefaultedVolumeModes(t *testing.T) {
	t.Parallel()
	for name, volume := range map[string]corev1.Volume{
		"ConfigMap": configMapVolume("selected", "legion-selected", false),
		"Secret":    secretVolume("selected", "legion-selected", false),
		"projected sources": projectedVolume("selected",
			corev1.VolumeProjection{ConfigMap: &corev1.ConfigMapProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "legion-selected"}}},
			corev1.VolumeProjection{Secret: &corev1.SecretProjection{LocalObjectReference: corev1.LocalObjectReference{Name: "legion-selected"}}}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := testOptions()
			selectedPrivateOptions(t, &opts)
			opts.Pod.Volumes = []corev1.Volume{volume}
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			spec := selectedArmSpec(t, selectedSafeVariants()[0])
			template := r.podTemplate(launchOf(t, r, spec))
			pod := (&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
				Name: "selected-pod", UID: "pod-one", Annotations: template.Metadata.Annotations,
			}, Spec: template.Spec}).DeepCopy()
			for i := range pod.Spec.Volumes {
				held := &pod.Spec.Volumes[i]
				if held.Name != "selected" {
					continue
				}
				switch {
				case held.ConfigMap != nil:
					held.ConfigMap.DefaultMode = new(int32(0o644))
				case held.Secret != nil:
					held.Secret.DefaultMode = new(int32(0o644))
				case held.Projected != nil:
					held.Projected.DefaultMode = new(int32(0o644))
				}
			}
			seen, readable := roleMounts(pod.Spec, spec.Role)
			if !readable || r.privateOverlayMatches(seen, pod.Spec.Volumes, selectedFirstFile) {
				t.Fatal("the fixture does not exercise live-pod defaulting against an undefaulted stored source")
			}
			if moved, ok := r.movedSelectedPrivateOverlays(pod, spec.Role); ok {
				t.Fatalf("defaulted volume mode caused false selected-private drift: %+v", moved)
			}
		})
	}
}
