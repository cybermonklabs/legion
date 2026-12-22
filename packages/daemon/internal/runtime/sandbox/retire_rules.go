package sandbox

import (
	"context"
	"fmt"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

const (
	projectRulesVolume = "project-rules"
	projectRulesKey    = "rules.md"
	projectRulesPath   = "/.omp/profiles/legion/agent/RULES.md"
	podSpecPatchPath   = "/spec/podTemplate/spec"
)

// projectRulesCandidate only selects informer objects worth reading from the API. A volume on
// its own, or an alternate source, still needs the fresh read and strict shape check.
func projectRulesCandidate(u *unstructured.Unstructured, target string) bool {
	value, _, _ := unstructured.NestedFieldNoCopy(u.Object, "spec", "podTemplate", "spec", "volumes")
	volumes, _ := value.([]any)
	for _, value := range volumes {
		volume, _ := value.(map[string]any)
		if volume["name"] == projectRulesVolume {
			return true
		}
		if references, _ := alternateRulesSource(volume, target); references {
			return true
		}
	}
	return false
}

// Run only after the ordinary sweep. The entire optional pass has one short budget, and a
// refusal or timeout must not turn a successful orphan reconciliation into a boot failure.
func (r *Runtime) retireProjectRulesTemplates(ctx context.Context, candidates []*unstructured.Unstructured) {
	maintenance, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	for _, u := range candidates {
		if maintenance.Err() != nil {
			break
		}
		if err := r.retireProjectRules(maintenance, u); err != nil && ctx.Err() == nil {
			r.log.Warn("sandbox runtime: could not retire the project rules projection", "sandbox", u.GetName(), "error", err)
		}
	}
}

// retireProjectRules changes the stored template, not the Pod that is already using it.
func (r *Runtime) retireProjectRules(ctx context.Context, seen *unstructured.Unstructured) error {
	labels := seen.GetLabels()
	kind, err := podKindOf(labels)
	if err != nil || labels[labelProject] != r.project || seen.GetUID() == "" {
		return nil
	}
	name := seen.GetName()
	// A busy launch can finish before the next sweep. Do not hold up other reconciliation.
	unlock, ok := r.tryLockPod(name)
	if !ok {
		return nil
	}
	defer unlock()

	live, err := r.sandboxClient().Get(ctx, name, metav1.GetOptions{})
	if err != nil && fault.Kubernetes(fault.KubeSandboxGet, err).Class == fault.Gone {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read current template: %w", err)
	}
	labels = live.GetLabels()
	liveKind, err := podKindOf(labels)
	if err != nil || liveKind != kind || labels[labelProject] != r.project || labels[labelProbe] != "" || labels[labelCache] != "" ||
		live.GetKind() != "Sandbox" || live.GetNamespace() != r.namespace || live.GetName() != name ||
		live.GetUID() != seen.GetUID() || live.GetDeletionTimestamp() != nil {
		return nil
	}
	ops, err := projectRulesRemovals(live, r.retireProjectRulesConfigMap)
	if err != nil || len(ops) == 0 {
		return err
	}
	version := live.GetResourceVersion()
	if version == "" {
		return fmt.Errorf("current template has no resourceVersion")
	}
	// The launch turn covers this daemon's writes. The patch tests both UID (patch) and
	// resourceVersion to cover a replacement or any other writer changing the array indices.
	ops = slices.Insert(ops, 0, jsonPatchOp{Op: "test", Path: "/metadata/resourceVersion", Value: version})
	if err := ctx.Err(); err != nil {
		return err
	}
	s := sandbox{ObjectMeta: metav1.ObjectMeta{Name: name, UID: live.GetUID()}}
	if _, err := r.patch(ctx, &s, ops...); err != nil {
		return fmt.Errorf("patch current template: %w", err)
	}
	return nil
}

// projectRulesRemovals works on the stored arrays directly. A typed PodSpec round-trip would
// discard unrecognized fields; a whole-array replacement would write nodes we do not own.
func projectRulesRemovals(u *unstructured.Unstructured, target string) ([]jsonPatchOp, error) {
	value, found, err := unstructured.NestedFieldNoCopy(u.Object, "spec", "podTemplate", "spec")
	if err != nil || !found {
		return nil, err
	}
	spec, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("pod template spec is not an object")
	}
	volumes, err := rulesTemplateArray(spec, "volumes")
	if err != nil {
		return nil, err
	}
	volumeIndex := -1
	for i, value := range volumes {
		volume, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("template volume %d is not an object", i)
		}
		if volume["name"] == projectRulesVolume {
			configMap, _ := volume["configMap"].(map[string]any)
			if volumeIndex != -1 || len(volume) != 2 || !exactRulesSource(configMap, target) {
				return nil, fmt.Errorf("unexpected or mixed %s volume at index %d", projectRulesVolume, i)
			}
			volumeIndex = i
			continue
		}
		references, err := alternateRulesSource(volume, target)
		if err != nil {
			return nil, fmt.Errorf("template volume %d: %w", i, err)
		}
		if references {
			return nil, fmt.Errorf("project rules use an unexpected volume at index %d", i)
		}
	}

	var ops []jsonPatchOp
	for _, group := range [...]string{"containers", "initContainers", "ephemeralContainers"} {
		containers, err := rulesTemplateArray(spec, group)
		if err != nil {
			return nil, err
		}
		for i, value := range containers {
			container, ok := value.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("template %s[%d] is not an object", group, i)
			}
			devices, err := rulesTemplateArray(container, "volumeDevices")
			if err != nil {
				return nil, err
			}
			for _, value := range devices {
				device, ok := value.(map[string]any)
				if !ok || device["name"] == projectRulesVolume {
					return nil, fmt.Errorf("unexpected volume device in %s[%d]", group, i)
				}
			}
			mounts, err := rulesTemplateArray(container, "volumeMounts")
			if err != nil {
				return nil, err
			}
			// Removing from the end preserves the indices of earlier mounts in this container.
			for j := len(mounts) - 1; j >= 0; j-- {
				mount, ok := mounts[j].(map[string]any)
				if !ok {
					return nil, fmt.Errorf("template %s[%d] mount %d is not an object", group, i, j)
				}
				if mount["name"] != projectRulesVolume {
					continue
				}
				path := mount["mountPath"]
				if volumeIndex == -1 || len(mount) != 4 || mount["subPath"] != projectRulesKey || mount["readOnly"] != true ||
					(path != "/home/legion"+projectRulesPath && path != HomeMountsDir+projectRulesPath) {
					return nil, fmt.Errorf("unexpected %s mount in %s[%d] at index %d", projectRulesVolume, group, i, j)
				}
				ops = append(ops, jsonPatchOp{Op: "remove", Path: fmt.Sprintf("%s/%s/%d/volumeMounts/%d", podSpecPatchPath, group, i, j)})
			}
		}
	}
	if volumeIndex != -1 {
		if len(ops) == 0 {
			return nil, fmt.Errorf("%s volume has no matching RULES.md mounts", projectRulesVolume)
		}
		ops = append(ops, jsonPatchOp{Op: "remove", Path: fmt.Sprintf("%s/volumes/%d", podSpecPatchPath, volumeIndex)})
	}
	return ops, nil
}

func rulesTemplateArray(object map[string]any, key string) ([]any, error) {
	value := object[key]
	if value == nil {
		return nil, nil
	}
	entries, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("template %s is not an array", key)
	}
	return entries, nil
}

func exactRulesSource(source map[string]any, target string) bool {
	if source["name"] != target {
		return false
	}
	for key, value := range source {
		switch key {
		case "name", "items":
		case "defaultMode":
			mode, ok := value.(int64)
			if !ok || mode < 0 || mode > 0o777 {
				return false
			}
		case "optional":
			if value != false {
				return false
			}
		default:
			return false
		}
	}
	items, ok := source["items"].([]any)
	if !ok || len(items) != 1 {
		return false
	}
	item, ok := items[0].(map[string]any)
	return ok && len(item) == 2 && item["key"] == projectRulesKey && item["path"] == projectRulesKey
}

func alternateRulesSource(volume map[string]any, target string) (bool, error) {
	configMap, _ := volume["configMap"].(map[string]any)
	if referencesProjectRules(configMap, target) {
		return true, nil
	}
	projected, ok := volume["projected"].(map[string]any)
	if !ok {
		return false, nil
	}
	sources, err := rulesTemplateArray(projected, "sources")
	if err != nil {
		return false, err
	}
	for _, value := range sources {
		source, ok := value.(map[string]any)
		if !ok {
			return false, fmt.Errorf("projected volume has a non-object source")
		}
		configMap, _ := source["configMap"].(map[string]any)
		if referencesProjectRules(configMap, target) {
			return true, nil
		}
	}
	return false, nil
}

// An omitted item list projects every key. Explicit lists using only other keys are unrelated.
func referencesProjectRules(source map[string]any, target string) bool {
	if source["name"] != target {
		return false
	}
	items, ok := source["items"].([]any)
	if !ok || len(items) == 0 {
		return true
	}
	for _, value := range items {
		item, ok := value.(map[string]any)
		if !ok || item["key"] == projectRulesKey {
			return true
		}
	}
	return false
}
