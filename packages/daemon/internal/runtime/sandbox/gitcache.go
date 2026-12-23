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

func gitCacheRepository(base string, repo ghrepo.Repository) string {
	return strings.TrimSuffix(base, "/") + "/" + repo.String()
}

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
	return ""
}
