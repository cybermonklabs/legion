package secrets

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
)

const defaultKubernetesTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

const defaultKubernetesCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

type KubernetesAPI struct {
	Getenv    func(string) string
	TokenFile string
	CAFile    string
}

type kubernetesConnection struct {
	base   string
	token  string
	client *http.Client
}

func (k *KubernetesAPI) connect() (*kubernetesConnection, error) {
	var host, port string
	if k.Getenv != nil {
		host, port = k.Getenv("KUBERNETES_SERVICE_HOST"), k.Getenv("KUBERNETES_SERVICE_PORT")
	}
	if host == "" || port == "" {
		return nil, fmt.Errorf("%w: the cluster's API address is not set (KUBERNETES_SERVICE_HOST, KUBERNETES_SERVICE_PORT)", ErrMintUpstream)
	}
	data, err := os.ReadFile(cmp.Or(k.TokenFile, defaultKubernetesTokenFile))
	if err != nil {
		return nil, fmt.Errorf("%w: read the broker pod's Kubernetes ServiceAccount token file", ErrMintUpstream)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return nil, fmt.Errorf("%w: the broker pod's Kubernetes ServiceAccount token file is empty", ErrMintUpstream)
	}
	authority, err := os.ReadFile(cmp.Or(k.CAFile, defaultKubernetesCAFile))
	if err != nil {
		return nil, fmt.Errorf("%w: read the cluster's CA file", ErrMintUpstream)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(authority) {
		return nil, fmt.Errorf("%w: the cluster's CA file holds no PEM certificate", ErrMintUpstream)
	}
	transport := newOwnTransport()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &kubernetesConnection{
		base:   "https://" + net.JoinHostPort(host, port),
		token:  token,
		client: redirects.Refused(&http.Client{Transport: transport}),
	}, nil
}

func (c *kubernetesConnection) close() { c.client.CloseIdleConnections() }

func (c *kubernetesConnection) call(ctx context.Context, mint *mintRetry, method, path string, body []byte, what string, want int) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: the request cannot be built", ErrMintUpstream, what)
	}
	request.Header.Set("Authorization", "Bearer "+c.token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return mintCall(mint, c.client, request, what, "Kubernetes", want, mintResponseLimit, true, nil)
}

const serviceAccountNameLimit = 253

var serviceAccountName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

func validServiceAccountName(name string) bool {
	return len(name) <= serviceAccountNameLimit && serviceAccountName.MatchString(name)
}
