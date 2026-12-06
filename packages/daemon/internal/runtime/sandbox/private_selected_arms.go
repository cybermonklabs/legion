package sandbox

import (
	"context"
	"encoding/json"
	"path"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// selectedPrivateSpec checks the files of this launch's selected safe arms under the private
// pod block, not the public probe's mounts or the deployment's eligible arm inventory. A failed
// or incomplete probe withholds the whole arm and its instructions, never the ordinary launch.
func (r *Runtime) selectedPrivateSpec(ctx context.Context, spec runtime.SpawnSpec) (runtime.SpawnSpec, error) {
	if err := ctx.Err(); err != nil {
		return runtime.SpawnSpec{}, err
	}
	if cached, complete := r.cachedPrivateArms(spec); complete {
		return cached, nil
	}
	select {
	case r.privateArmTurn <- struct{}{}:
		defer func() { <-r.privateArmTurn }()
	case <-ctx.Done():
		return runtime.SpawnSpec{}, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return runtime.SpawnSpec{}, err
	}
	// The flight that held the turn may have classified these files meanwhile.
	if cached, complete := r.cachedPrivateArms(spec); complete {
		return cached, nil
	}
	unseen := r.unseenPrivateArms(spec.Variants)
	files, err := r.probeSelectedPrivateArms(ctx, spec, unseen)
	if err != nil {
		return runtime.SpawnSpec{}, err
	}
	if err := ctx.Err(); err != nil {
		return runtime.SpawnSpec{}, err
	}
	// Only the requested selected files can update either cache. An empty report merges
	// nothing into shared policy, while its attempted files remain privately unknown.
	var classified map[string]bool
	r.privateArmMu.Lock()
	for _, variant := range unseen {
		for _, file := range variant.ConfigFiles {
			shared, known := files[file]
			r.privateArmFiles[file] = known && !shared
			if known {
				if classified == nil {
					classified = make(map[string]bool)
				}
				classified[file] = shared
			}
		}
	}
	r.privateArmMu.Unlock()
	if len(classified) > 0 && r.recordOverlaySharedStore != nil {
		r.recordOverlaySharedStore(classified)
	}
	cached, _ := r.cachedPrivateArms(spec)
	return cached, nil
}

// unseenPrivateArms are the selected arms with files never attempted, each holding only those
// files. An arm one of whose files was already found unknown or shared is excluded unprobed.
func (r *Runtime) unseenPrivateArms(variants []runtime.Variant) []runtime.Variant {
	r.privateArmMu.RLock()
	defer r.privateArmMu.RUnlock()
	var unseen []runtime.Variant
	for _, variant := range variants {
		if slices.ContainsFunc(variant.ConfigFiles, func(file string) bool {
			safe, attempted := r.privateArmFiles[file]
			return attempted && !safe
		}) {
			continue
		}
		var files []string
		for _, file := range variant.ConfigFiles {
			if _, attempted := r.privateArmFiles[file]; !attempted {
				files = append(files, file)
			}
		}
		if len(files) > 0 {
			variant.ConfigFiles = files
			unseen = append(unseen, variant)
		}
	}
	return unseen
}

// cachedPrivateArms resolves a fully known selection under a read lock, independently of the
// probe turn. A previously unknown or shared file already settles its whole arm as excluded.
func (r *Runtime) cachedPrivateArms(spec runtime.SpawnSpec) (runtime.SpawnSpec, bool) {
	r.privateArmMu.RLock()
	defer r.privateArmMu.RUnlock()
	for _, variant := range spec.Variants {
		unseen, excluded := false, false
		for _, file := range variant.ConfigFiles {
			safe, attempted := r.privateArmFiles[file]
			if !attempted {
				unseen = true
			} else if !safe {
				excluded = true
				break
			}
		}
		if unseen && !excluded {
			return spec, false
		}
	}
	return privateArmsWhere(spec, func(variant runtime.Variant) bool {
		return !slices.ContainsFunc(variant.ConfigFiles, func(file string) bool { return !r.privateArmFiles[file] })
	}), true
}

// probeSelectedPrivateArms runs the boot probe prototype over unseen selected files under the
// private epoch read now. A readiness change cancels the probe and answers the placement wait,
// so nothing is cached and no verdict reaches the shared policy. A probe that ended in its epoch,
// passed or refused, answers what its report classified; a refusal classifies nothing.
func (r *Runtime) probeSelectedPrivateArms(ctx context.Context, spec runtime.SpawnSpec, unseen []runtime.Variant) (map[string]bool, error) {
	if r.privateArmProbe == nil {
		return nil, nil
	}
	name := SandboxName(spec.Claim)
	readiness, err := r.readiness(ctx)
	if err != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if r.wrongPlacement() {
			return nil, r.placementWait(spec, name, "the issue's Sandbox is in the placement its project has left")
		}
		return nil, r.placementWait(spec, name, "private placement readiness is unavailable before the launch probes its selected arms")
	}
	epoch := shimwire.LauncherStart{
		PublicReadiness:  readiness.PublicSince,
		PrivateReadiness: &shimwire.PrivateReadiness{State: string(readiness.State), ClosingSince: readiness.ClosingSince},
	}
	probe := *r.privateArmProbe
	probe.selectedVariants = unseen
	var report bootprobe.ImageReport
	probeCancelled := false
	probeErr := r.launchWithReadiness(ctx, epoch, func(probing context.Context) error {
		var err error
		report, err = r.ProbeImage(probing, probe)
		probeCancelled = probing.Err() != nil
		return err
	})
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if probeCancelled || r.startReadiness(epoch) != nil {
		return nil, r.placementWait(spec, name, "placement readiness changed while the launch probed its selected private arms")
	}
	if probeErr != nil {
		return nil, nil
	}
	return report.OverlaySharedStore, nil
}

// privateArmsWhere reuses the final-boundary filter and its exact instructions association.
// Privacy metadata is sparse and is joined by arm identity, never by a variant's slice index.
func privateArmsWhere(spec runtime.SpawnSpec, allowed func(runtime.Variant) bool) runtime.SpawnSpec {
	var metadata []runtime.VariantPrivacy
	for _, variant := range spec.Variants {
		if len(variant.ConfigFiles) == 0 || allowed(variant) {
			continue
		}
		if metadata == nil {
			metadata = slices.Clone(spec.VariantPrivacy)
		}
		for i, entry := range metadata {
			if entry.Experiment == variant.Experiment && entry.Name == variant.Name {
				metadata[i].Safe = false
			}
		}
	}
	if metadata == nil {
		return spec
	}
	spec.VariantPrivacy = metadata
	return privateExperimentSpec(spec)
}

// Like the pushed leak-check record, this lives on the Sandbox's own metadata and is bound
// to one pod. Recording an additional carried arm never changes the live pod's template.
const privateSelectedArmsAnnotation = "legion.dev/private-selected-arms"

type selectedPrivateArmsRecord struct {
	Pod      string            `json:"pod"`
	Variants []runtime.Variant `json:"variants"`
}

func recordedPrivateArms(raw, podUID string) ([]runtime.Variant, bool) {
	var record selectedPrivateArmsRecord
	if podUID == "" || json.Unmarshal([]byte(raw), &record) != nil || record.Pod != podUID {
		return nil, false
	}
	return record.Variants, true
}

func privateSelectedVariants(template, own, podUID string) []runtime.Variant {
	if variants, ok := recordedPrivateArms(own, podUID); ok {
		return variants
	}
	var record overlayRecord
	if json.Unmarshal([]byte(template), &record) != nil {
		return nil
	}
	return record.PrivateSelected
}

// A new private probe's verdict describes the current private mounts. It cannot certify a
// different source in a kept pod unless that pod already records a private probe of this file.
// It compares whole volume sources, so it reads stored templates, never a live pod the API
// server has defaulted; drift reads a live pod through movedOverlay instead.
func (r *Runtime) privateOverlayMatches(seen []corev1.VolumeMount, volumes []corev1.Volume, file string) bool {
	file = path.Clean(file)
	held, want := holderMount(seen, file), holderMount(r.pod.VolumeMounts, file)
	if held == nil || want == nil {
		return held == nil && want == nil
	}
	if held.Name != want.Name || held.MountPath != want.MountPath || held.SubPath != want.SubPath || held.SubPathExpr != want.SubPathExpr {
		return false
	}
	heldAt := slices.IndexFunc(volumes, func(volume corev1.Volume) bool { return volume.Name == held.Name })
	wantAt := slices.IndexFunc(r.pod.Volumes, func(volume corev1.Volume) bool { return volume.Name == want.Name })
	return heldAt >= 0 && wantAt >= 0 && equality.Semantic.DeepEqual(&volumes[heldAt].VolumeSource, &r.pod.Volumes[wantAt].VolumeSource)
}

func (r *Runtime) recordSelectedPrivateArms(ctx context.Context, s *sandbox, podUID string, l launch) error {
	if !r.privatePlacement || l.kept == nil {
		return nil
	}
	variants := privateSelectedVariants(s.Spec.PodTemplate.Metadata.Annotations[settingsOverlaysAnnotation], s.Annotations[privateSelectedArmsAnnotation], podUID)
	changed := false
	for _, variant := range l.kept.carried {
		if len(variant.ConfigFiles) == 0 || slices.ContainsFunc(variants, func(held runtime.Variant) bool {
			return held.Experiment == variant.Experiment && held.Name == variant.Name && slices.Equal(held.ConfigFiles, variant.ConfigFiles)
		}) {
			continue
		}
		variants = append(variants, variant)
		changed = true
	}
	if !changed {
		return nil
	}
	encoded, err := json.Marshal(selectedPrivateArmsRecord{Pod: podUID, Variants: variants})
	if err != nil {
		return err
	}
	_, err = r.annotate(ctx, s, map[string]*string{privateSelectedArmsAnnotation: new(string(encoded))})
	return err
}

func (r *Runtime) movedSelectedPrivateOverlays(pod *corev1.Pod, role claim.Role) (movedAddress, bool) {
	template, own := pod.Annotations[settingsOverlaysAnnotation], ""
	if r.sandboxes != nil {
		if s, err := r.storedObject(pod.Name); err == nil && s != nil && ownedBy(pod, s.GetUID()) {
			own, _, _ = unstructured.NestedString(s.Object, "metadata", "annotations", privateSelectedArmsAnnotation)
			if record, found, err := unstructured.NestedString(s.Object, "spec", "podTemplate", "metadata", "annotations", settingsOverlaysAnnotation); err == nil && found {
				template = record
			}
		}
	}
	seen, ok := roleMounts(pod.Spec, role)
	if !ok {
		return movedAddress{}, false
	}
	for _, variant := range privateSelectedVariants(template, own, string(pod.UID)) {
		for _, file := range variant.ConfigFiles {
			if held, want, moved := r.movedOverlay(seen, pod.Spec.Volumes, file); moved {
				return movedAddress{where: armOverlaysField(variant) + " " + file, held: held, handed: want}, true
			}
		}
	}
	return movedAddress{}, false
}
