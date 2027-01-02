//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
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
	return f.BindingsField, f.BindingsInMemory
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

// PodsListener is an Envoy with a session in a pod, one in the same pod's name with no label, and one on a box,
// the one seen last first.
func PodsListener(t *testing.T) *envoytest.Envoy {
	t.Helper()
	seen := time.Now()
	pod, unlabelled, box := envoytest.Live("pod", "planner"), envoytest.Live("unlabelled", "other"), envoytest.Live("box", "reviewer")
	pod.MachineID, pod.Host, pod.MachineLabel = "example-listener", "example-pod-a", "example-devpods"
	unlabelled.MachineID, unlabelled.Host = "example-listener", "example-pod-b"
	box.MachineID, box.Host = "example-hub", "example-box"
	return envoytest.New(t, pod.SeenAt(seen), unlabelled.SeenAt(seen.Add(-time.Second)), box.SeenAt(seen.Add(-2*time.Second)))
}

func AgentPodBinding(id, pod, owner string) map[string]string {
	return map[string]string{
		"job": "pod-owner-metrics", "namespace": "pod-owner-metrics", "project_id": "example-project",
		"cluster": "example-cluster", "exported_namespace": "example-sessions", "pod": pod,
		"recorded_omp_session": id, "label_owner": owner,
	}
}
