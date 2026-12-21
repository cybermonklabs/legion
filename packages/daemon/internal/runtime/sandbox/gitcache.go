package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// DefaultGitCache is the git cache's base URL in the cluster (INFRA-4651's design, step 9): its
// serving Service git-cache-serving in namespace git-cache, which serves each repository at
// /<owner>/<name> over HTTPS. runtime.kubernetes.sandbox.virtual.git_cache names another.
const DefaultGitCache = "https://git-cache-serving.git-cache.svc.cluster.local"

// gitCacheRepository is the address a virtual workspace's pod reads repo from on the git cache at
// base: base/<owner>/<name>, the repository exactly as the pod's --repo names it. vwsd builds the
// same address from its --git-cache and --repo, and workspace-init reads it from
// workspace.GitCacheURLVariable.
func gitCacheRepository(base string, repo ghrepo.Repository) string {
	return strings.TrimSuffix(base, "/") + "/" + repo.String()
}

// gitCacheCA is the CA the git cache's certificate chains to: ca.crt of the ConfigMap
// git-cache-client in the runtime's namespace, which the git cache's deploy writes there. It is an
// error naming that ConfigMap where the ConfigMap cannot be read, holds no ca.crt, or holds
// anything but one PEM CA certificate there (workspace.CheckGitCacheCA, which workspace-init checks
// the file by too).
func (r *Runtime) gitCacheCA(ctx context.Context) ([]byte, error) {
	refuse := func(err error) ([]byte, error) {
		return nil, fmt.Errorf("the git cache's CA, %s of ConfigMap %s in namespace %s: %w", gitCacheCAKey, gitCacheClientConfigMap, r.namespace, err)
	}
	reading, cancel := call(ctx)
	defer cancel()
	configMap, err := r.kube.CoreV1().ConfigMaps(r.namespace).Get(reading, gitCacheClientConfigMap, metav1.GetOptions{})
	if err != nil {
		return refuse(err)
	}
	ca, held := configMap.Data[gitCacheCAKey]
	if !held {
		return refuse(errors.New("the ConfigMap holds no such key"))
	}
	if err := workspace.CheckGitCacheCA([]byte(ca)); err != nil {
		return refuse(err)
	}
	return []byte(ca), nil
}

// gitCacheOf is the address on the git cache the workspace-init container of spec reads
// (workspace.GitCacheURLVariable, which the runtime writes for a pod that mounts a virtual
// workspace alone: initEnvironment), "" where it is told none. A warm pod runs no workspace-init,
// and its launcher runs the provision at adoption with the same address, which its vws sidecar's
// --git-cache and --repo name.
func gitCacheOf(spec corev1.PodSpec) string {
	for _, c := range spec.InitContainers {
		if c.Name != initContainer {
			continue
		}
		for _, e := range c.Env {
			if e.Name == workspace.GitCacheURLVariable {
				return e.Value
			}
		}
	}
	if !poolGuestSpec(spec) {
		return ""
	}
	base, named := sidecarFlag(spec, "--git-cache")
	written, _ := sidecarFlag(spec, "--repo")
	repo, err := ghrepo.Parse("--repo", written)
	if !named || err != nil {
		return ""
	}
	return gitCacheRepository(base, repo)
}
