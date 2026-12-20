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
