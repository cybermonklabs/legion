//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/podview"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

const (
	AgentPodSpendTable = "example-project.spend.why"
	AgentPodCallsTable = "example-project.calls.why"
)

func AgentPodDemandReader(t *testing.T, database *store.Pool) *podview.Reader {
	t.Helper()
	return AgentPodFiguresReader(t, database, "")
}

// AgentPodFiguresReader reads the spend of a session from AgentPodSpendTable and its last turn from calls, where that
// names a table.
func AgentPodFiguresReader(t *testing.T, database *store.Pool, calls string) *podview.Reader {
	t.Helper()
	monitor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		items := []map[string]any{}
		if strings.Contains(r.PostForm.Get("query"), "kube_customresource_sandbox_info") {
			items = append(items,
				map[string]any{"metric": map[string]string{"project_id": "example-project", "cluster": "example-cluster", "namespace": "pod-owner-metrics", "job": "pod-owner-metrics", "podview_exporter_health": "1"}, "value": []any{time.Now().Unix(), "1"}},
				map[string]any{"metric": apitest.AgentPodBinding(apitest.DriveSession, "example-pod", "reader"), "value": []any{time.Now().Unix(), "1"}},
			)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "vector", "result": items}})
	}))
	testcleanup.Add(t, monitor.Close)
	return podview.New(t.Context(), podview.Config{
		Project: "example-project", Locations: []podview.Location{{Cluster: "example-cluster", Namespace: "example-sessions"}},
		MonitoringAPI: monitor.URL, BigQueryAPI: monitor.URL, SpendTable: AgentPodSpendTable, CallsTable: calls,
	}, monitor.Client(), time.Now, database)
}
