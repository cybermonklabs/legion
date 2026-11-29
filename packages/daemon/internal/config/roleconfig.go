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
// launches. The key may also name each role of `roles` (Config.roleConfigRoles).
var RoleConfigRoles = append(slices.Clone(claim.Roles), claim.RoleController)

// isRoleConfigName is whether `role_config_files` and `worker_stall_backstop_hours` take role when
// the key is read: one of RoleConfigRoles, or a name of the role grammar (claim.IsRole) that holds
// no token's run (tokenShaped), which checkDeploymentRoleKeys holds to a role of `roles` once every
// key is read. A name it refuses is named where it fits the key grammar or the role grammar
// (nameShape), as the sub-owner, a name of the role grammar that IsRole refuses, does; a
// token-shaped name fails nameShape too, so its refusal names it by its line alone.
func isRoleConfigName(role claim.Role) bool {
	return role == claim.RoleController || roleName(role)
}

// readRoleConfigFiles is `role_config_files`: a mapping of a role (RoleConfigRoles, or a role of
// `roles`) to the absolute paths of the Oh My Pi settings overlays that role alone names in
// PI_CONFIG_FILES, after every role's own (runtime.tmux.pi_config_files, or PI_CONFIG_FILES in
// runtime.kubernetes.pod.env). A role named twice or no role's name (isRoleConfigName), a list
// that is empty or not a list of strings, and an entry that is relative, unclean, holds
// PI_CONFIG_FILES' separator `:` or repeats another of the role's are each refused naming the
// entry: a relative path would resolve against wherever the role's Oh My Pi starts, which is no
// file of the operator's.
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
		if !isRoleConfigName(role) {
			if !nameShape(roleNode.Value) {
				return nil, fmt.Errorf("%s: it must be a Legion role (%s)", unknownKeyAt(roleNode, key), runtime.JoinRoles(RoleConfigRoles))
			}
			return nil, fmt.Errorf("%s names %q, which is not a Legion role (%s)", key, roleNode.Value, runtime.JoinRoles(RoleConfigRoles))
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

// readOverlayFiles is one key's list of Oh My Pi settings overlays, the shape `role_config_files`
// gives a role and a `memory` block gives a project: at least one clean absolute path, each named
// once, none holding PI_CONFIG_FILES' separator `:`. An empty list is refused rather than taken as
// no overlay, since a key that wants none is left out; a relative or unclean path would resolve
// against wherever the Oh My Pi that loads it starts, which is no file of the operator's. An entry
// that is no clean absolute path, or holds `:`, is named by its number alone, never as written: it
// fits no grammar of the key, and need not be a path at all. A path named twice is named as written
// only where it has a path's shape (pathShape), and by the two entries' numbers otherwise. reader
// names that Oh My Pi and owner whom the key belongs to, the two words the two keys' refusals
// differ in.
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

// checkRoleConfigFiles refuses what `role_config_files` names that no role could load as named,
// once the rest of the file is settled: the controller's entry when the daemon launches no
// controller (controller: operator); a role on a harness other than Oh My Pi (worker_backends),
// which reads no PI_CONFIG_FILES; an overlay every role already names (the operator's own); and,
// under runtime kubernetes, an overlay outside every runtime.kubernetes.pod mount
// (checkRoleConfigMount), since a pod sees only the image and the operator's mounts, and a file the
// image ships is no operator's. Under tmux a file the host lacks is refused at boot and by
// `legion config check`, which read the host (internal/daemon, readBoot); under kubernetes
// the image probe reads every role's overlays in the mounts a role sees.
func checkRoleConfigFiles(cfg Config) error {
	everyRole := operatorOverlays(cfg)
	for _, role := range cfg.roleConfigRoles() {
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

// everyRoleOverlays are the overlays every role names before its own, and the key they come from.
type everyRoleOverlays struct {
	key   string
	files []string
}

// operatorOverlays is the operator's overlays every role names: runtime.tmux.pi_config_files under
// tmux, and PI_CONFIG_FILES in runtime.kubernetes.pod.env under kubernetes.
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

// checkDeclaredOverlays refuses the overlays one declaration names that no role of a unit drawn
// into it could load as named, once the rest of the file is settled: overlays while
// worker_backends puts an issue role the declaration reaches on a harness other than Oh My Pi,
// which reads no PI_CONFIG_FILES; and, under runtime kubernetes, an overlay outside every
// runtime.kubernetes.pod mount (checkRoleConfigMount), since a pod sees only the image and the
// operator's mounts, and a file the image ships is no operator's. A declaration that names no
// overlay is refused nothing here. roles is the issue roles the declaration reaches, an
// experiment's `roles` (Experiment.Roles), nil for every issue role: a role it leaves out never
// starts on its overlays, so that role's harness is no concern of it, while the mount check
// stays whole, since every issue pod mounts every declared arm's files.
//
// field is the `config_files` key the overlays stand under, whole, which a declared arm carries
// (Variant.ConfigFilesField) and the `memory` block names beside its own refusals; owner is what
// an operator takes the overlays out of — `the block` for a project's `memory`, `the variant`
// for one arm of one declared experiment — which closes the first refusal. That first refusal
// is about the key having overlays at all, so it names the mapping they stand in rather than the
// key itself. checkMemory and checkExperiments are the two callers, so the two keys are refused
// alike and the block keeps the texts the documentation's refusal table quotes.
func checkDeclaredOverlays(cfg Config, field, owner string, files []string, roles []claim.Role) error {
	if len(files) == 0 {
		return nil
	}
	fix := "put every issue role on " + string(runtime.BackendOmp)
	if roles != nil {
		fix = "put every role its roles names on " + string(runtime.BackendOmp)
	}
	for _, role := range cfg.issueRoles() {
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

// overlayEntry is the entry at index (from 0) of the overlays of field, file, as a refusal names it:
// `field entry <file>` where the path has a path's shape (pathShape), and `field entry n`
// otherwise, since the reader holds an overlay to a clean absolute path alone, which "/" and a
// token pasted after it fit.
func overlayEntry(field string, index int, file string) string {
	if pathShape(file) {
		return field + " entry " + file
	}
	return fmt.Sprintf("%s entry %d", field, index+1)
}

// checkRoleConfigMount refuses file, the overlay at index of role_config_files' field, unless a
// mount of the operator's pod block (runtime.kubernetes.pod.volume_mounts), which every role's
// pod and the image probe's carry, holds it: the deepest mount at or above it, as the kernel
// resolves the path. A mount at the file itself must be a sub_path mount, since a whole volume
// mounts as a directory; and under a whole ConfigMap or Secret volume that projects items, the
// file must be one of them, since the kubelet writes nothing else there. Whether the ConfigMap or
// Secret holds the key is the cluster's to say, which the image probe reads. The overlay is named
// as overlayEntry names it, and the mount's path and the item's path it is short of with it only
// where the overlay has a path's shape; a volume's name only where it has a name's shape
// (nameShape, volumeNamed) and an item's path only where it has a path's shape, each by its place
// otherwise, since the reader holds neither to a grammar of its own.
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

// volumeNamed is the volume of pod.volumes named name as a refusal names it: its name where it has
// a name's shape (nameShape), and its place (`runtime.kubernetes.pod.volumes[2]`) otherwise.
func volumeNamed(volumes []corev1.Volume, name string) string {
	if nameShape(name) {
		return name
	}
	return fmt.Sprintf("%s.volumes[%d]", podKey, slices.IndexFunc(volumes, func(v corev1.Volume) bool { return v.Name == name }))
}

// projectedItems are the items the pod block's ConfigMap or Secret volume named name projects, nil
// when it is another kind of volume or projects every key.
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
