package sandbox

import (
	"context"
	"errors"
	"fmt"
	"regexp"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/repocache"
)

// gitCacheHost is the git cache's Service in the cluster (INFRA-4651): git-cache in namespace
// git-cache, which serves each repository at /<owner>/<name> on the HTTPS port.
const gitCacheHost = "git-cache.git-cache.svc.cluster.local"

// GitCacheStore is the store a virtual workspace on the git cache reads repo from, as its vws
// sidecar's --cache-store and its workspace-init's LEGION_REPOSITORY_CACHE_URL name it:
// git+https://<gitCacheHost>/<owner>/<name>, the repository exactly as the pod's --repo names it,
// with no port, no .git and no trailing "/". It is the one form the cluster's admission of a
// virtual pod takes for a git cache (agent-infra, cluster-grants/legionmicrovm.go), and the one
// place it is written: prepare reads it, and cacheStoreRefusal holds every launch to it.
func GitCacheStore(repo ghrepo.Repository) string {
	return "git+https://" + gitCacheHost + "/" + repo.String()
}

// repositoryCacheStore is the repository cache's address as the cluster's admission of a virtual
// pod takes it (agent-infra, cluster-grants/legionmicrovm.go): https:// and a host of lower-case
// letters, digits, dots and dashes that starts and ends with a letter or a digit, with an
// optional port of digits, and nothing after it. It is the policy's own expression, so an address
// Legion admits is one the cluster admits: no upper case, underscore, IPv6 literal, empty port,
// leading dash, trailing dot or path. r.cacheURL builds the address from Kubernetes DNS names, so
// it writes none of those.
var repositoryCacheStore = regexp.MustCompile(`^https://[a-z0-9]([a-z0-9.-]*[a-z0-9])?(:[0-9]+)?$`)

// cacheStoreRefusal refuses store as an issue pod of repo's cache unless it is one of the two
// forms the cluster admits: the repository cache's (repositoryCacheStore), or exactly
// GitCacheStore(repo). The refusal names both, and quotes store with any user information, which
// can be a credential, withheld (redact.URLCredentials).
func cacheStoreRefusal(store string, repo ghrepo.Repository) error {
	if store == GitCacheStore(repo) || repositoryCacheStore.MatchString(store) {
		return nil
	}
	return fmt.Errorf("its cache store %q is neither the repository cache's https://HOST[:PORT] nor the git cache's %s", redact.URLCredentials(store), GitCacheStore(repo))
}

// gitCacheCA is the CA the git cache's certificate chains to: ca.crt of the ConfigMap
// git-cache-client in the runtime's namespace, which the git cache's deploy writes there. It is an
// error naming that ConfigMap where the ConfigMap cannot be read, holds no ca.crt, or holds
// anything but one PEM CA certificate there (repocache.CAPool, which workspace-init checks the
// file by too).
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
	if _, err := repocache.CAPool([]byte(ca)); err != nil {
		return refuse(err)
	}
	return []byte(ca), nil
}

// cacheStore is the address of the cache the workspace-init container of spec reads
// (cacheURLEnv, which the runtime wrote there from the launch: initEnvironment), "" where it is
// told none: the controller's pod and a repository cache provision no issue.
func cacheStore(spec corev1.PodSpec) string {
	for _, c := range spec.InitContainers {
		if c.Name != initContainer {
			continue
		}
		for _, e := range c.Env {
			if e.Name == cacheURLEnv {
				return e.Value
			}
		}
	}
	return ""
}
