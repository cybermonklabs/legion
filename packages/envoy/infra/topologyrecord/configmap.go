package topologyrecord

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/internal/redirects"
)

// ErrConflict is a write the API server refused because the ConfigMap changed since its read.
var ErrConflict = errors.New("the ConfigMap changed since the run read it")

// Object is a ConfigMap as Read answered it. Write sends it back whole with Data in place of its
// data, so it takes only an Object the same ConfigMap's Read answered.
type Object struct {
	Data map[string]string
	// Version is the resource version read, the one version Write lands on.
	Version string
	fields  map[string]json.RawMessage
	typed   *corev1.ConfigMap
}

// ConfigMap reads and updates one ConfigMap by name, and never makes it. Its Write answers
// ErrConflict, and changes nothing, where the ConfigMap is no longer at the object's version.
type ConfigMap interface {
	Read(ctx context.Context) (Object, error)
	Write(ctx context.Context, object Object) error
}

const (
	clusterTokenFile = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	clusterCAFile    = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	clusterCallWait  = 10 * time.Second
	clusterBodyLimit = 1 << 20
)

type clusterConfigMap struct {
	name              Name
	getenv            func(string) string
	tokenFile, caFile string
}

// InCluster is the ConfigMap name through the pod's own ServiceAccount token and cluster CA.
func InCluster(name Name) ConfigMap {
	return &clusterConfigMap{name: name, getenv: os.Getenv, tokenFile: clusterTokenFile, caFile: clusterCAFile}
}

func (c *clusterConfigMap) call(ctx context.Context, method string, body []byte) (int, []byte, error) {
	host, port := c.getenv("KUBERNETES_SERVICE_HOST"), c.getenv("KUBERNETES_SERVICE_PORT")
	if host == "" || port == "" {
		return 0, nil, errors.New("the cluster's API address is not set (KUBERNETES_SERVICE_HOST, KUBERNETES_SERVICE_PORT)")
	}
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return 0, nil, fmt.Errorf("read the pod's ServiceAccount token: %w", err)
	}
	authority, err := os.ReadFile(c.caFile)
	if err != nil {
		return 0, nil, fmt.Errorf("read the cluster's CA: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(authority) {
		return 0, nil, fmt.Errorf("the cluster's CA file %s holds no PEM certificate", c.caFile)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	client := redirects.Refused(&http.Client{Transport: transport})
	defer client.CloseIdleConnections()
	bounded, cancel := context.WithTimeout(ctx, clusterCallWait)
	defer cancel()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	url := "https://" + net.JoinHostPort(host, port) + "/api/v1/namespaces/" + c.name.Namespace + "/configmaps/" + c.name.Name
	request, err := http.NewRequestWithContext(bounded, method, url, reader)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, clusterBodyLimit))
	return response.StatusCode, answer, err
}

func (c *clusterConfigMap) Read(ctx context.Context) (Object, error) {
	status, answer, err := c.call(ctx, http.MethodGet, nil)
	if err == nil && status != http.StatusOK {
		err = fmt.Errorf("status %d: %s", status, cut(answer))
	}
	if err != nil {
		return Object{}, fmt.Errorf("read the ConfigMap %s: %w", c.name, err)
	}
	var object Object
	var metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	}
	if err := json.Unmarshal(answer, &object.fields); err != nil {
		return Object{}, fmt.Errorf("decode the ConfigMap %s: %w", c.name, err)
	}
	if err := json.Unmarshal(object.fields["metadata"], &metadata); err != nil || metadata.ResourceVersion == "" {
		return Object{}, noVersion(c.name)
	}
	if data := object.fields["data"]; data != nil {
		if err := json.Unmarshal(data, &object.Data); err != nil {
			return Object{}, fmt.Errorf("decode the data of the ConfigMap %s: %w", c.name, err)
		}
	}
	object.Version = metadata.ResourceVersion
	return object, nil
}

func (c *clusterConfigMap) Write(ctx context.Context, object Object) error {
	fields := maps.Clone(object.fields)
	data, err := json.Marshal(object.Data)
	if err != nil {
		return err
	}
	fields["data"] = data
	body, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	status, answer, err := c.call(ctx, http.MethodPut, body)
	switch {
	case err != nil:
		return fmt.Errorf("update the ConfigMap %s: %w", c.name, err)
	case status == http.StatusConflict:
		return ErrConflict
	case status != http.StatusOK:
		return fmt.Errorf("update the ConfigMap %s: status %d: %s", c.name, status, cut(answer))
	}
	return nil
}

func cut(answer []byte) string {
	const shown = 512
	if len(answer) > shown {
		return string(answer[:shown]) + "…"
	}
	return string(answer)
}

func noVersion(name Name) error {
	return fmt.Errorf("the ConfigMap %s holds no resource version", name)
}

type clientConfigMap struct {
	name   Name
	client kubernetes.Interface
}

// FromClient is the ConfigMap name through client, which a command outside the cluster makes from
// its kubeconfig, as the writer hold's Operator.Kube is.
func FromClient(name Name, client kubernetes.Interface) ConfigMap {
	return clientConfigMap{name: name, client: client}
}

// Read refuses an object with no resource version, since the API server lands an update that names
// none on any version.
func (c clientConfigMap) Read(ctx context.Context) (Object, error) {
	ctx, cancel := context.WithTimeout(ctx, clusterCallWait)
	defer cancel()
	held, err := c.client.CoreV1().ConfigMaps(c.name.Namespace).Get(ctx, c.name.Name, metav1.GetOptions{})
	if err != nil {
		return Object{}, fmt.Errorf("read the ConfigMap %s: %w", c.name, err)
	}
	if held.ResourceVersion == "" {
		return Object{}, noVersion(c.name)
	}
	return Object{Data: held.Data, Version: held.ResourceVersion, typed: held}, nil
}

func (c clientConfigMap) Write(ctx context.Context, object Object) error {
	ctx, cancel := context.WithTimeout(ctx, clusterCallWait)
	defer cancel()
	changed := *object.typed
	changed.Data = object.Data
	_, err := c.client.CoreV1().ConfigMaps(c.name.Namespace).Update(ctx, &changed, metav1.UpdateOptions{})
	switch {
	case apierrors.IsConflict(err):
		return ErrConflict
	case err != nil:
		return fmt.Errorf("update the ConfigMap %s: %w", c.name, err)
	}
	return nil
}
