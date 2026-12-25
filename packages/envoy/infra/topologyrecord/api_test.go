package topologyrecord_test

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/sjawhar/envoy/infra/topologyrecord"
)

const (
	podToken      = "the-pod-token"
	operatorToken = "the-operator-token"
)

var recordName = topologyrecord.Name{Namespace: "envoy", Name: "envoy-topology-report"}

func writeFile(t *testing.T, dir, name, value string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(value+"\n"), 0o600))
	return path
}

// api is the part of the Kubernetes API the record uses, the get and the update by name of one
// ConfigMap. As the API server does for a ConfigMap, it lands an update that names a resource
// version on that version alone, and one that names none on any.
type api struct {
	*httptest.Server
	t *testing.T

	mu      sync.Mutex
	stored  string
	version int
	updates []string
	race    func()
}

// storedConfigMap is a ConfigMap at version 7 with data and the metadata a rendered one carries.
func storedConfigMap(t *testing.T, data map[string]string) string {
	t.Helper()
	encoded, err := json.Marshal(data)
	require.NoError(t, err)
	return `{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"envoy-topology-report","namespace":"envoy","uid":"5f0c",` +
		`"resourceVersion":"7","creationTimestamp":"2026-12-01T00:00:00Z","labels":{"app":"envoy"},"annotations":{"note":"a <b> & c"},` +
		`"managedFields":[{"manager":"render","operation":"Update","apiVersion":"v1","time":"2026-12-01T00:00:00Z","fieldsType":"FieldsV1",` +
		`"fieldsV1":{"f:data":{".":{},"f:kept":{}}}}]},"data":` + string(encoded) + `,"immutable":false}`
}

func startAPI(t *testing.T, stored string) *api {
	t.Helper()
	a := &api{t: t, stored: stored, version: 7}
	a.Server = httptest.NewTLSServer(http.HandlerFunc(a.serve))
	t.Cleanup(a.Close)
	return a
}

func (a *api) serve(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if r.URL.Path != "/api/v1/namespaces/envoy/configmaps/envoy-topology-report" || token != podToken && token != operatorToken {
		http.Error(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":403,"reason":"Forbidden"}`, http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPut {
		a.mu.Lock()
		defer a.mu.Unlock()
		_, _ = io.WriteString(w, a.stored)
		return
	}
	body, err := updateJSON(r)
	if err != nil {
		a.t.Errorf("read an update: %v", err)
	}
	if race := a.takeRace(); race != nil {
		race()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var named struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
	}
	if err := json.Unmarshal(body, &named); err != nil {
		a.t.Errorf("decode an update: %v", err)
	}
	if version := named.Metadata.ResourceVersion; version != "" && version != strconv.Itoa(a.version) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":409,"reason":"Conflict"}`)
		return
	}
	a.updates = append(a.updates, string(body))
	a.land(string(body))
	_, _ = io.WriteString(w, a.stored)
}

// updateJSON is an update's object as JSON. The generated client sends a ConfigMap as protobuf,
// which the API server takes as it takes JSON.
func updateJSON(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil || r.Header.Get("Content-Type") == "application/json" {
		return body, err
	}
	var sent corev1.ConfigMap
	_, kind, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &sent)
	if err != nil {
		return nil, err
	}
	sent.SetGroupVersionKind(*kind)
	return json.Marshal(sent)
}

var versionField = regexp.MustCompile(`"resourceVersion":"[0-9]*"`)

func (a *api) land(object string) {
	a.version++
	stamp := `"resourceVersion":"` + strconv.Itoa(a.version) + `"`
	if !versionField.MatchString(object) {
		object = strings.Replace(object, `"metadata":{`, `"metadata":{`+stamp+`,`, 1)
	}
	a.stored = versionField.ReplaceAllString(object, stamp)
}

// raceNextUpdate runs write once, between the next update's read and its landing.
func (a *api) raceNextUpdate(write func()) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.race = write
}

func (a *api) takeRace() func() {
	a.mu.Lock()
	defer a.mu.Unlock()
	race := a.race
	a.race = nil
	return race
}

func (a *api) object() map[string]any {
	a.t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	var object map[string]any
	require.NoError(a.t, json.Unmarshal([]byte(a.stored), &object))
	return object
}

func (a *api) data() map[string]string {
	a.t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	var object struct {
		Data map[string]string `json:"data"`
	}
	require.NoError(a.t, json.Unmarshal([]byte(a.stored), &object))
	return object.Data
}

func (a *api) authority() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.Certificate().Raw})
}

// inCluster is the topology Job's client of the record, with the pod's token.
func (a *api) inCluster() topologyrecord.ConfigMap {
	a.t.Helper()
	dir := a.t.TempDir()
	host, port, err := net.SplitHostPort(a.Listener.Addr().String())
	require.NoError(a.t, err)
	return topologyrecord.InClusterAt(recordName, host, port, writeFile(a.t, dir, "token", podToken), writeFile(a.t, dir, "ca.crt", string(a.authority())))
}

// operator is a held command's Kubernetes client, with the operator's token.
func (a *api) operator() kubernetes.Interface {
	a.t.Helper()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: a.URL, BearerToken: operatorToken, TLSClientConfig: rest.TLSClientConfig{CAData: a.authority()}})
	require.NoError(a.t, err)
	return client
}
