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

func gitCacheRepository(base string, repo ghrepo.Repository) string {
	return strings.TrimSuffix(base, "/") + "/" + repo.String()
}

type clientCA struct {
	name, configMap, secretKey string
}

var (
	gitCacheWorkspaceCA = clientCA{name: "git cache", configMap: gitCacheClientConfigMap, secretKey: gitCacheCASecretKey}
	latticeWorkspaceCA  = clientCA{name: "Lattice", configMap: latticeClientConfigMap, secretKey: latticeCASecretKey}
)

func (r *Runtime) readClientCA(ctx context.Context, certificate clientCA) ([]byte, error) {
	refuse := func(err error) ([]byte, error) {
		return nil, fmt.Errorf("the %s's CA, %s of ConfigMap %s in namespace %s: %w", certificate.name, gitCacheCAKey, certificate.configMap, r.namespace, err)
	}
	reading, cancel := call(ctx)
	defer cancel()
	configMap, err := r.kube.CoreV1().ConfigMaps(r.namespace).Get(reading, certificate.configMap, metav1.GetOptions{})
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
