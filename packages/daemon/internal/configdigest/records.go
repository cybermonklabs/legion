package configdigest

import (
	"errors"
	"fmt"
	"path"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/validation"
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
	// ErrMissingKey is a key a source of a mounted volume selects that its ConfigMap does not
	// hold. The kubelet fails such a source before a later source writes anything, so a later
	// file at the same path does not hide it.
	ErrMissingKey = errors.New("a ConfigMap key a mounted volume selects is missing")
	// ErrUncoveredRoute is a mount that reads ConfigMap data by a route the canonical records do
	// not cover: a subPathExpr, a sub_path naming a directory of projected files, or a sub_path or
	// projected path that is no clean relative path. Such a route is refused rather than read as
	// consuming nothing.
	ErrUncoveredRoute = errors.New("a mount reads ConfigMap data by a route the canonical records do not cover")
	// ErrSecretShadow is a ConfigMap file a mount shows that a later Secret source listing no items
	// may have replaced, since its path is a valid Secret key and no later source writes that path
	// again. The digest reads no Secret, so it cannot tell whether the pod reads the ConfigMap's
	// file or the Secret's there, and the volume is refused rather than hashed either way.
	ErrSecretShadow = errors.New("a whole-map Secret may replace a ConfigMap file the digest cannot resolve")
)

type objectName struct{ namespace, name string }

// Records is the inputs consumed by pods in namespace that carry volumes and mounts, as the daemon
// loads runtime.kubernetes.pod, resolved against objects, and sorted. A mount of a ConfigMap
// volume, or of a projected volume's ConfigMap sources, contributes each file it shows: each of a
// source's items, or every key of its ConfigMap under the key's own name where it lists none. A
// volume shows one file at each path, the one its last source to name that path writes
// (volumeFiles), so a file a later source replaces contributes nothing. With no sub_path, a file's
// destination is mount_path joined with its path; with a sub_path that is the file's path, it is
// mount_path itself, and the mount shows no other file. Secrets, service-account tokens,
// kube-root-ca.crt, the legion.yaml key and every file no mount shows contribute nothing, and a
// volume no mount mounts needs no ConfigMap. The daemon's pod configuration sets environment
// variables only to plain values, so no record has KindEnv.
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
		files, err := volumeFiles(namespace, volume, byName)
		if err != nil {
			return nil, fmt.Errorf("the mount at %s: %w", mount.MountPath, err)
		}
		for filePath, shown := range files {
			if shown.configMap == "" {
				continue
			}
			destination, visible, err := mountedFile(mount, filePath)
			if err != nil {
				return nil, err
			}
			if !visible {
				continue
			}
			if shown.secret != "" {
				return nil, fmt.Errorf("%w: Secret %s/%s lists no items, comes after ConfigMap file %s, and no later source writes that path, which the mount at %s shows", ErrSecretShadow, namespace, shown.secret, filePath, mount.MountPath)
			}
			records = append(records, Record{Input{namespace, shown.configMap, shown.key, KindFile, destination}, shown.value})
		}
	}
	sortRecords(records)
	return records, nil
}

// shownFile is the file a volume shows at one path. configMap is empty where that file is no
// ConfigMap data the records cover: a Secret's, a service-account token, the downward API's, a
// ClusterTrustBundle's, kube-root-ca.crt's or the legion.yaml key's. secret names a later Secret
// that lists no items and may have replaced this ConfigMap file with one of its keys, which the
// digest does not read; Records refuses such a file where a mount shows it (ErrSecretShadow).
type shownFile struct {
	configMap, key string
	value          []byte
	secret         string
}

// volumeFiles is the file volume shows at each path, as the kubelet writes a ConfigMap or projected
// volume: each source in order writes its files, and a later source's file, or a later item of one
// source, replaces an earlier one at the same path. So the records follow the bytes the pod reads
// when two sources name one path, and a change of their order that changes those bytes changes the
// digest. A source of another kind replaces a ConfigMap file at each path it names: a Secret's
// items, a service-account token's path, the downward API's items, a ClusterTrustBundle's path and
// kube-root-ca.crt's items, or its one key ca.crt where it lists none. A Secret that lists no
// items writes a file at each of its keys, which the digest does not read: each ConfigMap file
// before it whose path is a valid Secret key (validation.IsConfigMapKey, the grammar the API server
// holds a Secret's keys to) is marked as one it may have replaced, unless a later source writes
// that path again, and Records refuses a marked file a mount shows (ErrSecretShadow). A path no key
// can name, such as one in a subdirectory or with a space, is never marked, and a Secret before
// every ConfigMap file is replaced by them at any path they share. Each source's selected keys are
// checked before the next source writes, as the kubelet checks them: a missing one is refused
// (ErrMissingKey) whatever a later source writes at its path. A ConfigMap source whose ConfigMap is
// missing is refused, as is a projected path that is no clean relative path. An optional source
// is held to the same rules.
func volumeFiles(namespace string, volume *corev1.Volume, byName map[objectName]*corev1.ConfigMap) (map[string]shownFile, error) {
	files := map[string]shownFile{}
	other := func(paths ...string) {
		for _, p := range paths {
			files[p] = shownFile{}
		}
	}
	fromConfigMap := func(name string, items []corev1.KeyToPath) error {
		if name == kubeRootCA {
			if len(items) == 0 {
				other("ca.crt")
			}
			for _, item := range items {
				other(item.Path)
			}
			return nil
		}
		cm, ok := byName[objectName{namespace, name}]
		if !ok {
			return fmt.Errorf("%w: it reads ConfigMap %s/%s", ErrMissingConfigMap, namespace, name)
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
			if !cleanRelative(item.Path) {
				return fmt.Errorf("%w: ConfigMap %s/%s is projected at %q, which is no clean relative path", ErrUncoveredRoute, namespace, name, item.Path)
			}
			if item.Key == legionYAMLKey {
				other(item.Path)
				continue
			}
			shown := shownFile{configMap: name, key: item.Key}
			if text, ok := cm.Data[item.Key]; ok {
				shown.value = []byte(text)
			} else if data, ok := cm.BinaryData[item.Key]; ok {
				shown.value = data
			} else {
				return fmt.Errorf("%w: ConfigMap %s/%s has no key %q, which the volume selects at %q", ErrMissingKey, namespace, name, item.Key, item.Path)
			}
			files[item.Path] = shown
		}
		return nil
	}
	if source := volume.ConfigMap; source != nil {
		if err := fromConfigMap(source.Name, source.Items); err != nil {
			return nil, err
		}
	}
	if volume.Projected == nil {
		return files, nil
	}
	for _, source := range volume.Projected.Sources {
		switch {
		case source.ConfigMap != nil:
			if err := fromConfigMap(source.ConfigMap.Name, source.ConfigMap.Items); err != nil {
				return nil, err
			}
		case source.Secret != nil:
			if len(source.Secret.Items) == 0 {
				for p, shown := range files {
					if shown.configMap != "" && len(validation.IsConfigMapKey(p)) == 0 {
						shown.secret = source.Secret.Name
						files[p] = shown
					}
				}
			}
			for _, item := range source.Secret.Items {
				other(item.Path)
			}
		case source.ServiceAccountToken != nil:
			other(source.ServiceAccountToken.Path)
		case source.DownwardAPI != nil:
			for _, item := range source.DownwardAPI.Items {
				other(item.Path)
			}
		case source.ClusterTrustBundle != nil:
			other(source.ClusterTrustBundle.Path)
		}
	}
	return files, nil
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
