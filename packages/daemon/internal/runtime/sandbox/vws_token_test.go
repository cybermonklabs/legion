package sandbox

import (
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

// The vws sidecar hands vwsd the token file of the store it reads, which vwsd tells apart by the
// store's address alone (lattice's cmd/vwsd, openStore): a git+ URL, or an https URL with a path,
// is the git cache, which takes the pod's GitHub lease, LEGION_PROVISION_TOKEN, as HTTP Basic;
// any other is the repository cache, which takes its own bearer, LEGION_REPOSITORY_CACHE_TOKEN.
// The git cache's pod is the golden root-microvm-virtual-git.json and the repository cache's is
// root-microvm-virtual.json (TestVirtualPodShape). Neither pod names the other store's token
// anywhere in vwsd's command line, and each names a file its provisioning volume projects.
// workspace-init, which reads the same address by the same rule, is told the bearer's file
// (LEGION_REPOSITORY_CACHE_TOKEN_FILE) by the repository cache's pod alone.
func TestVwsTokenFileFollowsTheStore(t *testing.T) {
	t.Parallel()
	const (
		lease  = "LEGION_PROVISION_TOKEN"
		bearer = "LEGION_REPOSITORY_CACHE_TOKEN"
	)
	r := sandboxRuntime(t, virtualSandbox(testVirtual()))
	git := launchOf(t, r, rootSpec(t))
	git.cacheURL = "git+https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke"
	checkGolden(t, "root-microvm-virtual-git", launchManifest(t, r, git))

	for _, tc := range []struct{ store, want, never string }{
		{launchOf(t, r, rootSpec(t)).cacheURL, bearer, lease},
		{"https://legion-cache.legion.svc.cluster.local:8443/", bearer, lease},
		{git.cacheURL, lease, bearer},
		{"https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", lease, bearer},
		{"https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke.git", lease, bearer},
	} {
		l := launchOf(t, r, rootSpec(t))
		l.cacheURL = tc.store
		pod := r.podTemplate(l).Spec
		if len(pod.InitContainers) == 0 || pod.InitContainers[0].Name != "vws" {
			t.Fatalf("store %s: the init containers are %v, want vws first", tc.store, containerNames(pod.InitContainers))
		}
		command := pod.InitContainers[0].Command
		if i := slices.Index(command, "--cache-token-file"); i < 0 || i+1 >= len(command) || command[i+1] != ProvisionDir+"/"+tc.want {
			t.Errorf("store %s: vws runs %q, want --cache-token-file %s/%s", tc.store, command, ProvisionDir, tc.want)
		}
		if slices.ContainsFunc(command, func(arg string) bool { return strings.Contains(arg, tc.never) }) {
			t.Errorf("store %s: vws runs %q, which names %s, the other store's token", tc.store, command, tc.never)
		}
		projected := false
		for _, volume := range pod.Volumes {
			if volume.Name == provisionVolume && volume.Secret != nil {
				projected = slices.Contains(volume.Secret.Items, corev1.KeyToPath{Key: tc.want, Path: tc.want})
			}
		}
		if !projected {
			t.Errorf("store %s: the pod's %s volume does not project %s at its name, so vws's token file would not exist", tc.store, provisionVolume, tc.want)
		}
		var told bool
		for _, container := range pod.InitContainers {
			if container.Name == initContainer {
				told = slices.ContainsFunc(container.Env, func(e corev1.EnvVar) bool { return e.Name == "LEGION_REPOSITORY_CACHE_TOKEN_FILE" })
			}
		}
		if told != (tc.want == bearer) {
			t.Errorf("store %s: workspace-init is told LEGION_REPOSITORY_CACHE_TOKEN_FILE: %v, want it told where the store is the repository cache alone", tc.store, told)
		}
	}
}

// The CA the vws sidecar and workspace-init trust follows the store by the same rule: a git
// cache's certificate chains to ca.crt of the namespace's git-cache-client ConfigMap, which the
// pod projects for those two containers alone, and no container of such a pod names the
// provisioning Secret's LEGION_REPOSITORY_CACHE_CA file; the repository cache's pod names that
// file in both containers and mounts no git-cache-client at all, so its render is as before
// (root-microvm-virtual.json).
func TestTheCacheCAFollowsTheStore(t *testing.T) {
	t.Parallel()
	r := sandboxRuntime(t, virtualSandbox(testVirtual()))
	k1CA, gitCA := ProvisionDir+"/"+cacheCAKey, gitCacheClientDir+"/"+gitCacheCAKey
	for _, tc := range []struct {
		store string
		git   bool
	}{
		{launchOf(t, r, rootSpec(t)).cacheURL, false},
		{"https://legion-cache.legion.svc.cluster.local:8443/", false},
		{"git+https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", true},
		{"https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke", true},
		{"https://git-cache.git-cache.svc.cluster.local/sjawhar/legion-smoke.git", true},
	} {
		l := launchOf(t, r, rootSpec(t))
		l.cacheURL = tc.store
		pod := r.podTemplate(l).Spec
		want, never := k1CA, gitCA
		if tc.git {
			want, never = gitCA, k1CA
		}
		var sidecarCA, initCA string
		mounted := map[string]bool{}
		for _, container := range slices.Concat(pod.InitContainers, pod.Containers) {
			for _, word := range slices.Concat(container.Command, container.Args) {
				if strings.Contains(word, never) {
					t.Errorf("store %s: container %s runs %q, which names %s", tc.store, container.Name, container.Command, never)
				}
			}
			for _, e := range container.Env {
				if strings.Contains(e.Value, never) {
					t.Errorf("store %s: container %s is told %s=%s", tc.store, container.Name, e.Name, e.Value)
				}
				if container.Name == initContainer && e.Name == "LEGION_REPOSITORY_CACHE_CA_FILE" {
					initCA = e.Value
				}
			}
			if i := slices.Index(container.Command, "--cache-ca-file"); container.Name == vwsContainer && i >= 0 && i+1 < len(container.Command) {
				sidecarCA = container.Command[i+1]
			}
			for _, mount := range container.VolumeMounts {
				if mount.Name == gitCacheClientVolume {
					mounted[container.Name] = mount.MountPath == gitCacheClientDir && mount.ReadOnly
				}
			}
		}
		if sidecarCA != want || initCA != want {
			t.Errorf("store %s: vws trusts %q and workspace-init %q, want %s", tc.store, sidecarCA, initCA, want)
		}
		projected := slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool {
			return v.Name == gitCacheClientVolume && v.ConfigMap != nil && v.ConfigMap.Name == gitCacheClientConfigMap &&
				slices.Equal(v.ConfigMap.Items, []corev1.KeyToPath{{Key: gitCacheCAKey, Path: gitCacheCAKey}})
		})
		named := slices.ContainsFunc(pod.Volumes, func(v corev1.Volume) bool {
			return v.Name == gitCacheClientVolume || v.ConfigMap != nil && v.ConfigMap.Name == gitCacheClientConfigMap
		})
		switch {
		case tc.git && (!projected || !mounted[vwsContainer] || !mounted[initContainer] || len(mounted) != 2):
			t.Errorf("store %s: the pod projects git-cache-client's ca.crt: %v, mounted read-only at %s in %v, want in vws and workspace-init alone", tc.store, projected, gitCacheClientDir, mounted)
		case !tc.git && (named || len(mounted) != 0):
			t.Errorf("store %s: the repository cache's pod names the git-cache-client ConfigMap (%v) or mounts it in %v", tc.store, named, mounted)
		}
	}
}
