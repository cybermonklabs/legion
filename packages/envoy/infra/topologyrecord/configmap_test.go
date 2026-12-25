package topologyrecord_test

import (
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/envoy/infra/topologyrecord"
	"github.com/sjawhar/envoy/infra/writerhold"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The record's ConfigMap is read and updated through the cluster's API by name, with the pod's
// token and the cluster's CA: an update carries the object as read, its resource version and its
// other keys and labels with it, so it lands only on the version the run read, and one that the
// server answers 409 is a conflict. The control is a second client whose read predates the first
// client's write.
func TestTheRecordIsReadAndUpdatedThroughTheClustersAPI(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	version := 7
	data := map[string]string{"run-id": "earlier", "other": "kept"}
	var labels []map[string]string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces/envoy/configmaps/envoy-topology-report" || r.Header.Get("Authorization") != "Bearer the-pod-token" {
			http.Error(w, `{"kind":"Status","code":403}`, http.StatusForbidden)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var body struct {
				Metadata struct {
					ResourceVersion string            `json:"resourceVersion"`
					Labels          map[string]string `json:"labels"`
				} `json:"metadata"`
				Data map[string]string `json:"data"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if body.Metadata.ResourceVersion != strconv.Itoa(version) {
				http.Error(w, `{"kind":"Status","code":409,"reason":"Conflict"}`, http.StatusConflict)
				return
			}
			data, labels = body.Data, append(labels, body.Metadata.Labels)
			version++
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "data": data,
			"metadata": map[string]any{"name": "envoy-topology-report", "namespace": "envoy", "resourceVersion": strconv.Itoa(version), "labels": map[string]string{"app": "envoy"}},
		})
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	require.NoError(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600))
	tokenFile := writeFile(t, dir, "token", "the-pod-token")
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	require.NoError(t, err)
	ctx := testwait.Context(t)

	first := topologyrecord.NewClusterRecord("envoy", "envoy-topology-report", host, port, tokenFile, caFile)
	stale := topologyrecord.NewClusterRecord("envoy", "envoy-topology-report", host, port, tokenFile, caFile)
	got, err := first.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"run-id": "earlier", "other": "kept"}, got)
	_, err = stale.Read(ctx)
	require.NoError(t, err)
	got["run-id"] = "this-run"
	require.NoError(t, first.Write(ctx, got))
	mu.Lock()
	require.Equal(t, map[string]string{"run-id": "this-run", "other": "kept"}, data)
	require.Equal(t, []map[string]string{{"app": "envoy"}}, labels)
	mu.Unlock()
	require.ErrorIs(t, stale.Write(ctx, map[string]string{"run-id": "stale"}), topologyrecord.ErrConflict)

	wrong := topologyrecord.NewClusterRecord("envoy", "envoy-topology-report", host, port, writeFile(t, dir, "wrong", "another-token"), caFile)
	_, err = wrong.Read(ctx)
	require.ErrorContains(t, err, "status 403")
}

// A held command runs outside the cluster with the client the writer hold opens from KUBECONFIG.
// The same run, its first write and its end write, leaves the whole object that the in-cluster
// client leaves, each field of its metadata included.
func TestTheKubeconfigClientWritesTheObjectTheInClusterClientWrites(t *testing.T) {
	// Not parallel: t.Setenv names the kubeconfig and the Compute credentials the constructor reads.
	stored := storedConfigMap(t, map[string]string{"kept": "a key of <another> writer", "result": "refused", "refused": "[]"})
	pod, outside := startAPI(t, stored), startAPI(t, stored)
	dir := t.TempDir()
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	t.Setenv("KUBECONFIG", writeFile(t, dir, "kubeconfig", `apiVersion: v1
kind: Config
clusters: [{name: hub, cluster: {server: "`+outside.URL+`", certificate-authority-data: `+base64.StdEncoding.EncodeToString(outside.authority())+`}}]
users: [{name: operator, user: {token: `+operatorToken+`}}]
contexts: [{name: hub, context: {cluster: hub, user: operator}}]
current-context: hub`))
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", writeFile(t, dir, "credentials.json",
		`{"type":"authorized_user","client_id":"unused","client_secret":"unused","refresh_token":"unused"}`))
	ctx := testwait.Context(t)
	operator, err := writerhold.RealDeps().Operator(ctx, writerhold.HubFlags{})
	require.NoError(t, err)

	id := strings.Repeat("0a", 16)
	for _, configMap := range []topologyrecord.ConfigMap{pod.inCluster(), topologyrecord.FromClient(recordName, operator.Kube)} {
		run := topologyrecord.Run{ConfigMap: configMap, ID: id}
		require.NoError(t, run.Start(ctx, strings.Repeat("1b", 32), nil))
		superseded, err := run.End(ctx, topologyrecord.Outcome{Failures: []error{errors.New("the hub <went> away")}})
		require.NoError(t, err)
		require.False(t, superseded)
	}
	require.Equal(t, "failed", outside.data()["result"])
	require.Equal(t, "a key of <another> writer", outside.data()["kept"])
	require.Equal(t, pod.object(), outside.object())
}

// The API server lands an update that names no resource version on any version, so a client that
// read none refuses rather than write over another writer's keys. A missing ConfigMap and a refused
// read are errors, and neither client makes the ConfigMap.
func TestTheHeldClientRefusesAnObjectItCannotUpdateConditionally(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	unversioned := fake.NewClientset(&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: "envoy", Name: "envoy-topology-report"}})
	_, err := topologyrecord.FromClient(recordName, unversioned).Read(ctx)
	require.ErrorContains(t, err, "envoy/envoy-topology-report")

	missing := fake.NewClientset()
	_, err = topologyrecord.StartHeld(ctx, missing, &recordName, strings.Repeat("1b", 32), standing)
	require.ErrorContains(t, err, "envoy/envoy-topology-report")
	left, err := missing.CoreV1().ConfigMaps("envoy").List(ctx, metav1.ListOptions{})
	require.NoError(t, err)
	require.Empty(t, left.Items)
}
