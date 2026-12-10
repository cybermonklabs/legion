package configdigest

import (
	"errors"
	"fmt"
	"path"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

// legionYAMLKey is the key that carries the daemon's own configuration. It configures the daemon,
// not its pods, and the digest it would hash includes itself.
const legionYAMLKey = "legion.yaml"

// kubeRootCA is the ConfigMap the cluster publishes in every namespace with its own CA bundle.
const kubeRootCA = "kube-root-ca.crt"

var (
	// ErrConfigMapIdentity is a ConfigMap that is not apiVersion v1, kind ConfigMap, with a
	// namespace and a name of its own.
	ErrConfigMapIdentity = errors.New("a ConfigMap is not a v1 ConfigMap with an explicit namespace and name")
	// ErrDuplicateConfigMap is two ConfigMaps with one namespace and name.
	ErrDuplicateConfigMap = errors.New("two ConfigMaps have one namespace and name")
	// ErrDataAndBinaryData is a key a ConfigMap holds in both data and binaryData, consumed or not.
	ErrDataAndBinaryData = errors.New("a ConfigMap holds a key in both data and binaryData")
	// ErrMissingConfigMap is a ConfigMap a mount reads that is not among the ConfigMaps.
	ErrMissingConfigMap = errors.New("a ConfigMap a mount reads is missing")
	// ErrMissingKey is a key a mount shows that its ConfigMap does not hold.
	ErrMissingKey = errors.New("a ConfigMap key a mount shows is missing")
	// ErrUncoveredRoute is a mount that reads ConfigMap data by a route the canonical records do
	// not cover: a subPathExpr, a sub_path naming a directory of projected files, or a sub_path or
	// projected path that is no clean relative path. Such a route is refused rather than read as
	// consuming nothing.
	ErrUncoveredRoute = errors.New("a mount reads ConfigMap data by a route the canonical records do not cover")
)

type objectName struct{ namespace, name string }

// Records is the inputs consumed by pods in namespace that carry volumes and mounts, as the daemon
// loads runtime.kubernetes.pod, resolved against objects, and sorted. A mount of a ConfigMap
// volume, or of a projected volume's ConfigMap sources, contributes each file it shows: each of a
// source's items, or every key of its ConfigMap under the key's own name where it lists none. With
// no sub_path, a file's destination is mount_path joined with its path; with a sub_path that is the
// file's path, it is mount_path itself, and the mount shows no other file. Secrets,
// service-account tokens, kube-root-ca.crt, the legion.yaml key and every file no mount shows
// contribute nothing, and a volume no mount mounts needs no ConfigMap. The daemon's pod
// configuration sets environment variables only to plain values, so no record has KindEnv.
func Records(namespace string, volumes []corev1.Volume, mounts []corev1.VolumeMount, objects []corev1.ConfigMap) ([]Record, error) {
	byName, err := indexConfigMaps(objects)
	if err != nil {
		return nil, err
	}
	declared := make(map[string]*corev1.Volume, len(volumes))
	for i := range volumes {
		if _, twice := declared[volumes[i].Name]; twice {
			return nil, fmt.Errorf("two volumes are named %q", volumes[i].Name)
		}
		declared[volumes[i].Name] = &volumes[i]
	}
	var records []Record
	for _, mount := range mounts {
		volume, ok := declared[mount.Name]
		if !ok {
			return nil, fmt.Errorf("the mount at %s names no volume %q", mount.MountPath, mount.Name)
		}
		if mount.SubPathExpr != "" {
			return nil, fmt.Errorf("%w: the mount at %s sets subPathExpr", ErrUncoveredRoute, mount.MountPath)
		}
		if !wholeVolume(mount.SubPath) && !cleanRelative(mount.SubPath) {
			return nil, fmt.Errorf("%w: the mount at %s has sub_path %q, which is no clean relative path", ErrUncoveredRoute, mount.MountPath, mount.SubPath)
		}
		add := func(name string, items []corev1.KeyToPath) error {
			if name == kubeRootCA {
				return nil
			}
			cm, ok := byName[objectName{namespace, name}]
			if !ok {
				return fmt.Errorf("%w: the mount at %s reads ConfigMap %s/%s", ErrMissingConfigMap, mount.MountPath, namespace, name)
			}
			if len(items) == 0 {
				items = make([]corev1.KeyToPath, 0, len(cm.Data)+len(cm.BinaryData))
				for key := range cm.Data {
					items = append(items, corev1.KeyToPath{Key: key, Path: key})
				}
				for key := range cm.BinaryData {
					items = append(items, corev1.KeyToPath{Key: key, Path: key})
				}
			}
			for _, item := range items {
				if item.Key == legionYAMLKey {
					continue
				}
				destination, shown, err := mountedFile(mount, item.Path)
				if err != nil {
					return err
				}
				if !shown {
					continue
				}
				var value []byte
				if text, ok := cm.Data[item.Key]; ok {
					value = []byte(text)
				} else if data, ok := cm.BinaryData[item.Key]; ok {
					value = data
				} else {
					return fmt.Errorf("%w: ConfigMap %s/%s has no key %q for %s", ErrMissingKey, namespace, name, item.Key, destination)
				}
				records = append(records, Record{Input{namespace, name, item.Key, KindFile, destination}, value})
			}
			return nil
		}
		if source := volume.ConfigMap; source != nil {
			if err := add(source.Name, source.Items); err != nil {
				return nil, err
			}
		}
		if volume.Projected != nil {
			for _, source := range volume.Projected.Sources {
				if source.ConfigMap == nil {
					continue
				}
				if err := add(source.ConfigMap.Name, source.ConfigMap.Items); err != nil {
					return nil, err
				}
			}
		}
	}
	sortRecords(records)
	return records, nil
}

// indexConfigMaps is objects by namespace and name, each checked: a v1 ConfigMap with an explicit
// namespace and name, named once, holding no key in both data and binaryData.
func indexConfigMaps(objects []corev1.ConfigMap) (map[objectName]*corev1.ConfigMap, error) {
	byName := make(map[objectName]*corev1.ConfigMap, len(objects))
	for i := range objects {
		cm := &objects[i]
		id := objectName{cm.Namespace, cm.Name}
		if cm.APIVersion != "v1" || cm.Kind != "ConfigMap" || id.namespace == "" || id.name == "" {
			return nil, fmt.Errorf("%w: ConfigMap %d has apiVersion %q, kind %q, namespace %q and name %q",
				ErrConfigMapIdentity, i, cm.APIVersion, cm.Kind, id.namespace, id.name)
		}
		if _, twice := byName[id]; twice {
			return nil, fmt.Errorf("%w: %s/%s", ErrDuplicateConfigMap, id.namespace, id.name)
		}
		for key := range cm.Data {
			if _, both := cm.BinaryData[key]; both {
				return nil, fmt.Errorf("%w: ConfigMap %s/%s key %q", ErrDataAndBinaryData, id.namespace, id.name, key)
			}
		}
		byName[id] = cm
	}
	return byName, nil
}

// mountedFile is the destination at which mount shows the projected file at file, and false where
// the mount does not show it, as the producer reads a mount: with no sub_path, or ".", the file
// sits under mount_path; a sub_path that is the file puts it at mount_path itself; any other
// sub_path shows another file. A sub_path naming a directory that holds file, or a file path that
// is no clean relative path, is refused.
func mountedFile(mount corev1.VolumeMount, file string) (string, bool, error) {
	switch {
	case !cleanRelative(file):
		return "", false, fmt.Errorf("%w: the mount at %s shows projected path %q, which is no clean relative path", ErrUncoveredRoute, mount.MountPath, file)
	case wholeVolume(mount.SubPath):
		return path.Join(mount.MountPath, file), true, nil
	case mount.SubPath == file:
		return mount.MountPath, true, nil
	case strings.HasPrefix(file, mount.SubPath+"/"):
		return "", false, fmt.Errorf("%w: the mount at %s has sub_path %q, a directory holding projected file %q", ErrUncoveredRoute, mount.MountPath, mount.SubPath, file)
	}
	return "", false, nil
}

// wholeVolume reports whether a mount with subPath mounts its whole volume.
func wholeVolume(subPath string) bool {
	return subPath == "" || subPath == "."
}

// cleanRelative reports whether p names a file below a volume's root as written: relative, clean,
// and neither "." nor above the root.
func cleanRelative(p string) bool {
	return p != "" && p != "." && p != ".." && path.Clean(p) == p && !path.IsAbs(p) && !strings.HasPrefix(p, "../")
}
