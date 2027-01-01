//go:build unix

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/emptydisk"
	"github.com/cybermonklabs/legion/packages/envoy/hubcompare/hubcomparetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestCommandOnRealThreeReplicaStoreAndWatch(t *testing.T) {
	t.Parallel()
	cluster := hubcomparetest.Cluster(t)
	for i, server := range cluster.Servers {
		var output bytes.Buffer
		args := []string{"--store-dir", server.StoreDir(), "--server", cluster.Name(i), "--servers", strings.Join([]string{cluster.Name(0), cluster.Name(1), cluster.Name(2)}, ","), "--namespace", "example", "--permission-file", "/missing-permissions", "--lacking-dir", "/missing-lacking"}
		if exit := run(testwait.Context(t), args, &output); exit != 0 {
			t.Fatalf("real whole metadata disk held: exit %d, %s", exit, &output)
		}
	}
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
	if err := os.WriteFile(filepath.Join(data, "person.other-hub-0"), []byte(`{"since":"2026-12-01T00:00:00Z","server":"other-hub-0"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	held := cancelCommandOutput{cancel: cancel}
	if exit := run(ctx, args, &held); exit != 1 || !strings.Contains(held.output.String(), "other-hub-0") {
		t.Fatalf("an entry for an undeclared server did not hold: exit %d, %s", exit, &held.output)
	}
	output.Reset()
	if exit := run(testwait.Context(t), slices.Concat(args, []string{"--other-servers", "other-hub-0,other-hub-1"}), &output); exit != 0 {
		t.Fatalf("the other hub's entry held this server: exit %d, %s", exit, &output)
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
