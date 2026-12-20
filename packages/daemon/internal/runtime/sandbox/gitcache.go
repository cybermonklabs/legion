package sandbox

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/repocache"
)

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
