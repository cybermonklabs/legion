//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type FakePodReader struct {
	Mu            sync.Mutex
	Asked         [][]podview.Session
	BindingsField map[string]podview.Binding
	BindingErr    error
	Err           error
	// BindingsInMemory and SeriesInMemory make the two answers ones that the reader has stored.
	BindingsInMemory, SeriesInMemory bool
}

func (f *FakePodReader) Bindings(context.Context) (map[string]podview.Binding, error) {
	return f.BindingsField, f.BindingErr
}

func (f *FakePodReader) StoredBindings() (map[string]podview.Binding, bool) {
	if !f.BindingsInMemory {
		return nil, false
	}
	return f.BindingsField, true
}

func (f *FakePodReader) StoredReadings(sessions []podview.Session) ([]podview.Reading, bool) {
	if !f.SeriesInMemory {
		return nil, false
	}
	readings, err := f.Read(context.Background(), sessions)
	return readings, err == nil
}

func (f *FakePodReader) Read(_ context.Context, sessions []podview.Session) ([]podview.Reading, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	f.Asked = append(f.Asked, slices.Clone(sessions))
	if f.Err != nil {
		return nil, f.Err
	}
	readings := make([]podview.Reading, 0, len(sessions))
	at := time.Date(2026, 12, 22, 17, 0, 0, 0, time.UTC)
	for _, session := range sessions {
		cores, limit, usd, disk := 0.5, 4.0, 804.28, 53687091200.0
		readings = append(readings, podview.Reading{
			SessionID: session.ID, Pod: session.Pod, State: podview.StateRunning,
			CPUCores: &cores, CPULimitCores: &limit, DiskLimit: &disk, MeasuredAt: at,
			LastTurnAt: &at, TurnsReadAt: at, SpendUSD: &usd, SpendReadAt: at,
			LogsURL: "https://console.cloud.google.com/logs/query;query=" + session.Pod,
		})
	}
	return readings, nil
}

// podsListener lists a session in a pod, one in the same pod's name with no label, and one on a box.
func PodsListener(t *testing.T) string {
	t.Helper()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"pod","title":"planner","machine_id":"example-listener","host":"example-pod-a","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"unlabelled","title":"other","machine_id":"example-listener","host":"example-pod-b","last_seen":150},` +
			`{"session_id":"box","title":"reviewer","machine_id":"example-hub","host":"example-box","last_seen":100}]`))
	}))
	testcleanup.Add(t, listener.Close)
	return listener.URL
}

func AgentPodBinding(id, pod, owner string) map[string]string {
	return map[string]string{
		"job": "pod-owner-metrics", "namespace": "pod-owner-metrics", "project_id": "example-project",
		"cluster": "example-cluster", "exported_namespace": "example-sessions", "pod": pod,
		"recorded_omp_session": id, "label_owner": owner,
	}
}
