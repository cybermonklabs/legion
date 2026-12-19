package bus

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnOwningClientsInstallLeavesNoStopAdapterWhileTheClientRuns(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	options := answered(t, WithName(t.Name()), WithReplicas(1), WithKeepClock(clocktest.Held()))
	var client *Client
	var err error
	stranded := stopAdaptersLeftBy(t, "the owning client's foreground install", func() {
		client, err = ConnectOwningStream([]string{uri}, options...)
	})
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	requireNoStopAdapterLeft(t, client, stranded)
}

func TestAKeeperPassLeavesNoStopAdapterWhileTheClientRuns(t *testing.T) {
	t.Parallel()
	client := stopAdapterClient(t)
	cfg := *client.streamConfig
	stranded := stopAdaptersLeftBy(t, "a keeper pass", func() {
		client.keepPass(&cfg, nil)
	})
	requireNoStopAdapterLeft(t, client, stranded)
}

func TestASubjectsFollowReadLeavesNoStopAdapterWhileTheClientRuns(t *testing.T) {
	t.Parallel()
	client := stopAdapterClient(t)
	before := client.subjectsReadSeq.Load()
	var readable bool
	stranded := stopAdaptersLeftBy(t, "a read of the deployed subjects", func() {
		readable = client.followRead(client.Connection())
	})
	requireNoStopAdapterLeft(t, client, stranded)
	if read := client.deployedSubjects.Load(); !readable || read == nil || read.seq <= before {
		t.Fatal("the subjects read did not keep the deployed stream's subjects")
	}
}

func stopAdapterClient(t *testing.T) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t,
		WithName(t.Name()), WithReplicas(1), WithKeepClock(clocktest.Held()))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	return client
}

func stopAdaptersLeftBy(t *testing.T, what string, call func()) []string {
	t.Helper()
	var stranded []string
	testwait.Returns(t, what+" to return", func() {
		owner := goroutinetest.ID()
		call()
		stranded = goroutinetest.StartedBy(serviceboot.FromStop, owner)
	})
	return stranded
}

func requireNoStopAdapterLeft(t *testing.T, client *Client, stranded []string) {
	t.Helper()
	if client.stopped() {
		t.Fatal("the client's stop closed before its caller's adapter was checked")
	}
	if len(stranded) != 0 {
		t.Fatalf("the call returned with a stranded stop adapter:\n%s", strings.Join(stranded, "\n\n"))
	}
}
