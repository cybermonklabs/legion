package config

import (
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// RoleConfigRoles are Legion's roles `role_config_files` may name, in claim.Roles' order (the
// default steps' order): every issue role, then the controller, which only `controller: daemon`
// launches. The key may also name each role of `roles` (Config.OverlayRoles).
var RoleConfigRoles = append(slices.Clone(claim.Roles), claim.RoleController)

func readRoleConfigFiles(value *yaml.Node, key string) (map[claim.Role][]string, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of a role to the absolute paths of its Oh My Pi overlays, e.g. {implementer: [/etc/legion-operator/fallback.yml]}", key)
	}
	files := map[claim.Role][]string{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		roleNode, listNode := value.Content[i], value.Content[i+1]
		role := claim.Role(roleNode.Value)
		if !nameShape(roleNode.Value) {
			return nil, fmt.Errorf("%s: it must be a Legion role (%s) or a role of the deployment", unknownKeyAt(roleNode, key), runtime.JoinRoles(RoleConfigRoles))
		}
		if _, seen := files[role]; seen {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		field := key + "." + string(role)
		list, err := readOverlayFiles(listNode, field, "the role's Oh My Pi", "the role")
		if err != nil {
			return nil, err
		}
		files[role] = list
	}
	return files, nil
}

func readOverlayFiles(value *yaml.Node, key, reader, owner string) ([]string, error) {
	files, err := readStrings(value, key)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s names no overlay: give %s at least one path, or leave it out", key, owner)
	}
	for index, file := range files {
		earlier := slices.Index(files[:index], file)
		switch {
		case !filepath.IsAbs(file) || filepath.Clean(file) != file:
			return nil, fmt.Errorf("%s entry %d must be a clean absolute path: %s reads it from wherever it starts", key, index+1, reader)
		case strings.Contains(file, ":"):
			return nil, fmt.Errorf("%s entry %d holds `:`, which separates the overlays PI_CONFIG_FILES names", key, index+1)
		case earlier >= 0 && !pathShape(file):
			return nil, fmt.Errorf("%s entry %d names the path entry %d names: an overlay is named once", key, index+1, earlier+1)
		case earlier >= 0:
			return nil, fmt.Errorf("%s names %s twice", key, file)
		}
	}
	return files, nil
}

func checkRoleConfigFiles(cfg Config) error {
	everyRole := operatorOverlays(cfg)
	for _, role := range cfg.OverlayRoles() {
		files := cfg.RoleConfigFiles[role]
		if len(files) == 0 {
			continue
		}
		field := "role_config_files." + string(role)
		if role == claim.RoleController && cfg.ControllerLaunch != ControllerLaunchDaemon {
			return fmt.Errorf("%s gives overlays to the controller the daemon launches, and controller: operator launches none: set controller: daemon or drop the key", field)
		}
		if backend := cfg.BackendFor(role); backend != runtime.BackendOmp {
			return fmt.Errorf("%s names Oh My Pi overlays, and worker_backends.%s is %s, which reads none: drop the role from one of the two", field, role, backend)
		}
		for index, file := range files {
			if slices.Contains(everyRole.files, file) {
				return fmt.Errorf("%s is already every role's overlay (%s): name only what this role adds", overlayEntry(field, index, file), everyRole.key)
			}
			if k := cfg.Runtime.Kubernetes; k != nil {
				if err := checkRoleConfigMount(k.Pod, field, index, file); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

type everyRoleOverlays struct {
	key   string
	files []string
}

func operatorOverlays(cfg Config) everyRoleOverlays {
	if k := cfg.Runtime.Kubernetes; k != nil {
		const key = podKey + ".env PI_CONFIG_FILES"
		value := k.Pod.Env["PI_CONFIG_FILES"]
		if value == "" {
			return everyRoleOverlays{key: key}
		}
		return everyRoleOverlays{key: key, files: strings.Split(value, ":")}
	}
	if t := cfg.Runtime.Tmux; t != nil {
		return everyRoleOverlays{key: "runtime.tmux.pi_config_files", files: t.PiConfigFiles}
	}
	return everyRoleOverlays{}
}

func checkDeclaredOverlays(cfg Config, field, owner string, files []string, roles []claim.Role) error {
	if len(files) == 0 {
		return nil
	}
	fix := "put every issue role on " + string(runtime.BackendOmp)
	if roles != nil {
		fix = "put every role its roles names on " + string(runtime.BackendOmp)
	}
	for _, role := range cfg.IssueRoles() {
		if roles != nil && !slices.Contains(roles, role) {
			continue
		}
		if backend := cfg.BackendFor(role); backend != runtime.BackendOmp {
			return fmt.Errorf("%s names config_files, and worker_backends.%s is %s, which reads no PI_CONFIG_FILES: %s, or take the overlays out of %s",
				strings.TrimSuffix(field, ".config_files"), role, backend, fix, owner)
		}
	}
	if k := cfg.Runtime.Kubernetes; k != nil {
		for index, file := range files {
			if err := checkRoleConfigMount(k.Pod, field, index, file); err != nil {
				return err
			}
		}
	}
	return nil
}

func overlayEntry(field string, index int, file string) string {
	if pathShape(file) {
		return field + " entry " + file
	}
	return fmt.Sprintf("%s entry %d", field, index+1)
}

func checkRoleConfigMount(pod PodConfig, field string, index int, file string) error {
	var holder *corev1.VolumeMount
	for i, mount := range pod.VolumeMounts {
		if file != mount.MountPath && !strings.HasPrefix(file, mount.MountPath+"/") {
			continue
		}
		if holder == nil || len(mount.MountPath) > len(holder.MountPath) {
			holder = &pod.VolumeMounts[i]
		}
	}
	entry := overlayEntry(field, index, file)
	if holder == nil {
		return fmt.Errorf("%s is under no %s.volume_mounts mount_path: a role's pod and the image probe's see only the image and the operator's mounts, so mount the ConfigMap that holds it there", entry, podKey)
	}
	if holder.SubPath != "" {
		return nil
	}
	volume := volumeNamed(pod.Volumes, holder.Name)
	if file == holder.MountPath {
		return fmt.Errorf("%s is the mount_path of volume %s, which mounts as a directory: name a file in it, or mount the file with sub_path", entry, volume)
	}
	items := projectedItems(pod.Volumes, holder.Name)
	if items == nil {
		return nil
	}
	rel := strings.TrimPrefix(file, holder.MountPath+"/")
	var paths []string
	for i, item := range items {
		if path.Clean(item.Path) == rel {
			return nil
		}
		if pathShape(item.Path) {
			paths = append(paths, item.Path)
		} else {
			paths = append(paths, fmt.Sprintf("item %d", i+1))
		}
	}
	if !pathShape(file) {
		return fmt.Errorf("%s is not among the items volume %s projects (%s): add an item for it", entry, volume, strings.Join(paths, ", "))
	}
	return fmt.Errorf("%s is not among the items volume %s projects at %s (%s): add an item with path %s", entry, volume, holder.MountPath, strings.Join(paths, ", "), rel)
}

func volumeNamed(volumes []corev1.Volume, name string) string {
	if nameShape(name) {
		return name
	}
	return fmt.Sprintf("%s.volumes[%d]", podKey, slices.IndexFunc(volumes, func(v corev1.Volume) bool { return v.Name == name }))
}

func projectedItems(volumes []corev1.Volume, name string) []corev1.KeyToPath {
	for _, v := range volumes {
		if v.Name != name {
			continue
		}
		switch {
		case v.ConfigMap != nil:
			return v.ConfigMap.Items
		case v.Secret != nil:
			return v.Secret.Items
		}
	}
	return nil
}
