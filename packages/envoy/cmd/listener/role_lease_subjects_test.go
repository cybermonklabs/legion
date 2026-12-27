package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/roleturn"
)

func TestLeaseReadRefusesMalformedClusterLeader(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		body        string
		clusterName string
		want        []string
		wantLastSeq uint64
		wantErr     bool
	}{
		{name: "standalone empty", body: `{"state":{"last_seq":7}}`, wantLastSeq: 7},
		{name: "cluster leader empty", clusterName: "hub", body: `{"state":{"last_seq":11},"cluster":{"leader":"leader"}}`, wantLastSeq: 11},
		{name: "missing cluster proof", clusterName: "hub", body: `{"state":{}}`, wantErr: true},
		{name: "unnamed leader", clusterName: "hub", body: `{"state":{},"cluster":{"leader":""}}`, wantErr: true},
		{name: "leader listed as replica", clusterName: "hub", body: `{"state":{},"cluster":{"leader":"follower","replicas":[{"name":"follower"}]}}`, wantErr: true},
		{name: "retained literal lease", body: `{"state":{"last_seq":5,"subjects":{"$KV.envoy_role_leases.lease.1.reader":1}}}`, want: []string{"$KV.envoy_role_leases.lease.1.reader"}, wantLastSeq: 5},
		{name: "retained subject count without page", clusterName: "hub", body: `{"total":1,"state":{"last_seq":9},"cluster":{"leader":"leader"}}`, wantErr: true},
		{name: "missing state", body: `{}`, wantErr: true},
		{name: "api error", body: `{"error":{"code":503,"err_code":10008,"description":"unavailable"}}`, wantErr: true},
		{name: "invalid json", body: `{`, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subjects, lastSeq, err := roleLeaseSubjects([]byte(tc.body), tc.clusterName)
			if (err != nil) != tc.wantErr || !slices.Equal(subjects, tc.want) || lastSeq != tc.wantLastSeq {
				t.Fatalf("lease subjects = %q, lastSeq=%d, %v; want %q, lastSeq=%d, error %t", subjects, lastSeq, err, tc.want, tc.wantLastSeq, tc.wantErr)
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
	listing, err := runner.ListBeforeStamp(ctx, "cluster-reader")
	if err != nil || !rolelease.DecideTurnBeforeStamp(rolelease.FenceRead{Subject: roleturn.FenceSubject("cluster-reader")}, listing, time.Now()).Admit {
		t.Fatalf("the listing of an empty cluster lease bucket = %+v, %v; want an admitted turn", listing, err)
	}
	kv, err := bus.OpenKeyValue(ctx, client.Connection(), client.JS(), rolelease.LeaseBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.PutWithin(ctx, "lease.1.cluster-reader", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := runner.Acquire(ctx, "cluster-reader"); !errors.Is(err, roleturn.ErrNoStamp) {
		t.Fatalf("a turn over a retained cluster lease key with no stamp = %v; want ErrNoStamp", err)
	}
}
