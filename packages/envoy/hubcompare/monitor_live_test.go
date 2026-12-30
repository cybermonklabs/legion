//go:build unix

package hubcompare

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hubcompare/hubcomparetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMonitorOnRealThreeReplicaStoreAndWatch(t *testing.T) {
	t.Parallel()
	cluster := hubcomparetest.Cluster(t)
	client := &http.Client{Timeout: time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	defer client.CloseIdleConnections()
	monitor := Monitor{Client: client}
	var comparison Comparison
	var current Current
	testwait.Until(t, "real local state and leader evidence with a one-replica watch", func() (string, bool) {
		snapshots := make([]Snapshot, 0, 3)
		names := make([]string, 0, 3)
		for _, server := range cluster.Servers {
			snapshot, err := monitor.Read(context.Background(), Endpoint{Name: server.Name(), URL: server.MonitorURL()})
			if err != nil {
				return err.Error(), false
			}
			snapshots = append(snapshots, snapshot)
			names = append(names, server.Name())
		}
		if unmet := current.Observe(time.Now(), snapshots, names); len(unmet) != 0 {
			return unmet[0], false
		}
		if unmet := comparison.Observe(time.Now(), snapshots[0].Reading, snapshots[1].Reading); len(unmet) != 0 {
			return unmet[0].Reason, false
		}
		state, exists := snapshots[0].Reading.Stores[Store{Account: "$G", Name: "BUSY"}]
		if !exists || state.Messages != 1 || state.First != 5 || state.Last != 5 {
			return "rewritten key was not read from its local store", false
		}
		for _, snapshot := range snapshots {
			state, exists := snapshot.Reading.Stores[Store{Account: "$G", Name: "NO_AGE"}]
			if !exists || state.Unreadable != "" || state.MaxAge != 0 {
				return "zero-max_age store was not classified", false
			}
			if _, exists := snapshot.Groups["consumer/$G/NO_AGE/inherited"]; !exists {
				return "default durable replicas were not inherited", false
			}
			if _, exists := snapshot.Groups["consumer/$G/BUSY/watch"]; exists {
				return "single-replica watch required impossible follower evidence", false
			}
		}
		return "", true
	})
}
