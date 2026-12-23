package secrets

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/redirects"
)

// defaultKubernetesTokenFile is the token Kubernetes mounts in every pod for the pod's own
// ServiceAccount, which the broker presents to the cluster's API.
const defaultKubernetesTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// defaultKubernetesCAFile is the CA bundle Kubernetes mounts beside that token, which signs the
// cluster API's serving certificate.
const defaultKubernetesCAFile = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"

// KubernetesAPI is how the minter reaches the cluster's API as a pod does: the address in
// KUBERNETES_SERVICE_HOST and KUBERNETES_SERVICE_PORT (read through Getenv), the pod's mounted
// ServiceAccount token (TokenFile, sent as "Authorization: Bearer <token>") and the cluster's CA
// bundle (CAFile, PEM). All three are read again at each mint, so a rotated token or CA is used.
// The base URL is "https://" + net.JoinHostPort(host, port). Getenv reads the address, and
// cmd/cipherd passes os.Getenv, or, where BROKER_AIRLOCK_TEST_KUBERNETES_ADDRESS names a local
// stack's stand-in cluster, a Getenv that answers that address; a nil Getenv reads none, so the
// mint fails as with an unset address. It is passed in, not read here, since this package is also
// built into the agent-secrets client, whose environment reads are held to a listed inventory
// (internal/textcheck), and the client reads neither name. An empty TokenFile or CAFile is the
// file Kubernetes mounts in every pod. cmd/cipherd passes BROKER_AIRLOCK_TEST_KUBERNETES_TOKEN_FILE
// and BROKER_AIRLOCK_TEST_KUBERNETES_CA_FILE there, which are empty, and so the mounted files,
// outside a local stack; a test names its own.
type KubernetesAPI struct {
	Getenv    func(string) string
	TokenFile string
	CAFile    string
}

// kubernetesConnection is the cluster's API as one mint reaches it: its base URL, the pod's
// token as the mint read it, and a client of its own. The client trusts the cluster's CA alone,
// since no public CA signs the API's certificate and no other CA should be able to stand in for
// it, and dials the API directly, never through a proxy the environment names (HTTPS_PROXY):
// the address is the cluster's own kubernetes Service, which a proxy for the broker's egress to
// the internet need not reach. It refuses redirects (redirects.Refused), since every request
// carries the pod's token. Its transport is built per mint, so the CA read at that mint is the
// one trusted; close ends its idle connections when the mint is done with it.
type kubernetesConnection struct {
	base   string
	token  string
	client *http.Client
}

// connect reads the address, the pod's token and the CA as they are at this mint. An unset
// address, a token file that cannot be read or holds nothing, and a CA file that cannot be read
// or adds no certificate are each ErrMintUpstream, an operator's to fix in the pod's spec; no
// error quotes a file's path or the token.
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

// close ends the connection's idle connections: its transport is this mint's alone, and no
// later mint reuses it.
func (c *kubernetesConnection) close() { c.client.CloseIdleConnections() }

// call sends method to path under the API's base through mintCall, with the pod's token as its
// bearer and body, a marshalled JSON object, as its body where it is not nil. A bytes.Reader body
// sets the request's GetBody, so a retry resends it. what names the call in its errors and
// "Kubernetes" the upstream; mint is the mint's share of its Retry, which every call of the mint
// draws from. A request that may have reached the cluster and failed is sent again (resendLost):
// the GET reads, a create that another attempt made answers 409, which the caller goes on from,
// and a TokenRequest that was served mints a token nobody holds, which lapses within its hour.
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

// IsPublisherPod reads the exact Pod and its current Deployment ownership from the
// configured API server. A label or a Pod/ReplicaSet name prefix cannot prove ownership.
func (k *KubernetesAPI) IsPublisherPod(ctx context.Context, namespace, pod, uid, account, deployment, container string) (bool, error) {
	for _, name := range []string{namespace, pod, account, deployment, container} {
		if !validServiceAccountName(name) {
			return false, nil
		}
	}
	if uid == "" {
		return false, nil
	}
	type owner struct {
		APIVersion string `json:"apiVersion"`
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		UID        string `json:"uid"`
		Controller bool   `json:"controller"`
	}
	type object struct {
		Metadata struct {
			Name              string     `json:"name"`
			Namespace         string     `json:"namespace"`
			UID               string     `json:"uid"`
			DeletionTimestamp *time.Time `json:"deletionTimestamp"`
			Owners            []owner    `json:"ownerReferences"`
		} `json:"metadata"`
		Spec struct {
			ServiceAccount string `json:"serviceAccountName"`
			Containers     []struct {
				Name string `json:"name"`
			} `json:"containers"`
		} `json:"spec"`
	}
	conn, err := k.connect()
	if err != nil {
		return false, err
	}
	defer conn.close()
	read := func(prefix, name string) (object, bool, error) {
		var value object
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, conn.base+prefix+name, nil)
		if err != nil {
			return value, false, err
		}
		req.Header.Set("Authorization", "Bearer "+conn.token)
		resp, err := conn.client.Do(req)
		if err != nil {
			return value, false, fmt.Errorf("read publisher inventory from Kubernetes: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return value, false, nil
		}
		if resp.StatusCode != http.StatusOK {
			return value, false, fmt.Errorf("read publisher inventory from Kubernetes: HTTP %d", resp.StatusCode)
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, mintResponseLimit)).Decode(&value); err != nil {
			return value, false, fmt.Errorf("decode publisher inventory from Kubernetes: %w", err)
		}
		m := value.Metadata
		return value, m.Name == name && m.Namespace == namespace && m.UID != "" && m.DeletionTimestamp == nil, nil
	}
	controller := func(value object, kind string) (name, uid string) {
		for _, o := range value.Metadata.Owners {
			if o.Controller && o.APIVersion == "apps/v1" && o.Kind == kind && o.UID != "" && validServiceAccountName(o.Name) {
				return o.Name, o.UID
			}
		}
		return "", ""
	}
	actual, ok, err := read("/api/v1/namespaces/"+namespace+"/pods/", pod)
	if err != nil || !ok || actual.Metadata.UID != uid || actual.Spec.ServiceAccount != account {
		return false, err
	}
	hasContainer := false
	for _, c := range actual.Spec.Containers {
		hasContainer = hasContainer || c.Name == container
	}
	rs, rsUID := controller(actual, "ReplicaSet")
	if !hasContainer || rs == "" {
		return false, nil
	}
	apps := "/apis/apps/v1/namespaces/" + namespace
	replicaSet, ok, err := read(apps+"/replicasets/", rs)
	if err != nil || !ok || replicaSet.Metadata.UID != rsUID {
		return false, err
	}
	name, deploymentUID := controller(replicaSet, "Deployment")
	if name != deployment {
		return false, nil
	}
	deployed, ok, err := read(apps+"/deployments/", deployment)
	return ok && deployed.Metadata.UID == deploymentUID, err
}

// serviceAccountNameLimit is the longest name Kubernetes takes for a ServiceAccount, a DNS-1123
// subdomain.
const serviceAccountNameLimit = 253

// serviceAccountName is a DNS-1123 subdomain, the rule Kubernetes holds a ServiceAccount's name
// to: dot-separated labels of lowercase letters, digits and '-', each starting and ending with a
// letter or a digit.
var serviceAccountName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// validServiceAccountName reports whether name is a name Kubernetes takes for a ServiceAccount:
// a DNS-1123 subdomain of at most serviceAccountNameLimit characters. Such a name holds no '/',
// so it is safe in a request's path as it is.
func validServiceAccountName(name string) bool {
	return len(name) <= serviceAccountNameLimit && serviceAccountName.MatchString(name)
}
