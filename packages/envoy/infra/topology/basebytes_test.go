package topology

import (
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

func TestBaseBytes(t *testing.T) {
	t.Parallel()
	stored := `{"kind":"ConfigMap","apiVersion":"v1","metadata":{"name":"envoy-topology-report","namespace":"envoy","uid":"5f0c","resourceVersion":"7","creationTimestamp":"2026-12-01T00:00:00Z","labels":{"app":"envoy"},"annotations":{"note":"a <b> & c"},"managedFields":[{"manager":"render","operation":"Update","apiVersion":"v1","time":"2026-12-01T00:00:00Z","fieldsType":"FieldsV1","fieldsV1":{"f:data":{".":{},"f:kept":{}}}}]},"data":{"kept":"a key of <another> writer","result":"passed","refused":"[]","owed":"[]","failure":"earlier","job-hold":"earlier"},"immutable":false}`
	var written []string
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the update: %v", err)
			}
			written = append(written, string(body))
			stored = strings.Replace(string(body), `"resourceVersion":"7"`, `"resourceVersion":"8"`, 1)
		}
		_, _ = io.WriteString(w, stored)
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	caFile, tokenFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	if err := errors.Join(os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600),
		os.WriteFile(tokenFile, []byte("the-pod-token"), 0o600)); err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"KUBERNETES_SERVICE_HOST": host, "KUBERNETES_SERVICE_PORT": port}
	client := &clusterConfigMap{name: configMapName{"envoy", "envoy-topology-report"}, getenv: func(key string) string { return env[key] }, tokenFile: tokenFile, caFile: caFile}
	run := runRecord{maps: client, runID: strings.Repeat("0a", 16)}
	ctx := testwait.Context(t)
	hold := &jobHold{Hold: "reserved", RunID: run.runID, Generations: map[string]int64{"legion/cipherd": 3, "envoy/envoy-broker": 7}}
	if err := run.start(ctx, strings.Repeat("1b", 32), hold); err != nil {
		t.Fatal(err)
	}
	changes := []reconcile.Change{
		{Stream: topology.ControlStream, Owed: "its byte limit waits", Owing: reconcile.OwedUnresolved},
		{Stream: topology.Stream, Field: "subjects", Owed: "the lane key", Owing: reconcile.OwedLane},
	}
	refusals := errors.Join(
		&reconcile.Refusal{Difference: reconcile.Difference{Stream: topology.Stream, Field: "subjects", Declared: `"notifications.envoy.notice.>"`, Deployed: "absent"}, Reason: "held"},
		&reconcile.MissingBucket{Stream: "KV_" + topology.InterestBucket, Bucket: topology.InterestBucket},
		errors.New("update stream ENVOY_MEASURE: the hub <went> away"),
	)
	if wrote, err := run.end(ctx, outcomeOf(changes, refusals)); err != nil || !wrote {
		t.Fatal(wrote, err)
	}
	encoded, _ := json.MarshalIndent(written, "", " ")
	t.Fatalf("BASEBYTES %s", encoded)
}
