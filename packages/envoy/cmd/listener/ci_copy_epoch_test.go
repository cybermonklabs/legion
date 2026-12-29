package main

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestCICopyEpochFollowsStreamRecreation(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_CI_COPIES"
	_, uri := testnats.Start(t)
	broker := testnats.Connect(t, uri)
	t.Cleanup(broker.Close)
	listener := testnats.Connect(t, uri)
	t.Cleanup(listener.Close)
	js, err := broker.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	create := func() int64 {
		t.Helper()
		info, err := js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}})
		if err != nil {
			t.Fatal(err)
		}
		return info.Created.UnixMicro()
	}
	first := create()
	identity := &ciCopyEpoch{logger: logging.New("test")}
	if err := identity.bind(testnats.Context(t), listener); err != nil {
		t.Fatal(err)
	}
	if got := identity.Load(); got != first || first <= 0 {
		t.Fatalf("startup epoch = %d; broker Created specifies %d", got, first)
	}
	if err := js.DeleteStream(stream); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the copy-stream deletion to clear the epoch", func() bool { return identity.Load() == 0 })
	second := create()
	if second <= 0 || second == first {
		t.Fatalf("recreated broker epoch %d did not differ from %d", second, first)
	}
	testwait.Eventually(t, "the copy-stream creation to install its new epoch", func() bool { return identity.Load() == second })
}
