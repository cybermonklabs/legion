package sandbox

import (
	"cmp"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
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
	file                       string
}

var (
	gitCacheWorkspaceCA = clientCA{name: "git cache", configMap: gitCacheClientConfigMap, secretKey: gitCacheCASecretKey}
	latticeWorkspaceCA  = clientCA{name: "Lattice", configMap: latticeClientConfigMap, secretKey: latticeCASecretKey}
)

const systemCABundlePath = "/etc/ssl/certs/ca-certificates.crt"

func (r *Runtime) latticeClientCA() clientCA {
	certificate := latticeWorkspaceCA
	if lattice := r.sandboxConfig.Lattice; lattice != nil && lattice.UseSystemCA {
		certificate.file = cmp.Or(lattice.systemCAFile, systemCABundlePath)
	}
	return certificate
}

func (r *Runtime) readClientCA(ctx context.Context, certificate clientCA) ([]byte, error) {
	if certificate.file != "" {
		bundle, err := os.ReadFile(certificate.file)
		if err != nil {
			return nil, fmt.Errorf("read the %s CA bundle %s: %w", certificate.name, certificate.file, err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(bundle) {
			return nil, fmt.Errorf("the %s CA bundle %s holds no PEM certificate", certificate.name, certificate.file)
		}
		return bundle, nil
	}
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
