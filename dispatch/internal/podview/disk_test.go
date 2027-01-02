package podview

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const productionDisks = "testdata/production-disks.json"

var (
	recordedMicroVMs = Location{Cluster: "example-cluster", Namespace: "example-microvms"}
	recordedSessions = Location{Cluster: "example-cluster", Namespace: "example-sessions"}
	recordedControl  = Location{Cluster: "example-control", Namespace: "example-sessions"}
	recordedPods     = []Session{
		{ID: "session-block", Binding: Binding{Pod: "agent-session-block", Location: recordedMicroVMs}},
		{ID: "session-filesystem", Binding: Binding{Pod: "agent-session-filesystem", Location: recordedSessions}},
		{ID: "session-control", Binding: Binding{Pod: "agent-session-control", Location: recordedControl}},
	}
)

func recordedPrometheus(t *testing.T, file string) *httptest.Server {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var recorded struct {
		Answers []struct {
			Query    string          `json:"query"`
			Response json.RawMessage `json:"response"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &recorded); err != nil {
		t.Fatal(err)
	}
	answers := make(map[string]json.RawMessage, len(recorded.Answers))
	for _, answer := range recorded.Answers {
		answers[answer.Query] = answer.Response
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/v1/projects/example-project/location/global/prometheus/api/v1/query") || r.ParseForm() != nil {
			http.Error(w, "unexpected request "+r.URL.Path, http.StatusNotFound)
			return
		}
		answer, ok := answers[r.PostForm.Get("query")]
		if !ok {
			t.Errorf("the read asked %s, which %s holds no answer to", r.PostForm.Get("query"), file)
			http.Error(w, "no recorded answer to "+r.PostForm.Get("query"), http.StatusBadRequest)
			return
		}
		_, _ = w.Write(answer)
	}))
	t.Cleanup(server.Close)
	return server
}

// Production's kubelet reads a raw block work claim's use as 0, since it cannot see into the
// filesystem the pod's guest mounts on it. The view shows that use as not measured, never as 0,
// and keeps the kubelet's figures of a filesystem claim, in a cluster that exports claims' volume
// modes or not, and of the block claim's size.
func TestARawBlockClaimsUseIsNotMeasuredWhereTheKubeletReadsIt(t *testing.T) {
	t.Parallel()
	prometheus := recordedPrometheus(t, productionDisks)
	reader := New(context.Background(), Config{
		Project: "example-project", Locations: []Location{recordedMicroVMs, recordedSessions, recordedControl},
		DiskVolume: "work", MonitoringAPI: prometheus.URL,
	}, prometheus.Client(), time.Now, nil)
	readings, err := reader.Read(context.Background(), recordedPods)
	if err != nil {
		t.Fatal(err)
	}
	block, filesystem, control := readings[0], readings[1], readings[2]
	if block.DiskBytes != nil || block.DiskLimit == nil || *block.DiskLimit != 53687091200 {
		t.Errorf("the raw block claim's disk = %v of %v, want no use of 53687091200: the kubelet's 0 is no reading",
			figure(block.DiskBytes), figure(block.DiskLimit))
	}
	if filesystem.DiskBytes == nil || *filesystem.DiskBytes != 254239358976 || filesystem.DiskLimit == nil || *filesystem.DiskLimit != 316733652992 {
		t.Errorf("the filesystem claim's disk = %v of %v, want the kubelet's 254239358976 of 316733652992",
			figure(filesystem.DiskBytes), figure(filesystem.DiskLimit))
	}
	if control.DiskBytes == nil || *control.DiskBytes != 201492750336 || control.DiskLimit == nil || *control.DiskLimit != 211047972864 {
		t.Errorf("the other cluster's filesystem claim's disk = %v of %v, want the kubelet's 201492750336 of 211047972864",
			figure(control.DiskBytes), figure(control.DiskLimit))
	}
	for _, reading := range readings {
		if reading.State != StateRunning || reading.MemoryBytes == nil || reading.CPUCores == nil {
			t.Errorf("%s = %+v, want it running with its other figures", reading.Pod, reading)
		}
	}
}

func figure(value *float64) any {
	if value == nil {
		return "none"
	}
	return *value
}
