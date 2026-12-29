//go:build unix

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/emptydisk"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func TestCommandOnRealThreeReplicaStoreAndWatch(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	js := cluster.JetStream(t)
	if _, err := js.AddStream(&nats.StreamConfig{Name: "BUSY", Subjects: []string{"busy.>"}, Storage: nats.FileStorage, Replicas: 3, MaxMsgsPerSubject: 1, MaxAge: time.Hour}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		if _, err := js.Publish("busy.key", []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := js.AddConsumer("BUSY", &nats.ConsumerConfig{Durable: "watch", AckPolicy: nats.AckExplicitPolicy, Replicas: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "NO_AGE", Subjects: []string{"no_age"}, Storage: nats.FileStorage, Replicas: 3}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer("NO_AGE", &nats.ConsumerConfig{Durable: "inherited", AckPolicy: nats.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
	cluster.AwaitStreamStored(t, "$G", "BUSY", 3, 5)
	cluster.Servers[2].Stop(t)
	root := t.TempDir()
	mount := filepath.Join(root, "lacking")
	data := filepath.Join(mount, "..2026_12_01")
	if err := os.MkdirAll(data, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..2026_12_01", filepath.Join(mount, "..data")); err != nil {
		t.Fatal(err)
	}
	permission := filepath.Join(root, "permissions.json")
	args := []string{"--store-dir", root, "--server", cluster.Name(2), "--servers", strings.Join([]string{cluster.Name(0), cluster.Name(1), cluster.Name(2)}, ","), "--permission-file", permission, "--lacking-dir", mount, "--peer", cluster.Name(0) + "=" + cluster.Servers[0].MonitorURL(), "--peer", cluster.Name(1) + "=" + cluster.Servers[1].MonitorURL()}
	for _, tc := range []struct {
		name, server string
		expires      time.Time
	}{
		{"absent optional lacking object", "", time.Time{}},
		{"permission for another server", cluster.Name(0), time.Now().Add(30 * time.Minute)},
		{"expired permission", cluster.Name(2), time.Now().Add(-time.Minute)},
	} {
		if tc.server != "" {
			encoded, err := emptydisk.EncodePermissions(emptydisk.Permissions{Servers: map[string]time.Time{tc.server: tc.expires}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(permission, encoded, 0600); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(testwait.Context(t))
		output := cancelCommandOutput{cancel: cancel}
		exit := run(ctx, args, &output)
		cancel()
		if exit != 1 {
			t.Fatalf("%s admitted or refused settings: exit %d, %s", tc.name, exit, &output.output)
		}
	}
	if err := os.Remove(permission); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(data, topology.LackingPresenceKey), []byte("v1"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("..data/"+topology.LackingPresenceKey, filepath.Join(mount, topology.LackingPresenceKey)); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if exit := run(testwait.Context(t), args, &output); exit != 0 {
		t.Fatalf("whole current peers refused an empty disk: exit %d, %s", exit, &output)
	}
}

type cancelCommandOutput struct {
	cancel context.CancelFunc
	output bytes.Buffer
}

func (w *cancelCommandOutput) Write(data []byte) (int, error) {
	n, err := w.output.Write(data)
	w.cancel()
	return n, err
}
