package main

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

func TestLeaseReadRefusesMalformedClusterLeader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		body        string
		clusterName string
		wantAbsent  bool
		wantLastSeq uint64
		wantErr     bool
	}{
		{name: "standalone empty", body: `{"state":{"last_seq":7}}`, wantAbsent: true, wantLastSeq: 7},
		{name: "cluster leader empty", clusterName: "hub", body: `{"state":{"last_seq":11},"cluster":{"leader":"leader"}}`, wantAbsent: true, wantLastSeq: 11},
		{name: "missing cluster proof", clusterName: "hub", body: `{"state":{}}`, wantErr: true},
		{name: "unnamed leader", clusterName: "hub", body: `{"state":{},"cluster":{"leader":""}}`, wantErr: true},
		{name: "leader listed as replica", clusterName: "hub", body: `{"state":{},"cluster":{"leader":"follower","replicas":[{"name":"follower"}]}}`, wantErr: true},
		{name: "retained literal lease", body: `{"state":{"last_seq":5,"subjects":{"$KV.envoy_role_leases.lease.1.reader":1}}}`, wantLastSeq: 5},
		{name: "retained subject count without page", clusterName: "hub", body: `{"total":1,"state":{"last_seq":9},"cluster":{"leader":"leader"}}`, wantLastSeq: 9},
		{name: "missing state", body: `{}`, wantErr: true},
		{name: "api error", body: `{"error":{"code":503,"err_code":10008,"description":"unavailable"}}`, wantErr: true},
		{name: "invalid json", body: `{`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			absent, lastSeq, err := roleLeaseSubjectsAbsent([]byte(tc.body), tc.clusterName)
			if (err != nil) != tc.wantErr || absent != tc.wantAbsent || lastSeq != tc.wantLastSeq {
				t.Fatalf("lease subjects absence = %t, lastSeq=%d, %v; want absent %t, lastSeq=%d, error %t", absent, lastSeq, err, tc.wantAbsent, tc.wantLastSeq, tc.wantErr)
			}
		})
	}
}

func TestLeaseReadClusterRequiresNoRetainedLeaseBeforeFirstStamp(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), append(heldClient(t, bus.WithReplicas(1)), bus.WithEnvironment(func(name string) (string, bool) {
		if name == bus.AllowRemoteEnvVar {
			return "1", true
		}
		return "", false
	}))...)
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(func() { bustest.Close(t, client) })
	if client.Connection().ConnectedClusterName() == "" {
		t.Fatal("cluster fixture connection holds no cluster identity")
	}
	listenertest.ProvisionRoleLease(t, cluster.URL(), 3)
	ctx := testwait.Context(t)
	runner := listenerRoleTurns(client, "cluster-lease-read")
	if lease, err := runner.ReadLease(ctx, "cluster-reader"); !errors.Is(err, errNoGenerationStamp) {
		t.Fatalf("an empty cluster lease bucket read as %+v, %v; want the refusal that names the missing generation stamp", lease, err)
	}
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.PutWithin(ctx, "lease.1.cluster-reader", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.ReadLease(ctx, "cluster-reader"); err == nil || errors.Is(err, errNoGenerationStamp) {
		t.Fatalf("a retained cluster lease key with no generation stamp read as %v; want a refusal that does not call the bucket empty", err)
	}
}
